package microvm

import (
	"testing"
	"time"
)

// The lease is the instance's timeoutSeconds, 300 s by default, kept between
// 15 s and an hour.
func TestLease_Durations(t *testing.T) {
	for in, want := range map[time.Duration]time.Duration{
		0:                300 * time.Second,
		-time.Second:     300 * time.Second,
		10 * time.Second: 15 * time.Second,
		15 * time.Second: 15 * time.Second,
		2 * time.Minute:  2 * time.Minute,
		time.Hour:        time.Hour,
		2 * time.Hour:    time.Hour,
	} {
		if got := leaseDuration(in); got != want {
			t.Errorf("leaseDuration(%s) = %s, want %s", in, got, want)
		}
	}
}
