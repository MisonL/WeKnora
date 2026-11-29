package im

import (
	"context"
	"fmt"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/redis/go-redis/v9"
)

const (
	// defaultMaxQueueSize is the maximum number of pending QA requests in the queue.
	defaultMaxQueueSize = 50
	// defaultMaxPerUser limits how many requests a single user can have queued.
	defaultMaxPerUser = 3
	// defaultWorkers is the default number of concurrent QA workers.
	defaultWorkers = 5
	// queueTimeout is how long a request can wait in the queue before being discarded.
	queueTimeout = 60 * time.Second
	// redisQueueUserTTL is the TTL for per-user queue counters in Redis.
	redisQueueUserTTL = 5 * time.Minute
	// globalGateTTL is the TTL for the global active-worker counter in Redis.
	// Acts as a safety net: if all instances crash without decrementing, the
	// counter self-heals after this duration.
	globalGateTTL = 5 * time.Minute
	// globalGateRetryInterval is how long a worker waits before retrying when the
	// global concurrency limit is reached.
	globalGateRetryInterval = 500 * time.Millisecond
)

// qaRequest represents a QA request waiting in the queue.
type qaRequest struct {
	ctx       context.Context
	cancel    context.CancelFunc
	msg       *IncomingMessage
	session   *types.Session
	agent     *types.CustomAgent
	adapter   Adapter
	channel   *IMChannel
	channelID string

	// tenant is used to resolve provider:// URLs in outbound replies (scheme-aware).
	tenant *types.Tenant

	// userKey is "channelID:userID:chatID", used for per-user limits and /stop.
	userKey    string
	enqueuedAt time.Time
	// releaseUser owns this request's confirmed Redis reservation, or is a
	// no-op when reservation was bypassed. Assigned by Enqueue.
	releaseUser func()
}

// QueueMetrics exposes observable queue state.
type QueueMetrics struct {
	// Depth is the current number of requests waiting in the queue.
	Depth int
	// ActiveWorkers is the number of workers currently executing a QA request.
	ActiveWorkers int64
	// TotalEnqueued is the cumulative number of requests enqueued.
	TotalEnqueued int64
	// TotalProcessed is the cumulative number of requests dequeued and executed.
	TotalProcessed int64
	// TotalRejected is the cumulative number of requests rejected (queue full / per-user limit).
	TotalRejected int64
	// TotalTimeout is the cumulative number of requests discarded due to queue timeout.
	TotalTimeout int64
}

// qaQueue is a bounded, per-user-limited request queue with a fixed worker pool.
type qaQueue struct {
	mu         sync.Mutex
	cond       *sync.Cond
	queue      []*qaRequest
	maxSize    int
	maxPerUser int
	workers    int
	perUser    map[string]int // userKey → queued count
	closed     bool

	// redis is the optional Redis client for global per-user counting.
	// When nil, only local per-user limits are enforced.
	redis *redis.Client

	// globalMaxWorkers is the maximum number of QA requests executing
	// concurrently across all instances. 0 means no global limit.
	// Enforced via Redis INCR/DECR on RedisKeyGlobalGate.
	globalMaxWorkers int

	// gateRenewInterval overrides the global gate heartbeat interval in tests;
	// zero uses half of globalGateTTL.
	gateRenewInterval time.Duration

	// metrics
	activeWorkers  atomic.Int64
	totalEnqueued  atomic.Int64
	totalProcessed atomic.Int64
	totalRejected  atomic.Int64
	totalTimeout   atomic.Int64

	// handler is called by workers to execute the QA request.
	handler func(req *qaRequest)
}

// newQAQueue creates a new bounded queue with the given worker count.
// globalMaxWorkers controls cross-instance concurrency (0 = no limit).
// redisClient may be nil for single-instance mode.
func newQAQueue(workers, maxSize, maxPerUser, globalMaxWorkers int, handler func(req *qaRequest), redisClient *redis.Client) *qaQueue {
	q := &qaQueue{
		queue:            make([]*qaRequest, 0, maxSize),
		maxSize:          maxSize,
		maxPerUser:       maxPerUser,
		workers:          workers,
		globalMaxWorkers: globalMaxWorkers,
		perUser:          make(map[string]int),
		redis:            redisClient,
		handler:          handler,
	}
	q.cond = sync.NewCond(&q.mu)
	return q
}

// Start launches the worker goroutines and the metrics reporter. Call Stop to shut down.
func (q *qaQueue) Start(stopCh <-chan struct{}) {
	for i := 0; i < q.workers; i++ {
		go q.runWorker(i)
	}
	go q.metricsLoop(stopCh)
}

// Stop signals all workers to exit after draining.
func (q *qaQueue) Stop() {
	q.mu.Lock()
	q.closed = true
	q.mu.Unlock()
	q.cond.Broadcast()
}

// Enqueue adds a request to the queue. Returns the queue position (0-based)
// or an error if the queue is full or per-user limit is reached.
func (q *qaQueue) Enqueue(req *qaRequest) (position int, err error) {
	// Check global per-user limit via Redis before acquiring local lock.
	releaseUser, err := q.redisCheckAndIncrUser(context.Background(), req.userKey)
	if err != nil {
		q.totalRejected.Add(1)
		return 0, err
	}
	req.releaseUser = releaseUser

	q.mu.Lock()
	defer q.mu.Unlock()

	if q.closed {
		req.releaseUser()
		return 0, fmt.Errorf("queue is closed")
	}

	if len(q.queue) >= q.maxSize {
		req.releaseUser()
		q.totalRejected.Add(1)
		return 0, fmt.Errorf("queue full (%d/%d)", len(q.queue), q.maxSize)
	}

	// Local per-user check: only useful when Redis is nil (single-instance mode).
	// When Redis is available, redisCheckAndIncrUser already enforces the global
	// per-user limit across all instances, making this local check redundant.
	if q.redis == nil && q.perUser[req.userKey] >= q.maxPerUser {
		q.totalRejected.Add(1)
		return 0, fmt.Errorf("per-user queue limit reached (%d/%d)", q.perUser[req.userKey], q.maxPerUser)
	}

	req.enqueuedAt = time.Now()
	q.queue = append(q.queue, req)
	if q.redis == nil {
		q.perUser[req.userKey]++
	}
	q.totalEnqueued.Add(1)
	pos := len(q.queue) - 1

	q.cond.Signal()
	return pos, nil
}

// Remove cancels and removes a queued request by userKey.
// Returns true if a request was found and removed.
func (q *qaQueue) Remove(userKey string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()

	for i, req := range q.queue {
		if req.userKey == userKey {
			req.cancel()
			q.queue = append(q.queue[:i], q.queue[i+1:]...)
			if q.redis == nil {
				q.perUser[userKey]--
				if q.perUser[userKey] <= 0 {
					delete(q.perUser, userKey)
				}
			}
			req.releaseUser()
			return true
		}
	}
	return false
}

// Metrics returns a snapshot of the queue's observable state.
func (q *qaQueue) Metrics() QueueMetrics {
	q.mu.Lock()
	depth := len(q.queue)
	q.mu.Unlock()

	return QueueMetrics{
		Depth:          depth,
		ActiveWorkers:  q.activeWorkers.Load(),
		TotalEnqueued:  q.totalEnqueued.Load(),
		TotalProcessed: q.totalProcessed.Load(),
		TotalRejected:  q.totalRejected.Load(),
		TotalTimeout:   q.totalTimeout.Load(),
	}
}

func (q *qaQueue) runWorker(id int) {
	for {
		req := q.dequeue()
		if req == nil {
			return // queue closed
		}
		q.processRequest(id, req)
	}
}

// processRequest runs a single dequeued request behind a panic barrier so a
// panicking QA handler cannot take down the whole process (and every other
// conversation in flight). Slot release (global gate + per-user counter) lives
// in one deferred block that runs on both the normal and the panic path, so
// neither counter can leak when a panic unwinds mid-request.
func (q *qaQueue) processRequest(id int, req *qaRequest) {
	var gateRelease func()
	var working bool
	defer func() {
		r := recover()
		if r != nil {
			logger.Errorf(req.ctx, "[IM] QA worker panicked (worker=%d user=%s): %v\n%s",
				id, req.msg.UserID, r, debug.Stack())
		}
		if working {
			q.activeWorkers.Add(-1)
		}
		if gateRelease != nil {
			gateRelease()
		}
		req.releaseUser()
		if r != nil {
			// Reply with the fixed fallback text; panic internals must never
			// reach the user. safeSendReply keeps the barrier itself crash-proof.
			q.safeSendReply(req, imErrorFallback)
			req.cancel()
		}
	}()

	// Skip requests that have been cancelled or timed out while queued.
	if req.ctx.Err() != nil {
		q.totalTimeout.Add(1)
		return
	}

	waitDuration := time.Since(req.enqueuedAt)
	if waitDuration > queueTimeout {
		q.totalTimeout.Add(1)
		logger.Warnf(req.ctx, "[IM] Queue timeout: user=%s waited=%s, discarding", req.msg.UserID, waitDuration)
		_ = req.adapter.SendReply(req.ctx, req.msg, &ReplyMessage{
			Content: "您的消息等待超时，请重新发送。",
			IsFinal: true,
		})
		return
	}

	logger.Infof(req.ctx, "[IM] Dequeued: worker=%d user=%s waited=%s depth=%d",
		id, req.msg.UserID, waitDuration, q.Metrics().Depth)

	// Acquire global concurrency slot (blocks until a slot opens or request is cancelled).
	releaseGate, slot, gateErr := q.acquireGlobalGate(req.ctx)
	if gateErr != nil {
		// Fail-closed: Redis is configured, so proceeding would silently exceed
		// the global concurrency limit — same semantics as the dedup check in
		// service.isDuplicate. The user can simply resend.
		q.totalRejected.Add(1)
		logger.Errorf(req.ctx, "[IM] Global gate unavailable (fail-closed, request dropped): %v", gateErr)
		q.safeSendReply(req, imErrorFallback)
		return
	}
	if !slot {
		// Context cancelled while waiting for a global slot — treat as timeout.
		q.totalTimeout.Add(1)
		logger.Warnf(req.ctx, "[IM] Global gate wait cancelled: worker=%d user=%s", id, req.msg.UserID)
		return
	}
	gateRelease = releaseGate

	q.activeWorkers.Add(1)
	working = true
	q.handler(req)
	working = false
	q.activeWorkers.Add(-1)
	q.totalProcessed.Add(1)
}

// safeSendReply sends a fallback reply swallowing any panic so the panic
// barrier itself can never crash the process.
func (q *qaQueue) safeSendReply(req *qaRequest, content string) {
	defer func() { _ = recover() }()
	_ = req.adapter.SendReply(context.WithoutCancel(req.ctx), req.msg, &ReplyMessage{
		Content: content,
		IsFinal: true,
	})
}

func (q *qaQueue) dequeue() *qaRequest {
	q.mu.Lock()
	defer q.mu.Unlock()

	for len(q.queue) == 0 && !q.closed {
		q.cond.Wait()
	}

	if q.closed && len(q.queue) == 0 {
		return nil
	}

	req := q.queue[0]
	q.queue = q.queue[1:]
	if q.redis == nil {
		q.perUser[req.userKey]--
		if q.perUser[req.userKey] <= 0 {
			delete(q.perUser, req.userKey)
		}
	}

	return req
}

// ── Redis global concurrency gate ────────────────────────────────────────────

// globalGateScript atomically increments the global active-worker counter and
// checks whether the limit is exceeded. Returns 1 if the slot was acquired, 0
// if the limit is reached. On success the caller MUST call releaseGlobalGate.
//
// KEYS[1] = RedisKeyGlobalGate
// ARGV[1] = max allowed concurrent workers
// ARGV[2] = TTL in milliseconds (safety net)
var globalGateScript = redis.NewScript(`
local key    = KEYS[1]
local maxW   = tonumber(ARGV[1])
local ttlMs  = tonumber(ARGV[2])

local count = redis.call('INCR', key)
redis.call('PEXPIRE', key, ttlMs)
if count <= maxW then
    return 1
end
redis.call('DECR', key)
return 0
`)

// globalGateReleaseScript decrements only a live positive counter. A plain
// DECR after the key expired recreates it at -1 with no TTL, and that negative
// drift permanently admits extra workers.
var globalGateReleaseScript = redis.NewScript(`
local value = tonumber(redis.call('GET', KEYS[1]))
if value and value > 0 then
    return redis.call('DECR', KEYS[1])
end
return 0
`)

// acquireGlobalGate blocks until a global concurrency slot is available.
// The returned release function decrements only a confirmed acquisition: the
// no-limit path and a canceled request return a no-op (or nil), so a deferred
// release can never decrement another request's slot.
//
// A Redis error is fail-closed: with Redis configured, proceeding would
// silently exceed the global limit (matching the dedup fail-closed semantics
// in service.isDuplicate), so the caller drops the request instead.
// When globalMaxWorkers is 0 or Redis is nil, it returns a no-op release.
func (q *qaQueue) acquireGlobalGate(ctx context.Context) (release func(), ok bool, err error) {
	if ctx.Err() != nil {
		return nil, false, nil
	}
	if q.globalMaxWorkers <= 0 || q.redis == nil {
		return func() {}, true, nil
	}

	for {
		result, err := globalGateScript.Run(ctx, q.redis,
			[]string{RedisKeyGlobalGate},
			q.globalMaxWorkers, globalGateTTL.Milliseconds(),
		).Int64()
		if err != nil {
			if ctx.Err() != nil {
				return nil, false, nil
			}
			// Redis error — refuse to proceed without the limit.
			return nil, false, err
		}
		if result == 1 {
			return q.holdGlobalGate(), true, nil
		}

		// Global limit reached — wait and retry.
		select {
		case <-ctx.Done():
			return nil, false, nil
		case <-time.After(globalGateRetryInterval):
		}
	}
}

// holdGlobalGate keeps an acquired slot's TTL alive for as long as the turn
// runs. The acquire script sets the TTL once; a turn longer than that TTL
// (default IM QA timeout is longer than globalGateTTL) would let the counter
// expire and admit a second worker at the limit. The returned release stops
// the heartbeat and hands the slot back exactly once.
func (q *qaQueue) holdGlobalGate() func() {
	stop := make(chan struct{})
	var once sync.Once
	interval := q.gateRenewInterval
	if interval <= 0 {
		interval = globalGateTTL / 2
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				q.redis.PExpire(context.Background(), RedisKeyGlobalGate, globalGateTTL)
			}
		}
	}()
	return func() {
		once.Do(func() {
			close(stop)
			q.releaseGlobalGate()
		})
	}
}

// releaseGlobalGate decrements the global active-worker counter, never below
// zero (see globalGateReleaseScript).
func (q *qaQueue) releaseGlobalGate() {
	if q.globalMaxWorkers <= 0 || q.redis == nil {
		return
	}
	globalGateReleaseScript.Run(context.Background(), q.redis, []string{RedisKeyGlobalGate})
}

// ── Redis global per-user counting ──────────────────────────────────────────

// redisCheckAndIncrUser reserves a global per-user slot. Its release callback
// decrements only a confirmed reservation. Redis failures preserve fail-open
// admission but must not release another request's slot later.
func (q *qaQueue) redisCheckAndIncrUser(ctx context.Context, userKey string) (release func(), err error) {
	if q.redis == nil {
		return func() {}, nil
	}
	key := RedisKeyQueueUser + userKey
	count, err := q.redis.Incr(ctx, key).Result()
	if err != nil {
		// Fail-closed: Redis is configured, so a failure here means the global
		// per-user limit cannot be enforced. Consistent with the Redis dedup
		// fail-closed semantics — the user can simply resend the message.
		return nil, fmt.Errorf("queue temporarily unavailable, please retry later: %w", err)
	}
	q.redis.Expire(ctx, key, redisQueueUserTTL)
	if count > int64(q.maxPerUser) {
		q.redis.Decr(ctx, key)
		return nil, fmt.Errorf("global per-user queue limit reached (%d/%d)", count, q.maxPerUser)
	}
	return func() { q.redisDecrUser(context.Background(), userKey) }, nil
}

// redisDecrUser releases one slot in the global per-user counter.
func (q *qaQueue) redisDecrUser(ctx context.Context, userKey string) {
	if q.redis == nil {
		return
	}
	key := RedisKeyQueueUser + userKey
	q.redis.Decr(ctx, key)
}

// ── Metrics logging ─────────────────────────────────────────────────────────

const metricsLogInterval = 30 * time.Second

// metricsLoop periodically logs queue metrics for operational visibility.
func (q *qaQueue) metricsLoop(stopCh <-chan struct{}) {
	ticker := time.NewTicker(metricsLogInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			m := q.Metrics()
			// Only log when there is activity to avoid noise.
			if m.Depth > 0 || m.ActiveWorkers > 0 {
				logger.Infof(context.Background(),
					"[IM] Queue metrics: depth=%d active_workers=%d enqueued=%d processed=%d rejected=%d timeout=%d",
					m.Depth, m.ActiveWorkers, m.TotalEnqueued, m.TotalProcessed, m.TotalRejected, m.TotalTimeout)
			}
		case <-stopCh:
			return
		}
	}
}
