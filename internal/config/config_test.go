package config

import (
	"testing"
	"time"
)

func env(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

func TestDefaults(t *testing.T) {
	cfg, err := Load(env(nil), "v1")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Port != 8080 || cfg.Version != "v1" || cfg.ErrorRate != 0 || cfg.Latency != 0 ||
		cfg.AdminToken != "" || cfg.ShutdownDelay != 5*time.Second || cfg.ShutdownTimeout != 10*time.Second {
		t.Errorf("unexpected defaults: %+v", cfg)
	}
}

func TestOverrides(t *testing.T) {
	cfg, err := Load(env(map[string]string{
		"PORT":             "9090",
		"APP_VERSION":      "v2",
		"ERROR_RATE":       "0.3",
		"LATENCY_MS":       "250",
		"ADMIN_TOKEN":      "tok",
		"SHUTDOWN_DELAY":   "0s",
		"SHUTDOWN_TIMEOUT": "30s",
	}), "v1")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Port != 9090 || cfg.Version != "v2" || cfg.ErrorRate != 0.3 ||
		cfg.Latency != 250*time.Millisecond || cfg.AdminToken != "tok" ||
		cfg.ShutdownDelay != 0 || cfg.ShutdownTimeout != 30*time.Second {
		t.Errorf("unexpected config: %+v", cfg)
	}
}

func TestInvalid(t *testing.T) {
	for k, v := range map[string]string{
		"PORT":             "http",
		"ERROR_RATE":       "1.5",
		"LATENCY_MS":       "-1",
		"SHUTDOWN_DELAY":   "soon",
		"SHUTDOWN_TIMEOUT": "-1s",
	} {
		if _, err := Load(env(map[string]string{k: v}), "v1"); err == nil {
			t.Errorf("%s=%q accepted", k, v)
		}
	}
}

func TestPortBounds(t *testing.T) {
	for _, v := range []string{"0", "-1", "65536", "8080x"} {
		if _, err := Load(env(map[string]string{"PORT": v}), "v1"); err == nil {
			t.Errorf("PORT=%q accepted", v)
		}
	}
	for _, v := range []string{"1", "65535"} {
		if _, err := Load(env(map[string]string{"PORT": v}), "v1"); err != nil {
			t.Errorf("PORT=%q rejected: %v", v, err)
		}
	}
}

func TestErrorRateBounds(t *testing.T) {
	for _, v := range []string{"0", "1", "0.05"} {
		if _, err := Load(env(map[string]string{"ERROR_RATE": v}), "v1"); err != nil {
			t.Errorf("ERROR_RATE=%q rejected: %v", v, err)
		}
	}
	for _, v := range []string{"-0.01", "1.01", "50%", "NaN"} {
		if _, err := Load(env(map[string]string{"ERROR_RATE": v}), "v1"); err == nil {
			t.Errorf("ERROR_RATE=%q accepted", v)
		}
	}
}

func TestEmptyValuesKeepDefaults(t *testing.T) {
	cfg, err := Load(env(map[string]string{
		"PORT": "", "APP_VERSION": "", "ERROR_RATE": "", "LATENCY_MS": "",
		"SHUTDOWN_DELAY": "", "SHUTDOWN_TIMEOUT": "",
	}), "v1")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Port != 8080 || cfg.Version != "v1" || cfg.ShutdownDelay != 5*time.Second {
		t.Errorf("empty values changed defaults: %+v", cfg)
	}
}

func TestNilLookupReadsProcessEnv(t *testing.T) {
	t.Setenv("PORT", "9191")
	t.Setenv("APP_VERSION", "from-env")
	cfg, err := Load(nil, "v1")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Port != 9191 || cfg.Version != "from-env" {
		t.Errorf("nil lookup did not read the environment: %+v", cfg)
	}
}
