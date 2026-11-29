package im

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

// A release after the counter expired (or after a failed acquisition) must not
// leave a negative count behind: the negative value persists without a TTL and
// then lets the gate admit more workers than configured.
func TestReleaseGlobalGateNeverGoesNegative(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	q := &qaQueue{redis: rdb, globalMaxWorkers: 1}
	ctx := context.Background()

	// Acquire and release normally: the count returns to zero.
	release, ok, err := q.acquireGlobalGate(ctx)
	if !ok || err != nil {
		t.Fatalf("acquire: ok=%v err=%v", ok, err)
	}
	release()

	// A late release (the expired-key case) must not create -1.
	q.releaseGlobalGate()
	got, _ := rdb.Get(ctx, RedisKeyGlobalGate).Int64()
	if got < 0 {
		t.Fatalf("global gate count went negative: %d", got)
	}
}

// The slot must stay reserved for the whole turn: a turn that outlives the
// gate TTL would otherwise let a second request in at a limit of one.
func TestAcquiredGateOutlivesTheGateTTL(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	q := &qaQueue{redis: rdb, globalMaxWorkers: 1, gateRenewInterval: 20 * time.Millisecond}
	ctx := context.Background()

	release, ok, err := q.acquireGlobalGate(ctx)
	if !ok || err != nil {
		t.Fatalf("acquire: ok=%v err=%v", ok, err)
	}
	defer release()

	// Advance virtual time past the original TTL in steps shorter than it,
	// letting the holder's heartbeat renew between steps. Without renewal the
	// key is gone after the first step.
	for i := 0; i < 2; i++ {
		mr.FastForward(globalGateTTL/2 + 30*time.Second)
		time.Sleep(100 * time.Millisecond)
	}
	shortCtx, cancel := context.WithTimeout(ctx, 1200*time.Millisecond)
	defer cancel()
	_, secondOK, _ := q.acquireGlobalGate(shortCtx)
	if secondOK {
		t.Fatal("a second worker was admitted while the first still held the only slot")
	}
}
