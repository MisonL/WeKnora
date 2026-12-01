package doc

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/cli/internal/cmdutil"
	"github.com/Tencent/WeKnora/cli/internal/iostreams"
	sdk "github.com/Tencent/WeKnora/client"
)

// A 503/2500 upload means the bytes were stored but the parse job was never
// queued. The CLI must tell the user to reparse that row, with the server's
// knowledge_id, instead of retrying the upload (which would store a second
// copy). The id lives in the envelope's error.details, so this test drives the
// real SDK parse path rather than constructing an APIError by hand.
func TestUpload_StoredUnparsedCarriesReparseHint(t *testing.T) {
	_, _ = iostreams.SetForTest(t)
	path := writeTempFile(t, "x.txt")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"success":false,"error":{"code":2500,"message":"stored","details":{"knowledge_id":"kn-42","parse_status":"failed"}}}`))
	}))
	defer srv.Close()

	c := sdk.NewClient(srv.URL)
	_, apiErr := c.CreateKnowledgeFromFile(context.Background(), "kb_xxx", path, nil, nil, "", "", nil)
	require.Error(t, apiErr)

	svc := &fakeUploadSvc{err: apiErr}
	err := runUpload(context.Background(), &UploadOptions{}, &cmdutil.FormatOptions{Mode: cmdutil.FormatText}, svc, "kb_xxx", path)
	require.Error(t, err)

	var typed *cmdutil.Error
	require.ErrorAs(t, err, &typed)
	assert.Equal(t, cmdutil.CodeResourceStoredUnparsed, typed.Code)
	assert.Equal(t, map[string]string{"knowledge_id": "kn-42"}, typed.Detail)
	assert.Equal(t, []string{"weknora", "doc", "reparse", "kn-42"}, typed.RetryArgv)
}
