package service

import (
	"context"
	"errors"
	"testing"

	apprepo "github.com/Tencent/WeKnora/internal/application/repository"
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

// A knowledge base deleted after its document was tombstoned can no longer
// resolve a vector store, and the KB delete task owns the engine cleanup for
// it. Refusing to settle would leave the row billed and unpurgeable forever,
// so a missing KB means "nothing addressable left to delete".
func TestDeleteTombstoneVectors_SettlesWhenKnowledgeBaseIsGone(t *testing.T) {
	svc := &knowledgeService{
		tenantRepo: &tombstoneTenantLookup{tenant: &types.Tenant{ID: 1}},
		kbService:  &tombstoneKBLookup{err: apprepo.ErrKnowledgeBaseNotFound},
	}

	err := svc.DeleteTombstoneVectors(context.Background(), 1, tombstoneCleanupKnowledge())

	require.NoError(t, err, "a missing knowledge base must not block the refund")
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
