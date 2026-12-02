package wecom

import (
	"testing"
	"time"
)

// TestConnectionWasEstablished pins the shared-bot reconnect policy: a
// connection that authenticated and stayed up counts as established, so a
// later drop (for example another client taking the bot over) retries from
// the base delay instead of growing the exponential backoff. Without this,
// alternating clients make consecutive drops shorter than the 30s max-delay
// window and the delay climbs to 30s, widening the window in which messages
// go unanswered.
func TestConnectionWasEstablished(t *testing.T) {
	tests := []struct {
		name   string
		uptime time.Duration
		want   bool
	}{
		{"dropped immediately", 0, false},
		{"dropped before the stable window", defaultReconnectStableAfter - time.Millisecond, false},
		{"dropped right at the stable window", defaultReconnectStableAfter, true},
		{"dropped after a long session", 20 * time.Minute, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := connectionWasEstablished(tt.uptime); got != tt.want {
				t.Errorf("connectionWasEstablished(%v) = %v, want %v", tt.uptime, got, tt.want)
			}
		})
	}
	if defaultReconnectStableAfter <= 0 || defaultReconnectStableAfter >= defaultReconnectMaxDelay {
		t.Fatalf("defaultReconnectStableAfter = %v, want a positive value below the max delay", defaultReconnectStableAfter)
	}
}

// TestReconnectDelayOverflow guards against the bug where large attempt
// counters produced a negative time.Duration, bypassing the max-delay
// cap and causing a busy reconnect loop (e.g. "reconnecting in -1s").
func TestReconnectDelayOverflow(t *testing.T) {
	tests := []struct {
		name    string
		attempt int
		want    time.Duration
	}{
		{"zero attempt clamps to base", 0, defaultReconnectBaseDelay},
		{"negative attempt clamps to base", -5, defaultReconnectBaseDelay},
		{"attempt 1 = base", 1, defaultReconnectBaseDelay},
		{"attempt 2 = 2× base", 2, 2 * defaultReconnectBaseDelay},
		{"attempt 5 = 16s", 5, 16 * time.Second},
		{"attempt 6 caps at max", 6, defaultReconnectMaxDelay},
		{"attempt 100 caps at max", 100, defaultReconnectMaxDelay},
		{"attempt 4601 caps at max (regression)", 4601, defaultReconnectMaxDelay},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := reconnectDelay(tt.attempt)
			if got != tt.want {
				t.Errorf("reconnectDelay(%d) = %v, want %v", tt.attempt, got, tt.want)
			}
			if got <= 0 {
				t.Errorf("reconnectDelay(%d) returned non-positive %v — would cause busy loop", tt.attempt, got)
			}
		})
	}
}
