// Package uploadgate bounds how many document bodies one process reads at once.
//
// Both entry points that accept a document body — the knowledge upload handler
// and the chat attachment handler — charge this same process-wide budget. The
// budget lived in the handler package before, which is why chat attachments
// were admitted without any reservation and could spill as much to disk as
// fifty knowledge uploads, the pattern that exhausted the system disk on
// 2026-11-13.
//
// Here only the HTTP side is admitted: a slot and a byte reservation are held
// while the body is being read, and released when the request returns. The
// parse job the upload leaves behind is budgeted separately, in the service
// package (ReserveUploadWork), because it outlives the request.
package uploadgate

import (
	"log"
	"sync"
	"sync/atomic"

	apperrors "github.com/Tencent/WeKnora/internal/errors"
	secutils "github.com/Tencent/WeKnora/internal/utils"
)

var (
	inflight      atomic.Int64
	inflightBytes atomic.Int64
	bigInflight   atomic.Int64

	budgetMu sync.Mutex
)

// ErrUploadBusy is the admission refusal. The retry hint is a couple of
// seconds: a slot is held for one body transfer, so the wait for the next free
// slot is short relative to the retry's own backoff.
var ErrUploadBusy = apperrors.NewTooManyRequestsError(
	"服务器正在处理其他上传，请稍后重试").
	WithDetails("upload admission is full; retry after a short delay").
	WithRetryAfter(3)

// Slot is one admitted upload. Release must be called exactly once per
// admitted upload; it is idempotent, so a caller can defer it and still
// release on an early return.
type Slot struct {
	bytes int64
	big   bool
	once  sync.Once
}

// Release returns the slot and its bytes to the budget.
func (s *Slot) Release() {
	if s == nil {
		return
	}
	s.once.Do(func() {
		budgetMu.Lock()
		inflight.Add(-1)
		inflightBytes.Add(-s.bytes)
		if s.big {
			bigInflight.Add(-1)
		}
		budgetMu.Unlock()
	})
}

// Acquire takes a slot for a body of the declared size.
//
// The check and the accounting happen under one lock: two admissions that each
// fit on their own can still exceed the byte budget together, and reading the
// totals outside the lock is how that slips through.
func Acquire(declaredBytes int64) (*Slot, error) {
	if declaredBytes < 0 {
		declaredBytes = 0
	}
	maxInflight := int64(secutils.GetUploadMaxConcurrency())
	big := declaredBytes >= secutils.GetUploadBigBytes()

	budgetMu.Lock()
	defer budgetMu.Unlock()
	in, bytes, bigIn := inflight.Load(), inflightBytes.Load(), bigInflight.Load()
	if in >= maxInflight ||
		bytes+declaredBytes > secutils.GetUploadMaxInFlightBytes() ||
		(big && bigIn >= 1) {
		log.Printf("[upload] refused by admission: inflight=%d/%d bytes=%d+%d big=%d",
			in, maxInflight, bytes, declaredBytes, bigIn)
		return nil, ErrUploadBusy
	}
	inflight.Add(1)
	inflightBytes.Add(declaredBytes)
	if big {
		bigInflight.Add(1)
	}
	return &Slot{bytes: declaredBytes, big: big}, nil
}

// Reset clears every counter. Tests use it; production never calls it.
func Reset() {
	budgetMu.Lock()
	defer budgetMu.Unlock()
	inflight.Store(0)
	inflightBytes.Store(0)
	bigInflight.Store(0)
}

// Inflight reports the number of admitted uploads.
func Inflight() int64 { return inflight.Load() }

// InflightBytes reports the declared bytes of admitted uploads.
func InflightBytes() int64 { return inflightBytes.Load() }

// BigInflight reports the number of admitted big uploads.
func BigInflight() int64 { return bigInflight.Load() }
