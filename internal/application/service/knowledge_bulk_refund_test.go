package service

// Bulk-delete storage refund: a path that removes a whole knowledge's bytes
// returns them in one transaction. It claims the knowledge's soft-deleted
// chunk rows, reads each live ledger inside that transaction (never the plan's
// snapshot, which a per-chunk settlement may already have overtaken) and
// writes the meter and the knowledge ledger together, so a failure cannot leave
// the stamp without the payment.

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/types"
)

// TestBulkRefundSettlementSettlesLedgersAtomically pins the contract: the live
// ledger is what gets paid. Here a per-chunk settlement already refunded 100
// of the planned 600 bytes, so the bulk path must move only the remaining 500
// (and zero both ledgers) instead of subtracting the stale snapshot again.
func TestBulkRefundSettlementSettlesLedgersAtomically(t *testing.T) {
	ctx, chunkRepo, _, _, db := newFAQVectorSettlementFixture(t)

	// k1 is planned at 600 bytes; "dead" (100) settles on its own first.
	_, err := chunkRepo.SettleVectorRefunds(ctx, 7, map[string]int64{"dead": 100})
	require.NoError(t, err)

	// The plan was computed before that settlement and still says 600.
	result, err := chunkRepo.SettleBulkKnowledgeRefunds(ctx, 7, []string{"k1"})
	require.NoError(t, err)
	require.Equal(t, int64(500), result.Total, "only the live knowledge balance is refunded")
	require.Equal(t, int64(500), result.PerKnowledge["k1"])

	var tenant types.Tenant
	require.NoError(t, db.First(&tenant, 7).Error)
	require.Equal(t, int64(400), tenant.StorageUsed, "1000 - 100 (per-chunk) - 500 (bulk)")
	var knowledge types.Knowledge
	require.NoError(t, db.First(&knowledge, "id = ?", "k1").Error)
	require.Equal(t, int64(0), knowledge.StorageSize)
}

// A second bulk attempt after the first one paid finds the ledger at zero and
// refunds nothing: the knowledge ledger, not the plan, bounds the payment.
func TestBulkRefundSettlementRetryPaysNothing(t *testing.T) {
	ctx, chunkRepo, _, _, db := newFAQVectorSettlementFixture(t)

	first, err := chunkRepo.SettleBulkKnowledgeRefunds(ctx, 7, []string{"k1"})
	require.NoError(t, err)
	require.Equal(t, int64(600), first.Total)

	second, err := chunkRepo.SettleBulkKnowledgeRefunds(ctx, 7, []string{"k1"})
	require.NoError(t, err)
	require.Equal(t, int64(0), second.Total, "a retry of the bulk refund pays nothing")

	var tenant types.Tenant
	require.NoError(t, db.First(&tenant, 7).Error)
	require.Equal(t, int64(400), tenant.StorageUsed)
}

// The bulk refund stamps the chunks it covers, so a later per-chunk settlement
// of the same rows pays nothing: the two paths cannot pay the same bytes twice
// in either order.
func TestBulkRefundSettlementBlocksLaterPerChunkPayment(t *testing.T) {
	ctx, chunkRepo, _, _, db := newFAQVectorSettlementFixture(t)

	_, err := chunkRepo.SettleBulkKnowledgeRefunds(ctx, 7, []string{"k1"})
	require.NoError(t, err)

	// "dead" was never settled on its own; only the bulk path paid for it.
	settlement, err := chunkRepo.SettleVectorRefunds(ctx, 7, map[string]int64{"dead": 100})
	require.NoError(t, err)
	require.Equal(t, int64(0), settlement.Total, "the bulk refund already paid these bytes")

	var tenant types.Tenant
	require.NoError(t, db.First(&tenant, 7).Error)
	require.Equal(t, int64(400), tenant.StorageUsed)
}

// A knowledge whose row is already gone (hard-deleted by a tombstone sweep)
// refunds nothing and does not fail the bulk delete.
func TestBulkRefundSettlementSkipsMissingKnowledgeRows(t *testing.T) {
	ctx, chunkRepo, _, _, db := newFAQVectorSettlementFixture(t)

	result, err := chunkRepo.SettleBulkKnowledgeRefunds(ctx, 7, []string{"never-existed"})
	require.NoError(t, err)
	require.Equal(t, int64(0), result.Total)

	var tenant types.Tenant
	require.NoError(t, db.First(&tenant, 7).Error)
	require.Equal(t, int64(1000), tenant.StorageUsed)
}

// The per-chunk settlement reads the knowledge row without the soft-delete
// filter: a knowledge another writer just soft-deleted still carries the ledger
// its chunks were billed to, and those bytes must be paid rather than stranded
// on a tombstone.
func TestPerChunkSettlementPaysSoftDeletedKnowledgeLedger(t *testing.T) {
	ctx, chunkRepo, _, _, db := newFAQVectorSettlementFixture(t)

	// The knowledge row is deleted while its soft-deleted chunks are still
	// awaiting settlement (the delete path refunds after the tombstone).
	require.NoError(t, db.Where("id = ?", "k1").Delete(&types.Knowledge{}).Error)

	settlement, err := chunkRepo.SettleVectorRefunds(ctx, 7, map[string]int64{"dead": 100})
	require.NoError(t, err)
	require.Equal(t, int64(100), settlement.Total, "the tombstone's ledger still pays its chunks")

	var tenant types.Tenant
	require.NoError(t, db.First(&tenant, 7).Error)
	require.Equal(t, int64(900), tenant.StorageUsed)
	var knowledge types.Knowledge
	require.NoError(t, db.Unscoped().First(&knowledge, "id = ?", "k1").Error)
	require.Equal(t, int64(500), knowledge.StorageSize)
}
