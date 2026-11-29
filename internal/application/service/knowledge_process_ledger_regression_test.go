package service

import (
	"context"
	"errors"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/hibiken/asynq"
	"github.com/stretchr/testify/require"
)

type failingPostProcessEnqueuer struct{ err error }

func (e failingPostProcessEnqueuer) Enqueue(*asynq.Task, ...asynq.Option) (*asynq.TaskInfo, error) {
	return nil, e.err
}

// A reparse swaps the indexed content: the previous generation's vectors are
// deleted before the replacement is written. The ledger and tenant meter must
// therefore describe only the replacement, on every retry of the same attempt.
func TestProcessChunksReparseBillsReplacementOnly(t *testing.T) {
	ctx, svc, kb, knowledge, chunks, _, tenantRepo := chunkIndexWindowFixture(
		context.Background(), 1)
	want := int64(len("title\nSection\n\nbody 000") + 4)
	previous := int64(400)
	knowledge.StorageSize = previous
	knowledge.EnableStatus = "enabled"
	tenantRepo.tenant.StorageUsed = previous + 13
	tenantRepo.tenant.StorageQuota = previous + want + 100

	require.NoError(t, svc.processChunks(ctx, kb, knowledge, chunks))

	repo := svc.repo.(*parentChildKnowledgeRepo)
	require.Equal(t, []storageSizeWrite{{id: knowledge.ID, size: want}}, repo.storageSizes,
		"reparse must replace, not accumulate, the previous generation's ledger")
	require.Equal(t, want-previous, tenantRepo.adjusted,
		"tenant meter must move by the delta of the swap, not the whole new bill")
	require.Equal(t, 13+want, tenantRepo.tenant.StorageUsed)
}

// A failure after the swap destroyed the previous generation must leave the
// ledger at zero; otherwise the refund already paid to the meter is paid again
// when the document is later deleted.
func TestProcessChunksFailureAfterSwapClearsLedger(t *testing.T) {
	ctx, svc, kb, knowledge, chunks, _, tenantRepo := chunkIndexWindowFixture(
		context.Background(), 1)
	want := int64(len("title\nSection\n\nbody 000") + 4)
	previous := int64(400)
	knowledge.StorageSize = previous
	knowledge.EnableStatus = "enabled"
	tenantRepo.tenant.StorageUsed = previous
	tenantRepo.tenant.StorageQuota = want - 1

	require.NoError(t, svc.processChunks(ctx, kb, knowledge, chunks))

	repo := svc.repo.(*parentChildKnowledgeRepo)
	require.Equal(t, []storageSizeWrite{{id: knowledge.ID, size: 0}}, repo.storageSizes,
		"a failed swap must clear the ledger it can no longer justify")
	require.Equal(t, -previous, tenantRepo.adjusted)
	require.Equal(t, int64(0), tenantRepo.tenant.StorageUsed)
}

// The post-process enqueue is retryable. Once this attempt has billed its
// bytes, a redelivery must not bill them again before re-enqueueing.
func TestProcessChunksRetryAfterEnqueueFailureDoesNotDoubleBill(t *testing.T) {
	enqueueErr := errors.New("queue temporarily unavailable")
	for _, retry := range []int{0, 1} {
		ctx, svc, kb, knowledge, chunks, _, tenantRepo := chunkIndexWindowFixture(
			types.WithTaskRetryMetadata(context.Background(), retry, 3), 1)
		want := int64(len("title\nSection\n\nbody 000") + 4)
		svc.task = failingPostProcessEnqueuer{err: enqueueErr}
		tenantRepo.tenant.StorageQuota = want + 100

		err := svc.processChunks(ctx, kb, knowledge, chunks)
		require.ErrorIs(t, err, enqueueErr)

		// Replay of the same attempt: the fixture's ledger write records what
		// the first delivery billed; on replay the row is reloaded with that
		// value already present (mirrors ProcessDocument's reload).
		repo := svc.repo.(*parentChildKnowledgeRepo)
		knowledge.StorageSize = repo.storageSizes[0].size
		svc.task = parentChildTaskEnqueuer{}
		require.NoError(t, svc.processChunks(ctx, kb, knowledge, chunks))

		require.Equal(t, []storageSizeWrite{
			{id: knowledge.ID, size: want},
			{id: knowledge.ID, size: want},
		}, repo.storageSizes, "the same attempt must keep the ledger unchanged on replay")
		require.Equal(t, want, tenantRepo.adjusted,
			"the tenant meter must be charged exactly once per attempt")
	}
}
