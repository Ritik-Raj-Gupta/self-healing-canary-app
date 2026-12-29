package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Ritik-Raj-Gupta/self-healing-canary-app/internal/chaos"
)

func TestLatencyAppliesToAppRoutesOnly(t *testing.T) {
	srv, _ := newTestServer(t, chaos.Settings{LatencyMS: 200}, "")
	h := srv.Handler()

	start := time.Now()
	if rec := do(t, h, http.MethodGet, "/api/info", "", nil); rec.Code != http.StatusOK {
		t.Fatalf("GET /api/info = %d", rec.Code)
	}
	if d := time.Since(start); d < 200*time.Millisecond {
		t.Errorf("GET /api/info took %v, want at least 200ms of injected latency", d)
	}

	for _, p := range []string{"/healthz", "/readyz", "/metrics"} {
		start := time.Now()
		do(t, h, http.MethodGet, p, "", nil)
		if d := time.Since(start); d >= 150*time.Millisecond {
			t.Errorf("GET %s took %v; probes and scrapes must not be delayed", p, d)
		}
	}
}

func TestLatencyStopsWhenClientGoesAway(t *testing.T) {
	srv, _ := newTestServer(t, chaos.Settings{LatencyMS: 10_000}, "")

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	req := httptest.NewRequest(http.MethodGet, "/api/info", nil).WithContext(ctx)
	rec := httptest.NewRecorder()

	start := time.Now()
	srv.Handler().ServeHTTP(rec, req)
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("handler kept waiting %v after the client left", d)
	}
	if rec.Body.Len() != 0 {
		t.Errorf("wrote %q to a client that had gone away", rec.Body.String())
	}
}

func TestErrorRateIsRoughlyHonoured(t *testing.T) {
	srv, _ := newTestServer(t, chaos.Settings{ErrorRate: 0.3}, "")
	h := srv.Handler()

	const n = 2000
	failed := 0
	for range n {
		if do(t, h, http.MethodGet, "/", "", nil).Code == http.StatusInternalServerError {
			failed++
		}
	}
	// The standard deviation is about 1 point, so 25-35% is a 5-sigma band.
	if got := float64(failed) / n; got < 0.25 || got > 0.35 {
		t.Errorf("failure rate = %.3f, want about 0.30", got)
	}
}

func TestAdminAuthHeaderVariants(t *testing.T) {
	srv, _ := newTestServer(t, chaos.Settings{}, "s3cret")
	h := srv.Handler()

	for _, tc := range []struct {
		header string
		want   int
	}{
		{"", http.StatusUnauthorized},
		{"Bearer", http.StatusUnauthorized},
		{"Bearer ", http.StatusUnauthorized},
		{"s3cret", http.StatusUnauthorized},
		{"Basic s3cret", http.StatusUnauthorized},
		{"Bearer s3cret2", http.StatusUnauthorized},
		{"Bearer s3cre", http.StatusUnauthorized},
		{"Bearer s3cret", http.StatusOK},
		{"  Bearer s3cret  ", http.StatusOK},
	} {
		headers := map[string]string{}
		if tc.header != "" {
			headers["Authorization"] = tc.header
		}
		rec := do(t, h, http.MethodGet, "/admin/chaos", "", headers)
		if rec.Code != tc.want {
			t.Errorf("Authorization %q = %d, want %d", tc.header, rec.Code, tc.want)
		}
		if rec.Code == http.StatusUnauthorized && rec.Header().Get("WWW-Authenticate") == "" {
			t.Errorf("Authorization %q: 401 without a WWW-Authenticate header", tc.header)
		}
	}
}

func TestAdminRejectsOversizedBody(t *testing.T) {
	srv, inj := newTestServer(t, chaos.Settings{}, "tok")
	body := `{"error_rate":1,"latency_ms":0` + strings.Repeat(" ", 2048) + `}`
	rec := do(t, srv.Handler(), http.MethodPut, "/admin/chaos", body,
		map[string]string{"Authorization": "Bearer tok"})
	if rec.Code != http.StatusBadRequest {
		t.Errorf("PUT with a 2 KiB body = %d, want 400", rec.Code)
	}
	if inj.Settings().ErrorRate != 0 {
		t.Error("oversized body changed the settings")
	}
}

func TestAdminPutResetsOmittedFields(t *testing.T) {
	srv, inj := newTestServer(t, chaos.Settings{ErrorRate: 0.5, LatencyMS: 100}, "tok")
	rec := do(t, srv.Handler(), http.MethodPut, "/admin/chaos", `{"error_rate":0.1}`,
		map[string]string{"Authorization": "Bearer tok"})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT = %d", rec.Code)
	}
	// PUT replaces the whole settings object.
	if got := inj.Settings(); got != (chaos.Settings{ErrorRate: 0.1}) {
		t.Errorf("settings = %+v, want latency reset to 0", got)
	}
}

func TestWrongMethodIsRejected(t *testing.T) {
	srv, _ := newTestServer(t, chaos.Settings{}, "")
	h := srv.Handler()

	rec := do(t, h, http.MethodPost, "/api/info", "", nil)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST /api/info = %d, want 405", rec.Code)
	}
	metrics := do(t, h, http.MethodGet, "/metrics", "", nil).Body.String()
	if !strings.Contains(metrics, `http_requests_total{code="405",method="POST",route="unmatched"} 1`) {
		t.Error("405 not recorded under the unmatched route")
	}
}

func TestResponsesAreJSON(t *testing.T) {
	srv, _ := newTestServer(t, chaos.Settings{}, "")
	h := srv.Handler()
	for _, p := range []string{"/", "/api/info", "/healthz", "/readyz"} {
		if ct := do(t, h, http.MethodGet, p, "", nil).Header().Get("Content-Type"); ct != "application/json" {
			t.Errorf("GET %s Content-Type = %q", p, ct)
		}
	}
	srv2, _ := newTestServer(t, chaos.Settings{ErrorRate: 1}, "")
	rec := do(t, srv2.Handler(), http.MethodGet, "/", "", nil)
	if rec.Header().Get("Content-Type") != "application/json" || !strings.Contains(rec.Body.String(), `"error":"injected failure"`) {
		t.Errorf("injected failure response = %q %q", rec.Header().Get("Content-Type"), rec.Body.String())
	}
}

func TestInFlightGaugeReturnsToZero(t *testing.T) {
	srv, _ := newTestServer(t, chaos.Settings{}, "")
	h := srv.Handler()
	for range 5 {
		do(t, h, http.MethodGet, "/api/info", "", nil)
	}
	// The scrape itself is the only request in flight while it is served.
	metrics := do(t, h, http.MethodGet, "/metrics", "", nil).Body.String()
	if !strings.Contains(metrics, "\nhttp_requests_in_flight 1\n") {
		t.Errorf("in-flight gauge did not return to idle:\n%s", grepLine(metrics, "http_requests_in_flight"))
	}
}

func TestAbortHandlerPanicIsNotSwallowed(t *testing.T) {
	srv, _ := newTestServer(t, chaos.Settings{}, "")
	h := srv.recoverPanics(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic(http.ErrAbortHandler)
	}))
	defer func() {
		if v := recover(); v != http.ErrAbortHandler {
			t.Errorf("recovered %v, want http.ErrAbortHandler re-raised", v)
		}
	}()
	do(t, h, http.MethodGet, "/", "", nil)
}

func TestNewWithoutOptionalFields(t *testing.T) {
	srv := New(Options{Version: "v"})
	if rec := do(t, srv.Handler(), http.MethodGet, "/api/info", "", nil); rec.Code != http.StatusOK {
		t.Errorf("GET /api/info with default chaos = %d", rec.Code)
	}
}

func grepLine(s, prefix string) string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if strings.HasPrefix(l, prefix) {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}
