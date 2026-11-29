package uploadgate

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func withBudget(t *testing.T, concurrency int, bigBytes, maxBytes int64) {
	t.Helper()
	t.Setenv("UPLOAD_MAX_CONCURRENCY", itoa(concurrency))
	t.Setenv("UPLOAD_BIG_BYTES", itoa64(bigBytes))
	t.Setenv("UPLOAD_MAX_INFLIGHT_BYTES", itoa64(maxBytes))
	Reset()
	t.Cleanup(Reset)
}

func itoa(n int) string { return itoa64(int64(n)) }
func itoa64(n int64) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

// The budget is process-wide: whatever entry point holds a slot, the next
// admission sees it. A per-caller gate would let chat attachments bypass the
// knowledge upload limit entirely.
func TestBudgetIsSharedAcrossEntryPoints(t *testing.T) {
	withBudget(t, 1, 1<<30, 1<<30)

	held, err := Acquire(1)
	require.NoError(t, err)

	_, err = Acquire(1)
	require.ErrorIs(t, err, ErrUploadBusy)

	held.Release()
	next, err := Acquire(1)
	require.NoError(t, err, "the released slot must be reusable")
	next.Release()
}

// The byte budget is what keeps two admitted slots from both being
// maximum-size bodies: each fits alone, together they exceed the cap.
func TestAcquireRefusesWhenDeclaredBytesExceedTheBudget(t *testing.T) {
	withBudget(t, 4, 1<<30, 100)

	first, err := Acquire(60)
	require.NoError(t, err)

	_, err = Acquire(60)
	require.ErrorIs(t, err, ErrUploadBusy)

	first.Release()
	second, err := Acquire(60)
	require.NoError(t, err, "the released bytes must be reusable")
	second.Release()
}

// Only one big upload at a time, even when the concurrency budget allows more.
func TestAcquireAllowsOneBigUpload(t *testing.T) {
	withBudget(t, 4, 32, 1<<30)

	big, err := Acquire(32)
	require.NoError(t, err)

	_, err = Acquire(32)
	require.ErrorIs(t, err, ErrUploadBusy)

	small, err := Acquire(1)
	require.NoError(t, err, "a small upload is not blocked by a running big one")

	small.Release()
	big.Release()
	again, err := Acquire(40)
	require.NoError(t, err)
	again.Release()
}

// A deferred release plus an early-return release must not double-subtract: a
// negative counter would silently disable the cap.
func TestReleaseIsIdempotent(t *testing.T) {
	withBudget(t, 2, 1<<30, 1<<30)

	slot, err := Acquire(10)
	require.NoError(t, err)
	slot.Release()
	slot.Release()

	require.Equal(t, int64(0), Inflight())
	require.Equal(t, int64(0), InflightBytes())
}
