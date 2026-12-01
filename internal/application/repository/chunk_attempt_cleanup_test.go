package repository

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

const chunkAttemptSpansDDL = `
CREATE TABLE IF NOT EXISTS knowledge_processing_spans (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    knowledge_id VARCHAR(64) NOT NULL,
    attempt      INTEGER NOT NULL DEFAULT 1
);`

func seedChunksWithAttempt(t *testing.T, attempt int) (*chunkRepository, *gorm.DB, string, *types.Chunk) {
	t.Helper()
	db := setupChunkTestDB(t)
	require.NoError(t, db.Exec(chunkAttemptSpansDDL).Error)
	repo := &chunkRepository{db: db}
	kbID, kid := uuid.New().String(), uuid.New().String()
	chunk := makeChunk(kbID, kid, types.ChunkTypeText)
	require.NoError(t, repo.CreateChunks(context.Background(), []*types.Chunk{chunk}))
	require.NoError(t, db.Exec(
		`INSERT INTO knowledge_processing_spans (knowledge_id, attempt) VALUES (?, ?)`, kid, attempt,
	).Error)
	return repo, db, kid, chunk
}

// The delete is the cleanup's critical section: it must not remove chunks when
// a newer attempt has already opened, or that attempt loses its fresh chunks.
func TestDeleteChunksByKnowledgeIDIfAttemptCurrent_SkipsWhenSuperseded(t *testing.T) {
	repo, db, kid, chunk := seedChunksWithAttempt(t, 2)
	ctx := context.Background()

	deleted, err := repo.DeleteChunksByKnowledgeIDIfAttemptCurrent(ctx, chunk.TenantID, kid, 1)

	require.NoError(t, err)
	assert.False(t, deleted, "a newer attempt owns the knowledge")
	ids, err := repo.ListChunkIDsByKnowledgeID(ctx, chunk.TenantID, kid)
	require.NoError(t, err)
	assert.Equal(t, []string{chunk.ID}, ids, "the winner's chunk must survive")
	var live int64
	require.NoError(t, db.Model(&types.Chunk{}).Where("knowledge_id = ?", kid).Count(&live).Error)
	assert.Equal(t, int64(1), live)
}

func TestDeleteChunksByKnowledgeIDIfAttemptCurrent_DeletesCurrentAttempt(t *testing.T) {
	repo, db, kid, chunk := seedChunksWithAttempt(t, 2)
	ctx := context.Background()

	deleted, err := repo.DeleteChunksByKnowledgeIDIfAttemptCurrent(ctx, chunk.TenantID, kid, 2)

	require.NoError(t, err)
	assert.True(t, deleted)
	var live int64
	require.NoError(t, db.Model(&types.Chunk{}).Where("knowledge_id = ?", kid).Count(&live).Error)
	assert.Zero(t, live)
	// The id snapshot still reports soft-deleted rows, so a cleanup that ran
	// after the delete could still drop their engine vectors.
	ids, err := repo.ListChunkIDsByKnowledgeID(ctx, chunk.TenantID, kid)
	require.NoError(t, err)
	assert.Equal(t, []string{chunk.ID}, ids)
}
