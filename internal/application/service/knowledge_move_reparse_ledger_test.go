package service

import (
	"testing"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

// Moving a document with reparse first refunds its old index through
// cleanupKnowledgeResources (which zeroes the knowledge ledger and moves the
// tenant meter in one settlement), then rewrites the row through
// UpdateKnowledgeForTransfer. That checkpoint must not apply the pre-cleanup
// ledger snapshot a second time: the tenant meter would lose the bytes twice.
func TestMoveKnowledgeReparseRefundsStorageOnce(t *testing.T) {
	h := newReparseE2EHarness(t)
	ctx := h.writeCtx()

	doc, _ := h.ingestPDF("doc-move", "move.pdf", "# Move\n\nmovetoken", "")
	require.Greater(t, doc.StorageSize, int64(0), "fixture must have billed bytes")

	target := &types.KnowledgeBase{
		ID:               "kb-move-target",
		TenantID:         h.tenant.ID,
		Name:             "Target",
		Type:             h.kb.Type,
		EmbeddingModelID: h.kb.EmbeddingModelID,
		IndexingStrategy: types.IndexingStrategy{VectorEnabled: true},
		ChunkingConfig:   types.ChunkingConfig{ChunkSize: 512},
	}
	require.NoError(t, h.db.Create(target).Error)

	// Bystander bytes make a second decrement visible instead of being clamped
	// away at zero (which is how the existing tests missed this).
	bystander := int64(100)
	require.NoError(t, h.db.Model(&types.Tenant{}).Where("id = ?", h.tenant.ID).
		UpdateColumn("storage_used", doc.StorageSize+bystander).Error)

	moveCtx, err := access.WithKBTransferTask(ctx, h.kb, target, h.tenant.ID,
		access.KBTransferMove, "task-move-reparse", false)
	require.NoError(t, err)

	// moveOneKnowledge stamps the transfer checkpoint before switching modes;
	// moveKnowledgeReparse requires it to be present.
	state := knowledgeTransferState{
		TaskID:    "task-move-reparse",
		Operation: access.KBTransferMove,
		SourceKB:  h.kb.ID,
		TargetKB:  target.ID,
		SourceID:  doc.ID,
		Mode:      "reparse",
		Phase:     "moving",
	}
	require.NoError(t, setTransferState(doc, state))
	require.NoError(t, h.db.Model(&types.Knowledge{}).Where("id = ?", doc.ID).
		UpdateColumn("metadata", doc.Metadata).Error)

	require.NoError(t, h.svc.moveKnowledgeReparse(moveCtx, doc, h.kb, target))

	var tenant types.Tenant
	require.NoError(t, h.db.First(&tenant, "id = ?", h.tenant.ID).Error)
	require.Equal(t, bystander, tenant.StorageUsed,
		"the cleanup settlement must be the only refund; the transfer checkpoint must not subtract the old ledger again")

	var moved types.Knowledge
	require.NoError(t, h.db.First(&moved, "id = ?", doc.ID).Error)
	require.Zero(t, moved.StorageSize)
	require.Equal(t, target.ID, moved.KnowledgeBaseID)
}
