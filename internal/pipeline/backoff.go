package pipeline

import (
	"math/rand/v2"
	"time"
)

// StableResetAfter is the minimum continuous streaming duration before
// reconnect backoff attempts are reset to zero.
const StableResetAfter = 60 * time.Second

const maxBackoff = 30 * time.Second

// NextBackoff returns the capped exponential reconnect delay for the given
// zero-based failure attempt: 0->1s, 1->2s, 2->4s, 3->8s, 4->16s, >=5->30s.
// Negative attempt values are treated as 0.
func NextBackoff(attempt int) time.Duration {
	if attempt < 0 {
		attempt = 0
	}
	if attempt >= 5 {
		return maxBackoff
	}
	d := time.Second << uint(attempt)
	if d > maxBackoff {
		return maxBackoff
	}
	return d
}

// WithJitter applies symmetric random jitter of +/-frac to d, capped at 30s.
// Non-positive durations or jitter fractions return d unchanged.
func WithJitter(d time.Duration, frac float64) time.Duration {
	if d <= 0 || frac <= 0 {
		return d
	}
	if frac > 1 {
		frac = 1
	}
	// Uniform offset in [-frac, +frac].
	delta := float64(d) * frac * (2*rand.Float64() - 1)
	out := time.Duration(float64(d) + delta)
	if out < 0 {
		out = 0
	}
	if out > maxBackoff {
		out = maxBackoff
	}
	return out
}
