package pipeline

import (
	"testing"
	"time"
)

func TestNextBackoff(t *testing.T) {
	if StableResetAfter != 60*time.Second {
		t.Fatalf("StableResetAfter = %v, want 60s", StableResetAfter)
	}

	cases := []struct {
		attempt int
		want    time.Duration
	}{
		{attempt: -10, want: 1 * time.Second},
		{attempt: -1, want: 1 * time.Second},
		{attempt: 0, want: 1 * time.Second},
		{attempt: 1, want: 2 * time.Second},
		{attempt: 2, want: 4 * time.Second},
		{attempt: 3, want: 8 * time.Second},
		{attempt: 4, want: 16 * time.Second},
		{attempt: 5, want: 30 * time.Second},
		{attempt: 6, want: 30 * time.Second},
		{attempt: 99, want: 30 * time.Second},
	}

	for _, tc := range cases {
		if got := NextBackoff(tc.attempt); got != tc.want {
			t.Errorf("NextBackoff(%d) = %v, want %v", tc.attempt, got, tc.want)
		}
	}
}

func TestWithJitter(t *testing.T) {
	if got := WithJitter(0, 0.1); got != 0 {
		t.Fatalf("WithJitter(0, 0.1) = %v, want 0", got)
	}
	if got := WithJitter(5*time.Second, 0); got != 5*time.Second {
		t.Fatalf("WithJitter(5s, 0) = %v, want 5s", got)
	}

	base := 10 * time.Second
	minExpected := 9 * time.Second
	maxExpected := 11 * time.Second
	for i := 0; i < 100; i++ {
		got := WithJitter(base, 0.1)
		if got < minExpected || got > maxExpected {
			t.Fatalf("WithJitter(10s, 0.1) = %v, outside [%v, %v]", got, minExpected, maxExpected)
		}
	}

	for i := 0; i < 100; i++ {
		got := WithJitter(30*time.Second, 0.2)
		if got > 30*time.Second {
			t.Fatalf("WithJitter(30s, 0.2) = %v, exceeds 30s cap", got)
		}
	}
}
