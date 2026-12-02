package service

import (
	"context"
	"errors"
	"testing"

	apprepo "github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/models/embedding"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type tombstoneTenantLookup struct {
	interfaces.TenantRepository
	tenant *types.Tenant
	err    error
}

func (r *tombstoneTenantLookup) GetTenantByID(context.Context, uint64) (*types.Tenant, error) {
	return r.tenant, r.err
}

type tombstoneKBLookup struct {
	interfaces.KnowledgeBaseService
	err error
}

func (k *tombstoneKBLookup) GetKnowledgeBaseByID(context.Context, string) (*types.KnowledgeBase, error) {
	return nil, k.err
}

func tombstoneCleanupKnowledge() *types.Knowledge {
	return &types.Knowledge{
		ID: "kid-tombstone", TenantID: 1, KnowledgeBaseID: "kb-1",
		EmbeddingModelID: "embed-1", Type: "document",
	}
}

// A knowledge base deleted after its document was tombstoned no longer
// resolves a vector store, and the KB delete task only lists live documents,
// so the tombstoned row's vectors are not covered there. Cleanup must still
// try the tenant's default engines before the refund is settled.
func TestDeleteTombstoneVectors_DeletesThroughTenantEnginesWhenKBIsGone(t *testing.T) {
	engine := &cleanupRecordingEngine{}
	svc := &knowledgeService{
		tenantRepo: &tombstoneTenantLookup{tenant: &types.Tenant{
			ID: 1,
			RetrieverEngines: types.RetrieverEngines{Engines: []types.RetrieverEngineParams{{
				RetrieverType:       types.VectorRetrieverType,
				RetrieverEngineType: types.PostgresRetrieverEngineType,
			}}},
		}},
		kbService:      &tombstoneKBLookup{err: apprepo.ErrKnowledgeBaseNotFound},
		modelService:   parentChildModelService{embedder: parentChildEmbedder{}},
		retrieveEngine: parentChildRetrieveRegistry{engine: engine},
	}

	err := svc.DeleteTombstoneVectors(context.Background(), 1, tombstoneCleanupKnowledge())

	require.NoError(t, err, "a missing knowledge base must not block the refund")
	assert.Equal(t, 1, engine.byKnowledgeIDCalls,
		"the tenant engines are the only address left for the tombstoned vectors")
}

// Without a resolvable embedding model the engine delete has no dimension to
// address; settling anyway would refund bytes whose vectors remain.
func TestDeleteTombstoneVectors_KeepsErrorWhenKBIsGoneAndModelUnavailable(t *testing.T) {
	svc := &knowledgeService{
		tenantRepo:     &tombstoneTenantLookup{tenant: &types.Tenant{ID: 1}},
		kbService:      &tombstoneKBLookup{err: apprepo.ErrKnowledgeBaseNotFound},
		modelService:   tombstoneFailingModelService{err: errors.New("model deleted")},
		retrieveEngine: parentChildRetrieveRegistry{engine: &cleanupRecordingEngine{}},
	}

	err := svc.DeleteTombstoneVectors(context.Background(), 1, tombstoneCleanupKnowledge())

	require.Error(t, err)
	assert.Contains(t, err.Error(), "model deleted")
}

type tombstoneFailingModelService struct {
	interfaces.ModelService
	err error
}

func (m tombstoneFailingModelService) GetEmbeddingModel(
	context.Context, string,
) (embedding.Embedder, error) {
	return nil, m.err
}

// Any other failure is transient or reportable; the ledger must stay billed
// until the engine delete can actually run.
func TestDeleteTombstoneVectors_KeepsErrorOnTenantLookupFailure(t *testing.T) {
	svc := &knowledgeService{
		tenantRepo: &tombstoneTenantLookup{err: errors.New("connection reset")},
		kbService:  &tombstoneKBLookup{},
	}

	err := svc.DeleteTombstoneVectors(context.Background(), 1, tombstoneCleanupKnowledge())

	require.Error(t, err)
	assert.Contains(t, err.Error(), "connection reset")
}

// tombstoneTenantRecordingKB records whether the tenant id was present on the
// context the vector/model lookup will receive. GetEmbeddingModel reaches
// MustTenantIDFromContext, so a missing key is a panic in production.
type tombstoneTenantRecordingKB struct {
	interfaces.KnowledgeBaseService
	tenantID uint64
	found    bool
}

func (k *tombstoneTenantRecordingKB) GetKnowledgeBaseByID(
	ctx context.Context, _ string,
) (*types.KnowledgeBase, error) {
	k.tenantID, k.found = types.TenantIDFromContext(ctx)
	return nil, apprepo.ErrKnowledgeBaseNotFound
}

func TestDeleteTombstoneVectors_SetsTenantIDForDownstreamLookup(t *testing.T) {
	kb := &tombstoneTenantRecordingKB{}
	svc := &knowledgeService{
		tenantRepo: &tombstoneTenantLookup{tenant: &types.Tenant{
			ID: 1,
			RetrieverEngines: types.RetrieverEngines{Engines: []types.RetrieverEngineParams{{
				RetrieverType:       types.VectorRetrieverType,
				RetrieverEngineType: types.PostgresRetrieverEngineType,
			}}},
		}},
		kbService:      kb,
		modelService:   parentChildModelService{embedder: parentChildEmbedder{}},
		retrieveEngine: parentChildRetrieveRegistry{engine: &cleanupRecordingEngine{}},
	}

	err := svc.DeleteTombstoneVectors(context.Background(), 1, tombstoneCleanupKnowledge())

	require.NoError(t, err)
	require.True(t, kb.found, "downstream model lookup calls MustTenantIDFromContext and panics without it")
	assert.Equal(t, uint64(1), kb.tenantID)
}
