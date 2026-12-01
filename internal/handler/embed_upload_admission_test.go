package handler

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/uploadgate"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// An embed channel with uploads enabled can carry 135 MiB of inline
// attachments per request; anonymous visitors must share the same process-wide
// budget as knowledge uploads instead of running unbounded.
func TestAdmitEmbedUploadSharesTheUploadBudget(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Setenv("UPLOAD_MAX_CONCURRENCY", "1")
	t.Setenv("UPLOAD_MAX_INFLIGHT_BYTES", "1000000000")
	uploadgate.Reset()
	t.Cleanup(uploadgate.Reset)

	held, err := uploadgate.Acquire(1)
	require.NoError(t, err)
	defer held.Release()

	req := httptest.NewRequest(http.MethodPost, "/api/v1/embed/ch/knowledge-chat/s", nil)
	req.ContentLength = 1024
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = req

	enabled := &types.EmbedChannel{AllowFileUpload: true}
	_, err = admitEmbedUpload(c, enabled)
	require.ErrorIs(t, err, uploadgate.ErrUploadBusy,
		"an upload-enabled embed body must wait for a free upload slot")

	// A channel with uploads disabled never carries attachments, so the small
	// body cap is the only bound it needs.
	slot, err := admitEmbedUpload(c, &types.EmbedChannel{AllowFileUpload: false})
	require.NoError(t, err)
	require.Nil(t, slot)

	held.Release()
	slot, err = admitEmbedUpload(c, enabled)
	require.NoError(t, err)
	require.NotNil(t, slot)
	slot.Release()
}
