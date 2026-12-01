package service

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/hibiken/asynq"
	"github.com/stretchr/testify/require"
)

// A budget refusal on the last retry records a failure only while the row is
// still owned by the run that was refused. Cancellation and a newer completed
// attempt are terminal for that run: the marker must not resurrect them as
// "failed" (the old whole-row Save did, and also wrote back every other column
// from its snapshot).
func TestBudgetRefusalNeverOverwritesTerminalState(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status string
		errMsg string
	}{
		{name: "cancelled", status: types.ParseStatusCancelled, errMsg: "用户已取消解析"},
		{name: "completed", status: types.ParseStatusCompleted, errMsg: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newReparseE2EHarness(t)
			doc, _ := h.ingestPDF("doc-"+tc.name, tc.name+".pdf", "# Terminal\n\nterminaltoken", "")

			require.NoError(t, h.db.Model(&types.Knowledge{}).Where("id = ?", doc.ID).
				Updates(map[string]any{
					"parse_status":  tc.status,
					"error_message": tc.errMsg,
					"updated_at":    time.Now(),
				}).Error)

			payload, err := json.Marshal(types.DocumentProcessPayload{
				TenantID:        h.tenant.ID,
				KnowledgeID:     doc.ID,
				KnowledgeBaseID: h.kb.ID,
				FilePath:        doc.FilePath,
				FileName:        doc.FileName,
				FileType:        "pdf",
				Attempt:         1,
			})
			require.NoError(t, err)
			task := asynq.NewTask(types.TypeDocumentProcess, payload)

			t.Setenv("UPLOAD_MAX_BACKGROUND_BYTES", "1")
			t.Setenv("UPLOAD_MAX_BACKGROUND_JOBS", "1000")
			resetUploadWork()
			t.Cleanup(resetUploadWork)

			finalRetry := types.WithTaskRetryMetadata(context.Background(), 3, 3)
			require.Error(t, h.svc.ProcessDocument(finalRetry, task),
				"the refusal still surfaces to the queue")

			var row types.Knowledge
			require.NoError(t, h.db.First(&row, "id = ?", doc.ID).Error)
			require.Equal(t, tc.status, row.ParseStatus,
				"a refused run must not overwrite a terminal state written by another writer")
			require.Equal(t, tc.errMsg, row.ErrorMessage)
		})
	}
}

// A stale delivery (attempt 1) that reaches its last retry after a newer
// attempt has opened must not mark the knowledge failed: the newer run owns the
// row now.
func TestBudgetRefusalSkipsSupersededAttempt(t *testing.T) {
	h := newReparseE2EHarness(t)
	doc, _ := h.ingestPDF("doc-superseded", "superseded.pdf", "# Superseded\n\nsupersededtoken", "")

	// Open a newer attempt after the payload's attempt 1.
	_, attempt, err := h.svc.spanTracker.OpenAttempt(h.writeCtx(), doc.ID, "")
	require.NoError(t, err)
	require.Greater(t, attempt, 1)

	require.NoError(t, h.db.Model(&types.Knowledge{}).Where("id = ?", doc.ID).
		Updates(map[string]any{
			"parse_status": types.ParseStatusPending,
			"updated_at":   time.Now(),
		}).Error)

	payload, err := json.Marshal(types.DocumentProcessPayload{
		TenantID:        h.tenant.ID,
		KnowledgeID:     doc.ID,
		KnowledgeBaseID: h.kb.ID,
		FilePath:        doc.FilePath,
		FileName:        doc.FileName,
		FileType:        "pdf",
		Attempt:         1,
	})
	require.NoError(t, err)
	task := asynq.NewTask(types.TypeDocumentProcess, payload)

	t.Setenv("UPLOAD_MAX_BACKGROUND_BYTES", "1")
	t.Setenv("UPLOAD_MAX_BACKGROUND_JOBS", "1000")
	resetUploadWork()
	t.Cleanup(resetUploadWork)

	finalRetry := types.WithTaskRetryMetadata(context.Background(), 3, 3)
	require.Error(t, h.svc.ProcessDocument(finalRetry, task))

	var row types.Knowledge
	require.NoError(t, h.db.First(&row, "id = ?", doc.ID).Error)
	require.NotEqual(t, types.ParseStatusFailed, row.ParseStatus,
		"a superseded attempt must not fail the row owned by a newer run")
}
