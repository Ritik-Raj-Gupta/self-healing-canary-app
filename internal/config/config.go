// Package config loads the service configuration from environment variables.
package config

import (
	"fmt"
	"os"
	"strconv"
	"time"
)

// Config holds every runtime setting of the service.
type Config struct {
	// Port is the TCP port the HTTP server listens on.
	Port int
	// Version is reported by the API and the app_info metric. It overrides
	// the version baked in at build time when set.
	Version string
	// ErrorRate is the fraction (0..1) of API requests that fail with a 500.
	ErrorRate float64
	// Latency is extra delay added to every API request.
	Latency time.Duration
	// AdminToken enables the /admin endpoints when non-empty.
	AdminToken string
	// ShutdownDelay is how long the pod reports not-ready before the server
	// stops accepting connections, so load balancers can drain it.
	ShutdownDelay time.Duration
	// ShutdownTimeout bounds how long in-flight requests get to finish.
	ShutdownTimeout time.Duration
}

// Load reads the configuration from the environment, using lookup to read
// variables (os.LookupEnv in production).
func Load(lookup func(string) (string, bool), buildVersion string) (Config, error) {
	if lookup == nil {
		lookup = os.LookupEnv
	}
	cfg := Config{
		Port:            8080,
		Version:         buildVersion,
		ShutdownDelay:   5 * time.Second,
		ShutdownTimeout: 10 * time.Second,
	}

	if v, ok := lookup("PORT"); ok && v != "" {
		p, err := strconv.Atoi(v)
		if err != nil || p < 1 || p > 65535 {
			return cfg, fmt.Errorf("PORT: invalid port %q", v)
		}
		cfg.Port = p
	}
	if v, ok := lookup("APP_VERSION"); ok && v != "" {
		cfg.Version = v
	}
	if v, ok := lookup("ERROR_RATE"); ok && v != "" {
		r, err := strconv.ParseFloat(v, 64)
		if err != nil || !(r >= 0 && r <= 1) { // also rejects NaN
			return cfg, fmt.Errorf("ERROR_RATE: must be a number between 0 and 1, got %q", v)
		}
		cfg.ErrorRate = r
	}
	if v, ok := lookup("LATENCY_MS"); ok && v != "" {
		ms, err := strconv.Atoi(v)
		if err != nil || ms < 0 {
			return cfg, fmt.Errorf("LATENCY_MS: must be a non-negative integer, got %q", v)
		}
		cfg.Latency = time.Duration(ms) * time.Millisecond
	}
	if v, ok := lookup("ADMIN_TOKEN"); ok {
		cfg.AdminToken = v
	}
	var err error
	if cfg.ShutdownDelay, err = duration(lookup, "SHUTDOWN_DELAY", cfg.ShutdownDelay); err != nil {
		return cfg, err
	}
	if cfg.ShutdownTimeout, err = duration(lookup, "SHUTDOWN_TIMEOUT", cfg.ShutdownTimeout); err != nil {
		return cfg, err
	}
	return cfg, nil
}

func duration(lookup func(string) (string, bool), key string, def time.Duration) (time.Duration, error) {
	v, ok := lookup(key)
	if !ok || v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < 0 {
		return def, fmt.Errorf("%s: must be a non-negative duration such as 5s, got %q", key, v)
	}
	return d, nil
}
