package autoscale

import (
	"fmt"
	"time"
)

// Options holds the scaling rules. The up and down thresholds must be apart:
// between them nothing happens, which keeps the number of servers steady.
type Options struct {
	Enabled      bool
	Min          int
	Max          int
	Interval     time.Duration // time between decisions
	Window       time.Duration // how far back p95 looks
	MinSamples   int           // requests needed before p95 is trusted
	UpInFlight   float64       // requests in flight per healthy server
	DownInFlight float64
	UpP95        time.Duration
	DownP95      time.Duration
	UpCooldown   time.Duration // wait after any change before scaling up
	DownCooldown time.Duration // load must stay low this long before scaling down
	ReplaceAfter time.Duration // how long a server may stay unhealthy
}

// Snapshot is what the autoscaler knows at one moment. Draining servers are
// left out, because they are already on their way out.
type Snapshot struct {
	Healthy     int
	Unhealthy   int           // includes Dead
	Dead        int           // unhealthy for at least ReplaceAfter
	Pending     int           // being started
	InFlight    float64       // average requests in flight, all healthy servers together
	P95         time.Duration // meaningless if Samples is 0
	Samples     int
	SinceChange time.Duration // since the last change to the number of servers
	QuietFor    time.Duration // how long the load has been low without a break
}

// Action is what to do next.
type Action int

// The possible actions. Up and Down change the count by one server.
const (
	Hold Action = iota
	Up
	Down
	Replace // remove one dead server; a later decision adds a new one if needed
	Blocked // would scale up, but Max is reached
)

// Decision is an action and the reason for it.
type Decision struct {
	Action Action
	Reason string
}

// Decide applies the rules to s. It has no side effects and reads no clock, so
// the same input always gives the same answer.
//
// Either signal being high is enough to scale up. Both must be low to scale
// down. Being short of servers hurts users; having one too many costs little.
func (o Options) Decide(s Snapshot) Decision {
	total := s.Healthy + s.Unhealthy + s.Pending
	switch {
	case s.Dead > 0:
		return Decision{Replace, "unhealthy for too long"}
	case s.Pending > 0:
		return Decision{Hold, "a server is starting"}
	case total < o.Min:
		return Decision{Up, fmt.Sprintf("%d servers is below the minimum of %d", total, o.Min)}
	case s.Healthy == 0:
		return Decision{Hold, "no healthy servers to measure"}
	}

	perServer := s.InFlight / float64(s.Healthy)
	trusted := s.Samples >= o.MinSamples

	high := ""
	if perServer > o.UpInFlight {
		high = fmt.Sprintf("%.1f requests in flight per server is above %g", perServer, o.UpInFlight)
	} else if trusted && s.P95 > o.UpP95 {
		high = fmt.Sprintf("p95 latency of %v is above %v", s.P95.Round(time.Millisecond), o.UpP95)
	}
	if high != "" {
		switch {
		case total >= o.Max:
			return Decision{Blocked, high}
		case s.SinceChange < o.UpCooldown:
			return Decision{Hold, "waiting for the cooldown"}
		default:
			return Decision{Up, high}
		}
	}

	// Checking QuietFor as well as SinceChange means that a short lull between
	// two bursts does not cost a server.
	if o.quiet(s) && s.Healthy > o.Min && min(s.QuietFor, s.SinceChange) >= o.DownCooldown {
		return Decision{Down, fmt.Sprintf("%.1f requests in flight per server is below %g", perServer, o.DownInFlight)}
	}
	return Decision{Hold, "load is within limits"}
}

// quiet reports whether both signals are low. Without enough requests p95 is
// unknown. That must not stop an idle system from shrinking, so then the
// in-flight count decides alone.
func (o Options) quiet(s Snapshot) bool {
	if s.Healthy == 0 {
		return false
	}
	return s.InFlight/float64(s.Healthy) < o.DownInFlight &&
		(s.Samples < o.MinSamples || s.P95 < o.DownP95)
}
