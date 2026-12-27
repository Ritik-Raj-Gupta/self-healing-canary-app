package server

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Ritik-Raj-Gupta/self-healing-canary-app/internal/chaos"
)

func newTestServer(t *testing.T, s chaos.Settings, token string) (*Server, *chaos.Injector) {
	t.Helper()
	inj, err := chaos.New(s)
	if err != nil {
		t.Fatal(err)
	}
	srv := New(Options{
		Version:    "v-test",
		AdminToken: token,
		Chaos:      inj,
		Logger:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	return srv, inj
}

func do(t *testing.T, h http.Handler, method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestRootAndInfo(t *testing.T) {
	srv, _ := newTestServer(t, chaos.Settings{}, "")
	h := srv.Handler()

	rec := do(t, h, http.MethodGet, "/", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / = %d", rec.Code)
	}
	var root map[string]string
	if err := json.NewDecoder(rec.Body).Decode(&root); err != nil {
		t.Fatal(err)
	}
	if root["version"] != "v-test" {
		t.Errorf("version = %q", root["version"])
	}

	rec = do(t, h, http.MethodGet, "/api/info", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/info = %d", rec.Code)
	}
	var info infoResponse
	if err := json.NewDecoder(rec.Body).Decode(&info); err != nil {
		t.Fatal(err)
	}
	if info.Version != "v-test" || info.Service == "" {
		t.Errorf("unexpected info: %+v", info)
	}

	if rec := do(t, h, http.MethodGet, "/nope", "", nil); rec.Code != http.StatusNotFound {
		t.Errorf("GET /nope = %d, want 404", rec.Code)
	}
}

func TestReadiness(t *testing.T) {
	srv, _ := newTestServer(t, chaos.Settings{}, "")
	h := srv.Handler()

	if rec := do(t, h, http.MethodGet, "/readyz", "", nil); rec.Code != http.StatusOK {
		t.Fatalf("ready /readyz = %d", rec.Code)
	}
	srv.SetReady(false)
	if rec := do(t, h, http.MethodGet, "/readyz", "", nil); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("draining /readyz = %d", rec.Code)
	}
	if rec := do(t, h, http.MethodGet, "/healthz", "", nil); rec.Code != http.StatusOK {
		t.Fatalf("draining /healthz = %d", rec.Code)
	}
}

func TestChaosFailsAppRoutesOnly(t *testing.T) {
	srv, _ := newTestServer(t, chaos.Settings{ErrorRate: 1}, "")
	h := srv.Handler()

	for _, p := range []string{"/", "/api/info"} {
		if rec := do(t, h, http.MethodGet, p, "", nil); rec.Code != http.StatusInternalServerError {
			t.Errorf("GET %s with error_rate=1 = %d, want 500", p, rec.Code)
		}
	}
	for _, p := range []string{"/healthz", "/readyz", "/metrics"} {
		if rec := do(t, h, http.MethodGet, p, "", nil); rec.Code != http.StatusOK {
			t.Errorf("GET %s with error_rate=1 = %d, want 200", p, rec.Code)
		}
	}
}

func TestMetricsRecordRouteAndCode(t *testing.T) {
	srv, inj := newTestServer(t, chaos.Settings{}, "")
	h := srv.Handler()

	do(t, h, http.MethodGet, "/api/info", "", nil)
	if err := inj.Set(chaos.Settings{ErrorRate: 1}); err != nil {
		t.Fatal(err)
	}
	do(t, h, http.MethodGet, "/api/info", "", nil)
	do(t, h, http.MethodGet, "/missing/123", "", nil)

	body := do(t, h, http.MethodGet, "/metrics", "", nil).Body.String()
	for _, want := range []string{
		`http_requests_total{code="200",method="GET",route="GET /api/info"} 1`,
		`http_requests_total{code="500",method="GET",route="GET /api/info"} 1`,
		`http_requests_total{code="404",method="GET",route="unmatched"} 1`,
		`http_request_duration_seconds_bucket{method="GET",route="GET /api/info",le="+Inf"} 2`,
		`app_info{version="v-test"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics missing %q", want)
		}
	}
}

func TestAdminChaos(t *testing.T) {
	const token = "s3cret"
	auth := map[string]string{"Authorization": "Bearer " + token}

	t.Run("disabled without token", func(t *testing.T) {
		srv, _ := newTestServer(t, chaos.Settings{}, "")
		if rec := do(t, srv.Handler(), http.MethodGet, "/admin/chaos", "", auth); rec.Code != http.StatusNotFound {
			t.Errorf("GET /admin/chaos = %d, want 404", rec.Code)
		}
	})

	srv, inj := newTestServer(t, chaos.Settings{}, token)
	h := srv.Handler()

	t.Run("rejects bad token", func(t *testing.T) {
		rec := do(t, h, http.MethodPut, "/admin/chaos", `{"error_rate":1}`,
			map[string]string{"Authorization": "Bearer wrong"})
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("PUT with wrong token = %d, want 401", rec.Code)
		}
		if inj.Settings().ErrorRate != 0 {
			t.Error("settings changed despite bad token")
		}
	})

	t.Run("rejects invalid settings", func(t *testing.T) {
		for _, body := range []string{`{"error_rate":2}`, `{"latency_ms":-1}`, `{"bogus":1}`, `not json`} {
			if rec := do(t, h, http.MethodPut, "/admin/chaos", body, auth); rec.Code != http.StatusBadRequest {
				t.Errorf("PUT %s = %d, want 400", body, rec.Code)
			}
		}
	})

	t.Run("updates settings", func(t *testing.T) {
		rec := do(t, h, http.MethodPut, "/admin/chaos", `{"error_rate":0.5,"latency_ms":20}`, auth)
		if rec.Code != http.StatusOK {
			t.Fatalf("PUT = %d: %s", rec.Code, rec.Body)
		}
		if got := inj.Settings(); got != (chaos.Settings{ErrorRate: 0.5, LatencyMS: 20}) {
			t.Errorf("settings = %+v", got)
		}
		rec = do(t, h, http.MethodGet, "/admin/chaos", "", auth)
		var got chaos.Settings
		if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
			t.Fatal(err)
		}
		if got.ErrorRate != 0.5 || got.LatencyMS != 20 {
			t.Errorf("GET /admin/chaos = %+v", got)
		}
	})
}

func TestRecoverPanics(t *testing.T) {
	srv, _ := newTestServer(t, chaos.Settings{}, "")
	h := srv.recoverPanics(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("boom") }))
	if rec := do(t, h, http.MethodGet, "/", "", nil); rec.Code != http.StatusInternalServerError {
		t.Errorf("panicking handler = %d, want 500", rec.Code)
	}
}
