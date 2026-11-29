package session

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Tencent/WeKnora/internal/uploadgate"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// The attachment path charges the same upload admission as a knowledge upload:
// it spills the same body to the same disk, and until it did, chat attachments
// could fill the disk that the knowledge upload limit exists to protect.
func TestUploadTemporaryDocumentChargesSharedUploadAdmission(t *testing.T) {
	t.Setenv("UPLOAD_MAX_CONCURRENCY", "1")
	uploadgate.Reset()
	t.Cleanup(uploadgate.Reset)

	held, err := uploadgate.Acquire(1)
	require.NoError(t, err)

	documents := &engineTestDocuments{}
	h := &Handler{sessionService: engineTestSessions{}, temporaryDocuments: documents}

	c := postAttachment(t, h)
	require.NotEmpty(t, c.Errors, "an attachment must be refused while the only slot is taken")
	require.Contains(t, c.Errors.Last().Error(), "其他上传")

	held.Release()

	c = postAttachment(t, h)
	require.Empty(t, c.Errors, "the attachment is admitted once the slot is free")
}

func postAttachment(t *testing.T, h *Handler) *gin.Context {
	t.Helper()
	body := &bytes.Buffer{}
	form := multipart.NewWriter(body)
	part, err := form.CreateFormFile("file", "doc.pdf")
	require.NoError(t, err)
	_, err = part.Write([]byte("%PDF-1.4"))
	require.NoError(t, err)
	require.NoError(t, form.Close())

	c, ctx := newResolveAgentTestContext(7)
	c.Params = gin.Params{{Key: "session_id", Value: "session-1"}}
	req := httptest.NewRequest(http.MethodPost, "/", body).WithContext(ctx)
	req.Header.Set("Content-Type", form.FormDataContentType())
	c.Request = req
	h.UploadTemporaryDocument(c)
	return c
}
