package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/models/embedding"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// cleanupRecordingEngine records which cleanup path the parse took and can
// fail the chunk-id delete, which is the engine call that reclaims old
// vectors during a reparse.
type cleanupRecordingEngine struct {
	interfaces.RetrieveEngineService
	byKnowledgeIDCalls int
	byChunkIDCalls     int
	chunkErr           error
}

func (e *cleanupRecordingEngine) EngineType() types.RetrieverEngineType {
	return types.PostgresRetrieverEngineType
}

func (e *cleanupRecordingEngine) Support() []types.RetrieverType {
	return []types.RetrieverType{types.VectorRetrieverType}
}

func (e *cleanupRecordingEngine) DeleteByKnowledgeIDList(
	context.Context, []string, int, string,
) error {
	e.byKnowledgeIDCalls++
	return nil
}

func (e *cleanupRecordingEngine) EstimateStorageSize(
	context.Context, embedding.Embedder, []*types.IndexInfo, []types.RetrieverType,
) int64 {
	return 0
}

func (e *cleanupRecordingEngine) BatchIndex(
	context.Context, embedding.Embedder, []*types.IndexInfo, []types.RetrieverType,
) error {
	return nil
}

func (e *cleanupRecordingEngine) DeleteByChunkIDList(
	_ context.Context, ids []string, _ int, _ string,
) error {
	e.byChunkIDCalls += len(ids)
	return e.chunkErr
}

// failingListFencedRepo advertises the fenced cleanup capability but fails the
// chunk-id snapshot query.
type failingListFencedRepo struct {
	attemptFencedChunkRepo
	listErr error
}

func (r *failingListFencedRepo) ListChunkIDsByKnowledgeID(
	context.Context, uint64, string,
) ([]string, error) {
	return nil, r.listErr
}

// purgeRecordingFencedRepo records whether the completion path reclaimed the
// old chunk rows.
type purgeRecordingFencedRepo struct {
	attemptFencedChunkRepo
	purges int
}

func (r *purgeRecordingFencedRepo) PurgeSupersededChunksByKnowledgeID(
	context.Context, uint64, string,
) (int64, error) {
	r.purges++
	return 0, nil
}

func parsedBodyChunks() []types.ParsedChunk {
	return []types.ParsedChunk{{Content: "body", Seq: 0, Start: 0, End: 4, ParentIndex: -1}}
}

// Without a chunk-id snapshot the only fallback the old code had was a
// knowledge-wide vector delete, which also removes vectors a newer attempt
// wrote after the fenced chunk delete committed. Failing the parse is safe:
// asynq retries the idempotent run and the snapshot can be taken again.
func TestProcessChunksDoesNotWideDeleteWhenChunkIDSnapshotFails(t *testing.T) {
	svc, repo, kb, ctx := newIndexingHarness(processingKnowledge(), &slotReleaseEnqueuer{}, nil)
	svc.chunkRepo = &failingListFencedRepo{
		attemptFencedChunkRepo: attemptFencedChunkRepo{deleted: true},
		listErr:                errors.New("snapshot query failed"),
	}
	engine := &cleanupRecordingEngine{}
	svc.retrieveEngine = parentChildRetrieveRegistry{engine: engine}

	err := svc.processChunks(withAttempt(ctx, 1), kb, repo.knowledge, parsedBodyChunks())

	require.Error(t, err, "a failed snapshot must fail the attempt so it is retried")
	assert.Zero(t, engine.byKnowledgeIDCalls,
		"a failed snapshot must not fall back to deleting every vector of the document")
}

// If the old vectors could not be deleted, reclaiming the soft-deleted chunk
// rows would erase the ids that are the only way to address them later.
func TestProcessChunksKeepsSupersededChunksWhenVectorDeleteFails(t *testing.T) {
	svc, repo, kb, ctx := newIndexingHarness(processingKnowledge(), &slotReleaseEnqueuer{}, nil)
	chunkRepo := &purgeRecordingFencedRepo{attemptFencedChunkRepo: attemptFencedChunkRepo{
		ids: []string{"old-chunk"}, deleted: true,
	}}
	svc.chunkRepo = chunkRepo
	engine := &cleanupRecordingEngine{chunkErr: errors.New("vector store unavailable")}
	svc.retrieveEngine = parentChildRetrieveRegistry{engine: engine}

	err := svc.processChunks(withAttempt(ctx, 1), kb, repo.knowledge, parsedBodyChunks())

	require.Error(t, err, "the delete must be retried instead of leaving orphan vectors")
	assert.Positive(t, engine.byChunkIDCalls, "the snapshot ids are what the cleanup tries to delete")
	assert.Zero(t, chunkRepo.purges,
		"old chunk rows must stay addressable until their vectors are gone")
}

// perIDModelService resolves every model id except failID, which models a
// workspace that switched embedding models and then removed the old one.
type perIDModelService struct {
	interfaces.ModelService
	failID string
}

func (m perIDModelService) GetEmbeddingModel(
	_ context.Context, id string,
) (embedding.Embedder, error) {
	if id == m.failID {
		return nil, errors.New("embedding model not found")
	}
	return parentChildEmbedder{}, nil
}

// When the previous embedding model cannot be resolved, its old-dimension
// vectors cannot be deleted by dimension. Purging the superseded chunk rows
// would erase the only ids that address them, so the purge must wait.
func TestProcessChunksSkipsSupersededPurgeWhenPreviousModelUnavailable(t *testing.T) {
	knowledge := processingKnowledge()
	processedAt := time.Now()
	knowledge.ProcessedAt = &processedAt
	knowledge.StorageSize = 10
	knowledge.EmbeddingModelID = "old-model"
	svc, _, kb, ctx := newIndexingHarness(knowledge, &slotReleaseEnqueuer{}, nil)
	chunkRepo := &purgeRecordingFencedRepo{attemptFencedChunkRepo: attemptFencedChunkRepo{
		ids: []string{"old-chunk"}, deleted: true,
	}}
	svc.chunkRepo = chunkRepo
	svc.modelService = perIDModelService{failID: "old-model"}
	svc.retrieveEngine = parentChildRetrieveRegistry{engine: &cleanupRecordingEngine{}}

	err := svc.processChunks(withAttempt(ctx, 1), kb, knowledge, parsedBodyChunks())

	require.NoError(t, err, "the parse itself is still valid; only the purge must wait")
	assert.Zero(t, chunkRepo.purges,
		"old chunk rows are the only address for the old model's vectors")
}
