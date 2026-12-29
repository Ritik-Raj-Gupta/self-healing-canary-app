// Package chaos injects configurable faults (errors and latency) into
// requests, so a bad canary release can be simulated on demand.
package chaos

import (
	"errors"
	"math/rand/v2"
	"sync"
	"time"
)

// Settings describe the faults to inject.
type Settings struct {
	// ErrorRate is the fraction (0..1) of requests that should fail.
	ErrorRate float64 `json:"error_rate"`
	// LatencyMS is extra delay, in milliseconds, added to each request.
	LatencyMS int64 `json:"latency_ms"`
}

// Validate reports whether s holds usable values.
func (s Settings) Validate() error {
	if !(s.ErrorRate >= 0 && s.ErrorRate <= 1) { // also rejects NaN
		return errors.New("error_rate must be between 0 and 1")
	}
	if s.LatencyMS < 0 || s.LatencyMS > 60_000 {
		return errors.New("latency_ms must be between 0 and 60000")
	}
	return nil
}

// Injector decides, per request, whether to fail and how long to wait.
// It is safe for concurrent use and can be reconfigured at runtime.
type Injector struct {
	mu       sync.RWMutex
	settings Settings
	// roll returns a value in [0, 1); replaceable in tests.
	roll func() float64
}

// New returns an Injector with the given initial settings.
func New(s Settings) (*Injector, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	return &Injector{settings: s, roll: rand.Float64}, nil
}

// Settings returns the current settings.
func (i *Injector) Settings() Settings {
	i.mu.RLock()
	defer i.mu.RUnlock()
	return i.settings
}

// Set replaces the current settings.
func (i *Injector) Set(s Settings) error {
	if err := s.Validate(); err != nil {
		return err
	}
	i.mu.Lock()
	i.settings = s
	i.mu.Unlock()
	return nil
}

// Latency returns the delay to add to a request.
func (i *Injector) Latency() time.Duration {
	return time.Duration(i.Settings().LatencyMS) * time.Millisecond
}

// ShouldFail reports whether the current request should fail.
func (i *Injector) ShouldFail() bool {
	rate := i.Settings().ErrorRate
	if rate <= 0 {
		return false
	}
	return i.roll() < rate
}
