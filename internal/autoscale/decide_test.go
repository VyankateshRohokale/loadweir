package autoscale

import (
	"testing"
	"time"
)

var rules = Options{
	Min: 2, Max: 5, MinSamples: 20,
	UpInFlight: 8, DownInFlight: 3,
	UpP95: 200 * time.Millisecond, DownP95: 100 * time.Millisecond,
	UpCooldown: 5 * time.Second, DownCooldown: 30 * time.Second,
}

func TestDecide(t *testing.T) {
	const fast, slow = 20 * time.Millisecond, 500 * time.Millisecond
	tests := map[string]struct {
		s    Snapshot
		want Action
	}{
		"busy":                          {Snapshot{Healthy: 3, InFlight: 27, P95: fast, Samples: 99}, Up},
		"slow":                          {Snapshot{Healthy: 3, InFlight: 3, P95: slow, Samples: 99}, Up},
		"slow, but too few requests":    {Snapshot{Healthy: 2, InFlight: 1, P95: slow, Samples: 19}, Hold},
		"exactly at the up threshold":   {Snapshot{Healthy: 3, InFlight: 24, P95: fast, Samples: 99}, Hold},
		"between the thresholds":        {Snapshot{Healthy: 3, InFlight: 15, P95: fast, Samples: 99}, Hold},
		"quiet":                         {Snapshot{Healthy: 3, InFlight: 3, P95: fast, Samples: 99}, Down},
		"few in flight, middling p95":   {Snapshot{Healthy: 3, InFlight: 3, P95: 150 * time.Millisecond, Samples: 99}, Hold},
		"idle":                          {Snapshot{Healthy: 3}, Down},
		"idle at the minimum":           {Snapshot{Healthy: 2}, Hold},
		"busy at the maximum":           {Snapshot{Healthy: 5, InFlight: 99}, Blocked},
		"unhealthy ones count to max":   {Snapshot{Healthy: 4, Unhealthy: 1, InFlight: 99}, Blocked},
		"below the minimum":             {Snapshot{Healthy: 1}, Up},
		"everything is gone":            {Snapshot{}, Up},
		"already starting one":          {Snapshot{Healthy: 1, Pending: 1, InFlight: 99}, Hold},
		"dead server first":             {Snapshot{Healthy: 5, Unhealthy: 1, Dead: 1, InFlight: 99}, Replace},
		"all unhealthy for a moment":    {Snapshot{Unhealthy: 2}, Hold},
		"do not shrink below min alive": {Snapshot{Healthy: 2, Unhealthy: 1}, Hold},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			tc.s.SinceChange, tc.s.QuietFor = time.Hour, time.Hour
			if got := rules.Decide(tc.s); got.Action != tc.want {
				t.Errorf("got %+v, want action %v", got, tc.want)
			}
		})
	}
}

func TestCooldowns(t *testing.T) {
	busy, idle := Snapshot{Healthy: 3, InFlight: 99}, Snapshot{Healthy: 3}
	tests := []struct {
		s     Snapshot
		since time.Duration
		want  Action
	}{
		{busy, 4 * time.Second, Hold},
		{busy, 5 * time.Second, Up},
		{idle, 29 * time.Second, Hold},
		{idle, 30 * time.Second, Down},
		{Snapshot{Healthy: 1}, 0, Up}, // too few servers is urgent
	}
	for _, tc := range tests {
		tc.s.SinceChange, tc.s.QuietFor = tc.since, time.Hour
		if got := rules.Decide(tc.s); got.Action != tc.want {
			t.Errorf("%v after a change: got %+v, want action %v", tc.since, got, tc.want)
		}
	}
}

// For every steady load, the count must settle and then stay put. This is what
// "does not flap" means.
func TestSteadyLoadNeverFlaps(t *testing.T) {
	for load := 0.0; load <= 60; load += 0.5 {
		for start := rules.Min; start <= rules.Max; start++ {
			servers, ups, downs := start, 0, 0
			for range 50 {
				switch rules.Decide(Snapshot{Healthy: servers, InFlight: load, SinceChange: time.Hour, QuietFor: time.Hour}).Action {
				case Up:
					servers++
					ups++
				case Down:
					servers--
					downs++
				}
			}
			if ups > 0 && downs > 0 {
				t.Errorf("load %v from %d servers: %d ups and %d downs", load, start, ups, downs)
			}
		}
	}
}

func TestP95(t *testing.T) {
	l := NewLatency(time.Minute)
	if _, n := l.P95(); n != 0 {
		t.Errorf("empty window has %d samples", n)
	}
	for i := 100; i >= 1; i-- {
		l.Record(time.Duration(i) * time.Millisecond)
	}
	if p, n := l.P95(); p != 95*time.Millisecond || n != 100 {
		t.Errorf("p95 = %v of %d, want 95ms of 100", p, n)
	}
	l.Reset()
	l.Record(7 * time.Millisecond)
	if p, n := l.P95(); p != 7*time.Millisecond || n != 1 {
		t.Errorf("p95 = %v of %d, want 7ms of 1", p, n)
	}
	for range maxSamples {
		l.Record(time.Millisecond)
	}
	if p, n := l.P95(); p != time.Millisecond || n != maxSamples {
		t.Errorf("p95 = %v of %d, want 1ms of %d", p, n, maxSamples)
	}
}
