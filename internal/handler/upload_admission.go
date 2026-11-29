package handler

import (
	"github.com/gin-gonic/gin"

	"github.com/Tencent/WeKnora/internal/uploadgate"
)

// Upload admission.
//
// Before this the only bound on a document upload was MAX_FILE_SIZE_MB per
// request. Fifty concurrent 50 MB uploads therefore meant 2.5 GB of multipart
// spill files on the system disk plus fifty parse jobs behind them, which is
// what took the host down on 2026-11-13.
//
// The budget itself lives in internal/uploadgate because the chat attachment
// handler charges the same one; this file only adapts it to the knowledge
// upload route. Only "big" uploads are limited to one at a time: a large body
// is what costs the disk, while two small uploads are harmless.
const (
	// UploadMaxConcurrencyEnv is the number of document uploads admitted at once.
	UploadMaxConcurrencyEnv = "UPLOAD_MAX_CONCURRENCY"
	// UploadBigBytesEnv is the size at or above which an upload counts as big.
	UploadBigBytesEnv = "UPLOAD_BIG_BYTES"
	// UploadMaxInFlightBytesEnv caps the declared bytes of in-flight uploads.
	UploadMaxInFlightBytesEnv = "UPLOAD_MAX_INFLIGHT_BYTES"
)

var errUploadBusy = uploadgate.ErrUploadBusy

// uploadSlot is one admitted upload. release must be called exactly once per
// admitted upload. It is idempotent, so a handler can defer it and still release
// on an early return.
type uploadSlot struct {
	inner *uploadgate.Slot
	bytes int64
}

func (s *uploadSlot) release() {
	if s == nil {
		return
	}
	s.inner.Release()
}

// admitUpload takes an upload slot for a body of the declared size.
func admitUpload(declaredBytes int64) (*uploadSlot, error) {
	slot, err := uploadgate.Acquire(declaredBytes)
	if err != nil {
		return nil, err
	}
	if declaredBytes < 0 {
		declaredBytes = 0
	}
	return &uploadSlot{inner: slot, bytes: declaredBytes}, nil
}

// resetUploadAdmission clears every counter. Tests use it; production never
// calls it.
func resetUploadAdmission() { uploadgate.Reset() }

// uploadDeclaredBytes estimates the request size before anything is read.
//
// Content-Length is the only figure available before the multipart parse, and
// the decision has to be made on it: waiting for the parsed size would mean
// holding the body before deciding whether to hold it. A chunked request has no
// length and is admitted as if it were at the cap -- the conservative side,
// since it costs disk like a big upload would.
func uploadDeclaredBytes(c *gin.Context, maxFileBytes int64) int64 {
	n := c.Request.ContentLength
	if n <= 0 {
		return maxFileBytes
	}
	// The body is the file plus its multipart framing; the ceiling
	// limitUploadBody applies is the file cap plus exactly that framing. Work
	// from the file's own size so a legal maximum-size upload is counted and
	// judged as what it is, not as slightly larger than the biggest allowed.
	fileBytes := n - uploadEnvelopeSlack
	if fileBytes > maxFileBytes {
		fileBytes = maxFileBytes
	}
	if fileBytes < 0 {
		return 0
	}
	return fileBytes
}
