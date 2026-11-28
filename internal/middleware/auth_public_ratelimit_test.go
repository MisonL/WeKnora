package middleware

import (
	"fmt"
	"testing"
	"time"
)

// bucketCount reports how many buckets the limiter holds.
func bucketCount(l *ipRateLimiter) int {
	n := 0
	l.buckets.Range(func(any, any) bool { n++; return true })
	return n
}

// The map must be bounded: a burst of distinct addresses inside one window
// would otherwise add a bucket each, and the ticker only reclaims expired
// ones. Past the cap, new addresses share one overflow bucket instead.
func TestRateLimiterBoundsBucketCardinality(t *testing.T) {
	limiter := &ipRateLimiter{window: time.Minute, max: 2, maxBuckets: 2}

	if ok, _ := limiter.allow("10.0.0.1"); !ok {
		t.Fatal("first address must get its full budget")
	}
	if ok, _ := limiter.allow("10.0.0.1"); !ok {
		t.Fatal("second request from the first address must be allowed")
	}
	if ok, retryAfter := limiter.allow("10.0.0.1"); ok {
		t.Fatal("third request from the first address must be throttled")
	} else if retryAfter <= 0 || retryAfter > time.Minute {
		t.Fatalf("retryAfter = %v, want within (0, window]", retryAfter)
	}
	if ok, _ := limiter.allow("10.0.0.2"); !ok {
		t.Fatal("second address must get its own budget")
	}

	// Cap reached: these two share the overflow bucket.
	if ok, _ := limiter.allow("10.0.0.3"); !ok {
		t.Fatal("overflow bucket must start with a full budget")
	}
	if ok, _ := limiter.allow("10.0.0.4"); !ok {
		t.Fatal("overflow bucket must still have one request of budget")
	}
	if ok, _ := limiter.allow("10.0.0.5"); ok {
		t.Fatal("a third new address must be throttled by the shared overflow budget")
	}
	if got := bucketCount(limiter); got > limiter.maxBuckets+1 {
		t.Fatalf("bucket count = %d, want at most %d (cap + overflow)", got, limiter.maxBuckets+1)
	}

	// Established buckets keep their own accounting.
	if ok, _ := limiter.allow("10.0.0.2"); !ok {
		t.Fatal("the second address still has one request of its own budget left")
	}
	if ok, _ := limiter.allow("10.0.0.2"); ok {
		t.Fatal("the second address's budget must not be reset by overflow traffic")
	}
}

// Cleanup must keep the count honest, or the cap would latch shut after the
// first sweep once enough buckets have come and gone.
func TestRateLimiterCleanupReclaimsCount(t *testing.T) {
	limiter := &ipRateLimiter{window: 10 * time.Millisecond, max: 1, maxBuckets: 2}
	for i := 0; i < 2; i++ {
		if ok, _ := limiter.allow(fmt.Sprintf("10.0.1.%d", i)); !ok {
			t.Fatalf("address %d should be allowed", i)
		}
	}
	time.Sleep(20 * time.Millisecond)
	// Manually run one sweep instead of waiting for the ticker.
	cutoff := time.Now().Add(-limiter.window)
	limiter.buckets.Range(func(k, v any) bool {
		b := v.(*ipBucket)
		b.mu.Lock()
		drop := len(b.timestamps) == 0 || b.timestamps[len(b.timestamps)-1].Before(cutoff)
		b.mu.Unlock()
		if drop {
			if _, loaded := limiter.buckets.LoadAndDelete(k); loaded {
				limiter.count.Add(-1)
			}
		}
		return true
	})
	if got := limiter.count.Load(); got != 0 {
		t.Fatalf("count after sweep = %d, want 0", got)
	}
	if ok, _ := limiter.allow("10.0.1.9"); !ok {
		t.Fatal("after reclamation a fresh address must get its own bucket")
	}
}
