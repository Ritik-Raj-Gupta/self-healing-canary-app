// Package server implements the HTTP API of the canary app.
package server

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/Ritik-Raj-Gupta/self-healing-canary-app/internal/chaos"
)

// Options configure a Server.
type Options struct {
	Version    string
	AdminToken string
	Chaos      *chaos.Injector
	Logger     *slog.Logger
}

// Server holds the handlers and the state they share.
type Server struct {
	version    string
	hostname   string
	adminToken string
	chaos      *chaos.Injector
	log        *slog.Logger
	metrics    *Metrics
	ready      atomic.Bool
	started    time.Time
	handler    http.Handler
}

// New builds a Server. It starts out ready.
func New(opts Options) *Server {
	host, _ := os.Hostname()
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Chaos == nil {
		opts.Chaos, _ = chaos.New(chaos.Settings{})
	}
	s := &Server{
		version:    opts.Version,
		hostname:   host,
		adminToken: opts.AdminToken,
		chaos:      opts.Chaos,
		log:        opts.Logger,
		metrics:    NewMetrics(opts.Version),
		started:    time.Now(),
	}
	s.ready.Store(true)
	s.handler = s.routes()
	return s
}

// Handler returns the root HTTP handler.
func (s *Server) Handler() http.Handler { return s.handler }

// SetReady flips the readiness probe; set false while shutting down.
func (s *Server) SetReady(ready bool) { s.ready.Store(ready) }

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()

	// Application endpoints: these are what users hit, so faults apply.
	mux.Handle("GET /{$}", s.withChaos(http.HandlerFunc(s.handleRoot)))
	mux.Handle("GET /api/info", s.withChaos(http.HandlerFunc(s.handleInfo)))

	// Operational endpoints: never faulted, so probes and scrapes stay honest.
	mux.HandleFunc("GET /healthz", s.handleHealthz)
	mux.HandleFunc("GET /readyz", s.handleReadyz)
	mux.Handle("GET /metrics", promhttp.HandlerFor(s.metrics.registry, promhttp.HandlerOpts{}))

	// Admin endpoints exist only when a token is configured.
	if s.adminToken != "" {
		mux.Handle("GET /admin/chaos", s.requireAdmin(http.HandlerFunc(s.handleGetChaos)))
		mux.Handle("PUT /admin/chaos", s.requireAdmin(http.HandlerFunc(s.handlePutChaos)))
	}

	return s.recoverPanics(s.metrics.instrument(mux))
}

type infoResponse struct {
	Service   string         `json:"service"`
	Version   string         `json:"version"`
	Hostname  string         `json:"hostname"`
	Uptime    string         `json:"uptime"`
	Chaos     chaos.Settings `json:"chaos"`
	Timestamp time.Time      `json:"timestamp"`
}

func (s *Server) handleRoot(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{
		"message":  "Hello from the self-healing canary app",
		"version":  s.version,
		"hostname": s.hostname,
	})
}

func (s *Server) handleInfo(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, infoResponse{
		Service:   "self-healing-canary-app",
		Version:   s.version,
		Hostname:  s.hostname,
		Uptime:    time.Since(s.started).Round(time.Second).String(),
		Chaos:     s.chaos.Settings(),
		Timestamp: time.Now().UTC(),
	})
}

func (s *Server) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleReadyz(w http.ResponseWriter, _ *http.Request) {
	if !s.ready.Load() {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "shutting down"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
}

func (s *Server) handleGetChaos(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.chaos.Settings())
}

func (s *Server) handlePutChaos(w http.ResponseWriter, r *http.Request) {
	var in chaos.Settings
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return
	}
	if err := s.chaos.Set(in); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.log.Warn("chaos settings changed", "error_rate", in.ErrorRate, "latency_ms", in.LatencyMS)
	writeJSON(w, http.StatusOK, in)
}

// withChaos applies the configured latency and error rate to a handler.
func (s *Server) withChaos(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if d := s.chaos.Latency(); d > 0 {
			t := time.NewTimer(d)
			select {
			case <-t.C:
			case <-r.Context().Done():
				t.Stop()
				return
			}
		}
		if s.chaos.ShouldFail() {
			writeError(w, http.StatusInternalServerError, "injected failure")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) requireAdmin(next http.Handler) http.Handler {
	want := []byte("Bearer " + s.adminToken)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := []byte(strings.TrimSpace(r.Header.Get("Authorization")))
		if subtle.ConstantTimeCompare(got, want) != 1 {
			w.Header().Set("WWW-Authenticate", `Bearer realm="admin"`)
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) recoverPanics(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				if err, ok := v.(error); ok && errors.Is(err, http.ErrAbortHandler) {
					panic(v)
				}
				s.log.Error("panic serving request", "path", r.URL.Path, "panic", v)
				writeError(w, http.StatusInternalServerError, "internal error")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}
