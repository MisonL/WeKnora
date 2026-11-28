package middleware

import (
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/gin-gonic/gin"
)

// auth_public_ratelimit.go — sliding-window IP rate limiter for the
// unauthenticated share-link endpoints (/auth/invitations/lookup and
// /auth/register-by-invite). Both surfaces accept a plaintext token
// from the request and either reveal tenant context (lookup) or
// create an account (register-by-invite); without a limiter an
// attacker can brute-force token guesses and hammer registration.
//
// The token is 256-bit so guessing the space is infeasible regardless,
// but the limiter still narrows the abuse window for partial-token
// leaks (e.g. via referrer / clipboard managers / accidental commits)
// and bounds the noise this endpoint can add to the user-create path.
//
// Local in-memory only — fine for typical deployments since both
// endpoints handle low absolute volumes; if/when WeKnora horizontally
// scales the auth surface, swap to the Redis-backed limiter in
// internal/ratelimit (shared with IM + embed surfaces).

// publicAuthRateLimitWindow is the rolling window length per IP.
const publicAuthRateLimitWindow = 60 * time.Second

// publicAuthRateLimitMax is the request budget per IP per window for
// each endpoint instance. 30/min comfortably covers a real user
// retrying a failed registration while clamping enumeration
// throughput to ~half a request per second.
const publicAuthRateLimitMax = 30

// publicAuthRateLimitCleanupInterval bounds map growth from one-off
// IPs that never come back.
const publicAuthRateLimitCleanupInterval = 2 * time.Minute

// maxRateLimitBuckets is a hard ceiling on per-limiter memory. The ticker
// above only reclaims buckets whose window has passed, so a burst of distinct
// addresses inside one window could otherwise grow the map without limit.
// Once the cap is reached, addresses without a bucket share one overflow
// bucket: they still meet a budget, and the map stops growing. Established
// buckets are untouched, so an overflow spell never resets a throttled
// caller's history.
const maxRateLimitBuckets = 100_000

const overflowBucketIP = "_overflow_"

type ipBucket struct {
	mu         sync.Mutex
	timestamps []time.Time
}

type ipRateLimiter struct {
	window     time.Duration
	max        int
	maxBuckets int
	buckets    sync.Map // string (IP) -> *ipBucket
	count      atomic.Int64
}

func newIPRateLimiter(window time.Duration, max int) *ipRateLimiter {
	l := &ipRateLimiter{window: window, max: max, maxBuckets: maxRateLimitBuckets}
	go l.cleanupLoop()
	return l
}

// bucketFor returns the bucket for ip, creating it only while the limiter is
// under its bucket cap; past the cap every new address lands in the shared
// overflow bucket instead.
func (l *ipRateLimiter) bucketFor(ip string) *ipBucket {
	if val, ok := l.buckets.Load(ip); ok {
		return val.(*ipBucket)
	}
	if l.count.Load() >= int64(l.maxBuckets) {
		ip = overflowBucketIP
	}
	val, loaded := l.buckets.LoadOrStore(ip, &ipBucket{})
	if !loaded {
		l.count.Add(1)
	}
	return val.(*ipBucket)
}

// allow returns whether the IP is within budget for the current window, and
// when it is not, how long until the oldest request leaves the window — the
// Retry-After the caller should advertise. Empty IP (proxy stripped
// X-Forwarded-For) is treated as a shared bucket — slightly over-restrictive
// vs. dropping the limit entirely, which would let a misconfigured proxy
// bypass the gate.
func (l *ipRateLimiter) allow(ip string) (bool, time.Duration) {
	if ip == "" {
		ip = "_unknown_"
	}
	now := time.Now()
	cutoff := now.Add(-l.window)

	b := l.bucketFor(ip)
	b.mu.Lock()
	defer b.mu.Unlock()

	kept := b.timestamps[:0]
	for _, t := range b.timestamps {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	b.timestamps = kept
	if len(b.timestamps) >= l.max {
		// The budget frees one slot when the oldest counted request ages out.
		return false, l.window - now.Sub(b.timestamps[0])
	}
	b.timestamps = append(b.timestamps, now)
	return true, 0
}

func (l *ipRateLimiter) cleanupLoop() {
	t := time.NewTicker(publicAuthRateLimitCleanupInterval)
	defer t.Stop()
	for range t.C {
		cutoff := time.Now().Add(-l.window)
		l.buckets.Range(func(k, v any) bool {
			b := v.(*ipBucket)
			b.mu.Lock()
			drop := len(b.timestamps) == 0 ||
				b.timestamps[len(b.timestamps)-1].Before(cutoff)
			b.mu.Unlock()
			if drop {
				if _, loaded := l.buckets.LoadAndDelete(k); loaded {
					l.count.Add(-1)
				}
			}
			return true
		})
	}
}

// publicAuthLimiter — package-singleton so each route registration
// shares a single bucket map per process. Each route still gets its
// own Gin handler that calls into this same limiter; per-route
// isolation isn't important here (real users don't hit both
// endpoints in the same window) but the shared state makes total
// budget per IP intuitive: 30/min across all share-link surfaces.
var publicAuthLimiter = newIPRateLimiter(
	publicAuthRateLimitWindow, publicAuthRateLimitMax)

// loginRateLimitMax is the budget for /auth/login. Sharing the share-link
// bucket let an attacker cheaply exhaust a shared NAT's login budget with
// invitation-lookup probes, turning the legitimate login into a 429.
// The same per-IP rate, an independent bucket.
const loginRateLimitMax = publicAuthRateLimitMax

var loginAuthLimiter = newIPRateLimiter(publicAuthRateLimitWindow, loginRateLimitMax)

// LoginRateLimit bounds /auth/login on its own bucket, so exhausting the
// share-link budget cannot deny login. Same per-IP budget, separate keys.
func LoginRateLimit() gin.HandlerFunc {
	return rateLimitWith(loginAuthLimiter)
}

// refreshRateLimitMax is the budget for /auth/refresh. Refresh is not a
// credential-guessing surface in the same sense as login: the caller already
// holds a signed token, so the limiter only bounds abuse. Sharing the login
// bucket made a busy NAT exhaust the budget for legitimate refresh traffic,
// and the SPA treats a failed refresh as a logout -- a 429 there logs out
// every user behind that address. Its own, larger bucket keeps the two
// independent.
const refreshRateLimitMax = 120

var refreshAuthLimiter = newIPRateLimiter(publicAuthRateLimitWindow, refreshRateLimitMax)

// PublicAuthRateLimit returns a Gin middleware that rate-limits the
// unauthenticated share-link endpoints by client IP. 429 is mapped
// through the project's AppError type so it flows through the same
// error middleware as the rest of the auth surface.
func PublicAuthRateLimit() gin.HandlerFunc {
	return rateLimitWith(publicAuthLimiter)
}

// RefreshRateLimit bounds /auth/refresh traffic without sharing the login
// bucket (see refreshRateLimitMax).
func RefreshRateLimit() gin.HandlerFunc {
	return rateLimitWith(refreshAuthLimiter)
}

func rateLimitWith(limiter *ipRateLimiter) gin.HandlerFunc {
	return func(c *gin.Context) {
		ip := c.ClientIP()
		allowed, retryAfter := limiter.allow(ip)
		if !allowed {
			// Round up so a client waiting exactly this many seconds finds a
			// free slot; a sub-second remainder still means "next second".
			seconds := int((retryAfter + time.Second - 1) / time.Second)
			if seconds < 1 {
				seconds = 1
			}
			c.Error(&apperrors.AppError{
				Code:              apperrors.ErrTooManyRequests,
				Message:           "too many requests; please retry shortly",
				HTTPCode:          http.StatusTooManyRequests,
				RetryAfterSeconds: seconds,
			})
			c.Abort()
			return
		}
		c.Next()
	}
}
