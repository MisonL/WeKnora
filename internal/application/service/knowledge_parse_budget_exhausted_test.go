package service

import (
	"context"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

// When the parse-work budget is full, the worker's retries are the only thing
// that gets the job another chance. Once they run out there is no task left
// behind, so a row that stays "pending" is invisible forever: nothing will
// parse it and nothing tells the user why. The last retry has to record the
// failure instead.
func TestProcessDocumentMarksBudgetRefusalFailedOnLastRetry(t *testing.T) {
	h := newReparseE2EHarness(t)
	ctx := h.writeCtx()

	doc, _ := h.ingestPDF("doc-budget", "budget.pdf", "# Budget\n\nbudgettoken", "")

	_, err := h.svc.ReparseKnowledge(ctx, doc.ID, nil)
	require.NoError(t, err)
	tasks := h.queue.takeTasks(types.TypeDocumentProcess)
	require.Len(t, tasks, 1)

	// One byte of background budget: every parse claim is refused.
	t.Setenv("UPLOAD_MAX_BACKGROUND_BYTES", "1")
	t.Setenv("UPLOAD_MAX_BACKGROUND_JOBS", "1000")
	resetUploadWork()
	t.Cleanup(resetUploadWork)

	finalRetry := types.WithTaskRetryMetadata(context.Background(), 3, 3)
	err = h.svc.ProcessDocument(finalRetry, tasks[0])
	require.Error(t, err, "the refusal still surfaces to the queue")

	var failed types.Knowledge
	require.NoError(t, h.db.First(&failed, "id = ?", doc.ID).Error)
	require.Equal(t, types.ParseStatusFailed, failed.ParseStatus,
		"the last retry must not leave the row pending with no task behind it")
	require.Contains(t, failed.ErrorMessage, "文档过多",
		"the message must say why the parse never started")

	// Previous content stays live: the parse never started, so nothing was
	// swapped or deleted.
	var tenantAfter types.Tenant
	require.NoError(t, h.db.First(&tenantAfter, "id = ?", h.tenant.ID).Error)
	require.Equal(t, doc.StorageSize, tenantAfter.StorageUsed)
	hits := h.vectorSearchWithModel("embed-4d", "budgettoken")
	require.Len(t, hits, 1, "the previous searchable content must survive a budget refusal")
}

// Before the last retry, the refusal must not touch the row: the queue still
// owns another attempt, and a premature "failed" would be misleading.
func TestProcessDocumentBudgetRefusalLeavesRowAloneBeforeLastRetry(t *testing.T) {
	h := newReparseE2EHarness(t)
	ctx := h.writeCtx()

	doc, _ := h.ingestPDF("doc-budget-early", "budget2.pdf", "# Budget\n\nbudgettoken2", "")

	_, err := h.svc.ReparseKnowledge(ctx, doc.ID, nil)
	require.NoError(t, err)
	tasks := h.queue.takeTasks(types.TypeDocumentProcess)
	require.Len(t, tasks, 1)

	t.Setenv("UPLOAD_MAX_BACKGROUND_BYTES", "1")
	t.Setenv("UPLOAD_MAX_BACKGROUND_JOBS", "1000")
	resetUploadWork()
	t.Cleanup(resetUploadWork)

	firstRetry := types.WithTaskRetryMetadata(context.Background(), 0, 3)
	err = h.svc.ProcessDocument(firstRetry, tasks[0])
	require.Error(t, err)

	var row types.Knowledge
	require.NoError(t, h.db.First(&row, "id = ?", doc.ID).Error)
	require.NotEqual(t, types.ParseStatusFailed, row.ParseStatus,
		"a retryable refusal must not fail the row while the queue still owns an attempt")
	require.WithinDuration(t, time.Now(), row.UpdatedAt, time.Minute)
}
