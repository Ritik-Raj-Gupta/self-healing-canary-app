package chaos

import (
	"math"
	"sync"
	"testing"
	"time"
)

func TestValidate(t *testing.T) {
	for _, tc := range []struct {
		s  Settings
		ok bool
	}{
		{Settings{}, true},
		{Settings{ErrorRate: 1, LatencyMS: 60_000}, true},
		{Settings{ErrorRate: -0.1}, false},
		{Settings{ErrorRate: 1.1}, false},
		{Settings{ErrorRate: math.NaN()}, false},
		{Settings{LatencyMS: -1}, false},
		{Settings{LatencyMS: 60_001}, false},
	} {
		if err := tc.s.Validate(); (err == nil) != tc.ok {
			t.Errorf("Validate(%+v) = %v, want ok=%v", tc.s, err, tc.ok)
		}
	}
	if _, err := New(Settings{ErrorRate: 2}); err == nil {
		t.Error("New accepted an invalid error rate")
	}
}

func TestShouldFail(t *testing.T) {
	inj, err := New(Settings{ErrorRate: 0.25})
	if err != nil {
		t.Fatal(err)
	}
	inj.roll = func() float64 { return 0.2 }
	if !inj.ShouldFail() {
		t.Error("roll 0.2 < rate 0.25 should fail")
	}
	inj.roll = func() float64 { return 0.3 }
	if inj.ShouldFail() {
		t.Error("roll 0.3 >= rate 0.25 should not fail")
	}
	if err := inj.Set(Settings{}); err != nil {
		t.Fatal(err)
	}
	inj.roll = func() float64 { return 0 }
	if inj.ShouldFail() {
		t.Error("rate 0 should never fail")
	}
}

func TestLatencyAndSet(t *testing.T) {
	inj, _ := New(Settings{LatencyMS: 150})
	if got := inj.Latency(); got != 150*time.Millisecond {
		t.Errorf("Latency = %v", got)
	}
	if err := inj.Set(Settings{LatencyMS: -5}); err == nil {
		t.Error("Set accepted negative latency")
	}
	if got := inj.Latency(); got != 150*time.Millisecond {
		t.Errorf("invalid Set changed latency to %v", got)
	}
}

func TestConcurrentUse(t *testing.T) {
	inj, _ := New(Settings{})
	var wg sync.WaitGroup
	for w := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 500 {
				if w%2 == 0 {
					_ = inj.Set(Settings{ErrorRate: float64(i%10) / 10, LatencyMS: int64(i)})
				} else {
					_ = inj.ShouldFail()
					_ = inj.Latency()
					if s := inj.Settings(); s.Validate() != nil {
						t.Errorf("read invalid settings %+v", s)
					}
				}
			}
		}()
	}
	wg.Wait()
}

func TestRealRandomnessRespectsBounds(t *testing.T) {
	always, _ := New(Settings{ErrorRate: 1})
	never, _ := New(Settings{ErrorRate: 0})
	for range 1000 {
		if !always.ShouldFail() {
			t.Fatal("error_rate 1 let a request through")
		}
		if never.ShouldFail() {
			t.Fatal("error_rate 0 failed a request")
		}
	}
}
