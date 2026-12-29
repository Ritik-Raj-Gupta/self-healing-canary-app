package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

var quietLog = slog.New(slog.NewTextHandler(io.Discard, nil))

// client opens a fresh connection per request. A pooled client can leave a
// connection open with no request on it, which delays Shutdown by up to 5s.
var client = &http.Client{
	Transport: &http.Transport{DisableKeepAlives: true},
	Timeout:   10 * time.Second,
}

// freePort returns a TCP port that was free a moment ago.
func freePort(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	return strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
}

func envMap(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

// startRun starts run in the background and returns its base URL, a cancel
// function that triggers shutdown, and a channel that yields run's result.
func startRun(t *testing.T, env map[string]string) (string, context.CancelFunc, <-chan error) {
	t.Helper()
	if _, ok := env["PORT"]; !ok {
		env["PORT"] = freePort(t)
	}
	ctx, cancel := context.WithCancel(context.Background())
	listening := make(chan net.Addr, 1)
	// done holds run's result and stays readable, so both the test and the
	// cleanup can wait on it.
	done := make(chan error, 1)
	go func() {
		err := run(ctx, quietLog, envMap(env), func(a net.Addr) { listening <- a })
		done <- err
		close(done)
	}()

	select {
	case <-listening:
	case err := <-done:
		cancel()
		t.Fatalf("run exited before listening: %v", err)
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("server did not start listening")
	}
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
		}
	})
	return "http://127.0.0.1:" + env["PORT"], cancel, done
}

func get(t *testing.T, url string) (int, string) {
	t.Helper()
	resp, err := client.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func waitDone(t *testing.T, done <-chan error, within time.Duration) error {
	t.Helper()
	select {
	case err, ok := <-done:
		if !ok {
			t.Fatal("run result already read")
		}
		return err
	case <-time.After(within):
		t.Fatalf("run did not return within %v", within)
		return nil
	}
}

func TestRunServesAndDrains(t *testing.T) {
	base, cancel, done := startRun(t, map[string]string{
		"APP_VERSION":    "v-it",
		"ADMIN_TOKEN":    "tok",
		"SHUTDOWN_DELAY": "500ms",
	})

	code, body := get(t, base+"/api/info")
	if code != http.StatusOK || !strings.Contains(body, `"version":"v-it"`) {
		t.Fatalf("GET /api/info = %d %s", code, body)
	}

	// Turn on a 100% error rate through the admin API.
	req, _ := http.NewRequest(http.MethodPut, base+"/admin/chaos", strings.NewReader(`{"error_rate":1}`))
	req.Header.Set("Authorization", "Bearer tok")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT /admin/chaos = %d", resp.StatusCode)
	}
	if code, _ := get(t, base+"/api/info"); code != http.StatusInternalServerError {
		t.Errorf("GET /api/info with error_rate=1 = %d, want 500", code)
	}
	if code, _ := get(t, base+"/healthz"); code != http.StatusOK {
		t.Errorf("GET /healthz with error_rate=1 = %d, want 200", code)
	}

	// Shutdown: readiness must fail during the drain while the server still
	// answers, then run must return cleanly and the port must close.
	start := time.Now()
	cancel()
	deadline := time.Now().Add(400 * time.Millisecond)
	for {
		code, _ := get(t, base+"/readyz")
		if code == http.StatusServiceUnavailable {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("/readyz still %d during drain", code)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if code, _ := get(t, base+"/healthz"); code != http.StatusOK {
		t.Errorf("GET /healthz during drain = %d, want 200", code)
	}

	if err := waitDone(t, done, 5*time.Second); err != nil {
		t.Fatalf("run returned %v", err)
	}
	if elapsed := time.Since(start); elapsed < 500*time.Millisecond {
		t.Errorf("shutdown took %v, want at least the 500ms drain delay", elapsed)
	}
	if _, err := client.Get(base + "/healthz"); err == nil {
		t.Error("server still accepting connections after run returned")
	}
}

func TestRunLetsInFlightRequestsFinish(t *testing.T) {
	base, cancel, done := startRun(t, map[string]string{
		"LATENCY_MS":     "400",
		"SHUTDOWN_DELAY": "0s",
	})

	type result struct {
		code int
		err  error
	}
	res := make(chan result, 1)
	go func() {
		resp, err := client.Get(base + "/api/info")
		if err != nil {
			res <- result{err: err}
			return
		}
		_ = resp.Body.Close()
		res <- result{code: resp.StatusCode}
	}()

	time.Sleep(100 * time.Millisecond) // the request is now inside the injected delay
	cancel()

	r := <-res
	if r.err != nil || r.code != http.StatusOK {
		t.Fatalf("in-flight request during shutdown = %d, %v; want 200", r.code, r.err)
	}
	if err := waitDone(t, done, 5*time.Second); err != nil {
		t.Fatalf("run returned %v", err)
	}
}

func TestRunShutdownTimeout(t *testing.T) {
	base, cancel, done := startRun(t, map[string]string{
		"LATENCY_MS":       "3000",
		"SHUTDOWN_DELAY":   "0s",
		"SHUTDOWN_TIMEOUT": "100ms",
	})

	go func() {
		if resp, err := client.Get(base + "/"); err == nil {
			_ = resp.Body.Close()
		}
	}()
	time.Sleep(100 * time.Millisecond)
	cancel()

	err := waitDone(t, done, 2*time.Second)
	if err == nil || !strings.Contains(err.Error(), "shutdown") {
		t.Fatalf("run returned %v, want a shutdown timeout error", err)
	}
}

func TestRunRejectsBadConfig(t *testing.T) {
	err := run(context.Background(), quietLog, envMap(map[string]string{"ERROR_RATE": "2"}), nil)
	if err == nil || !strings.Contains(err.Error(), "config") {
		t.Fatalf("run with ERROR_RATE=2 returned %v, want a config error", err)
	}
}

func TestRunFailsWhenPortIsTaken(t *testing.T) {
	ln, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	port := strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)

	err = run(context.Background(), quietLog, envMap(map[string]string{"PORT": port}), nil)
	if err == nil || !strings.Contains(err.Error(), "listen") {
		t.Fatalf("run on a taken port returned %v, want a listen error", err)
	}
}

func TestRunReportsBuildVersion(t *testing.T) {
	old := version
	version = "v-build"
	t.Cleanup(func() { version = old })

	base, _, _ := startRun(t, map[string]string{"SHUTDOWN_DELAY": "0s"})
	_, body := get(t, base+"/")
	var got map[string]string
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	if got["version"] != "v-build" {
		t.Errorf("version = %q, want the build version v-build", got["version"])
	}
}
