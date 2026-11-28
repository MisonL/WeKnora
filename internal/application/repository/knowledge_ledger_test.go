package repository

// The storage ledgers (knowledges.storage_size and tenants.storage_used) are
// written by approved transactions and controlled column updates only. A
// generic full-row Save persists whatever the caller loaded at read time, so a
// snapshot taken before a refund would write the stale ledger back and make the
// same bytes refundable again.

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

func newLedgerFixture(t *testing.T) (interfaces.KnowledgeRepository, *gorm.DB) {
	t.Helper()
	db := setupKnowledgeTestDB(t)
	require.NoError(t, db.AutoMigrate(&types.Knowledge{}, &types.Tenant{}))
	repo := NewKnowledgeRepository(db)
	require.NoError(t, repo.CreateKnowledge(context.Background(), &types.Knowledge{
		ID: "k1", TenantID: 7, KnowledgeBaseID: "kb", Title: "original", StorageSize: 600,
	}))
	return repo, db
}

func ledgerOf(t *testing.T, repo interfaces.KnowledgeRepository) *types.Knowledge {
	t.Helper()
	stored, err := repo.GetKnowledgeByID(context.Background(), 7, "k1")
	require.NoError(t, err)
	return stored
}

// A full-row update of a snapshot loaded before a refund must not write the
// ledger back: the refund already paid those bytes, and resurrecting them makes
// a later refund pay twice.
func TestUpdateKnowledgeDoesNotClobberStorageLedger(t *testing.T) {
	repo, db := newLedgerFixture(t)
	ctx := context.Background()
	snapshot, err := repo.GetKnowledgeByID(ctx, 7, "k1")
	require.NoError(t, err)

	// The refund zeroes the ledger in its own transaction (as the settlement
	// does), after the snapshot above was taken.
	require.NoError(t, db.Model(&types.Knowledge{}).Where("id = ?", "k1").
		UpdateColumns(map[string]any{"storage_size": 0, "updated_at": time.Now()}).Error)

	snapshot.Title = "renamed"
	require.NoError(t, repo.UpdateKnowledge(ctx, snapshot))
	stored := ledgerOf(t, repo)
	require.Equal(t, int64(0), stored.StorageSize, "the refund's ledger survives an unrelated full-row save")
	require.Equal(t, "renamed", stored.Title, "the fields the save owns are still written")
}

// The batch save is the same full-row write and gets the same protection.
func TestUpdateKnowledgeBatchDoesNotClobberStorageLedger(t *testing.T) {
	repo, db := newLedgerFixture(t)
	ctx := context.Background()
	snapshot, err := repo.GetKnowledgeByID(ctx, 7, "k1")
	require.NoError(t, err)
	require.NoError(t, db.Model(&types.Knowledge{}).Where("id = ?", "k1").
		UpdateColumns(map[string]any{"storage_size": 0, "updated_at": time.Now()}).Error)

	snapshot.Description = "batch"
	require.NoError(t, repo.UpdateKnowledgeBatch(ctx, []*types.Knowledge{snapshot}))
	stored := ledgerOf(t, repo)
	require.Equal(t, int64(0), stored.StorageSize)
	require.Equal(t, "batch", stored.Description)
}

// The approved writers still move the ledger. The add is an atomic column
// expression, so it composes with a concurrent refund instead of overwriting
// whatever value the caller happens to hold.
func TestKnowledgeStorageLedgerWriters(t *testing.T) {
	repo, db := newLedgerFixture(t)
	ctx := context.Background()

	require.NoError(t, repo.SetKnowledgeStorageSize(ctx, 7, "k1", 540))
	require.Equal(t, int64(540), ledgerOf(t, repo).StorageSize)

	require.NoError(t, repo.AddKnowledgeStorageSize(ctx, 7, "k1", 60))
	require.Equal(t, int64(600), ledgerOf(t, repo).StorageSize)

	// An id the tenant does not own is never written.
	require.ErrorIs(t, repo.AddKnowledgeStorageSize(ctx, 8, "k1", 60), ErrKnowledgeNotFound)

	// A soft-deleted row keeps its tombstone ledger: a late billing write must
	// not land on a row whose refund already ran.
	require.NoError(t, repo.SetKnowledgeStorageSize(ctx, 7, "k1", 0))
	require.NoError(t, repo.DeleteKnowledge(ctx, 7, "k1"))
	require.ErrorIs(t, repo.AddKnowledgeStorageSize(ctx, 7, "k1", 60), ErrKnowledgeNotFound)
	require.ErrorIs(t, repo.SetKnowledgeStorageSize(ctx, 7, "k1", 60), ErrKnowledgeNotFound)
	var stored types.Knowledge
	require.NoError(t, db.Unscoped().First(&stored, "id = ?", "k1").Error)
	require.Zero(t, stored.StorageSize)
}
