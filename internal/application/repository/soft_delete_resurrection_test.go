package repository

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"github.com/Tencent/WeKnora/internal/types"
)

// A full-row Save writes deleted_at from the caller's copy. When that copy was
// read before another writer soft-deleted the row, saving it put deleted_at
// back to NULL and resurrected the row — for a knowledge base that means a
// workspace whose chunks are already gone, and for a chunk a row whose vectors
// were just removed. These updates must leave deleted_at alone.
func TestFullRowSavesDoNotResurrectSoftDeletedRows(t *testing.T) {
	for _, tc := range []struct {
		name  string
		model any
		// A full-row save on a soft-deleted row may fail closed (User's Save
		// falls back to an INSERT that the protected columns make invalid);
		// what matters in every case is that the row stays deleted.
		allowSaveError bool
		update         func(t *testing.T, db *gorm.DB, stale any) error
	}{
		{
			name:  "knowledge base",
			model: &types.KnowledgeBase{},
			update: func(t *testing.T, db *gorm.DB, stale any) error {
				return NewKnowledgeBaseRepository(db).UpdateKnowledgeBase(
					context.Background(), stale.(*types.KnowledgeBase))
			},
		},
		{
			name:  "chunk",
			model: &types.Chunk{},
			update: func(t *testing.T, db *gorm.DB, stale any) error {
				return NewChunkRepository(db).UpdateChunk(
					context.Background(), stale.(*types.Chunk))
			},
		},
		{
			name:  "mcp endpoint",
			model: &types.MCPEndpoint{},
			update: func(t *testing.T, db *gorm.DB, stale any) error {
				return NewMCPEndpointRepository(db).Update(
					context.Background(), stale.(*types.MCPEndpoint))
			},
		},
		{
			name:  "embed channel",
			model: &types.EmbedChannel{},
			update: func(t *testing.T, db *gorm.DB, stale any) error {
				return NewEmbedChannelRepository(db).Update(
					context.Background(), stale.(*types.EmbedChannel))
			},
		},
		{
			name:  "custom agent",
			model: &types.CustomAgent{},
			update: func(t *testing.T, db *gorm.DB, stale any) error {
				return NewCustomAgentRepository(db).UpdateAgent(
					context.Background(), stale.(*types.CustomAgent))
			},
		},
		{
			name:           "user",
			model:          &types.User{},
			allowSaveError: true,
			update: func(t *testing.T, db *gorm.DB, stale any) error {
				return NewUserRepository(db).UpdateUser(
					context.Background(), stale.(*types.User))
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
			require.NoError(t, err)
			require.NoError(t, db.AutoMigrate(tc.model))

			row := newSoftDeletableRow(tc.name)
			require.NoError(t, db.Create(row).Error)

			// A second operator reads the row...
			stale := newSoftDeletableRow(tc.name)
			require.NoError(t, db.Where("id = ?", gormPrimaryKey(row)).Take(stale).Error)

			// ...then the first operator deletes it...
			require.NoError(t, db.Where("id = ?", gormPrimaryKey(row)).Delete(tc.model).Error)

			// ...and the stale copy is saved afterwards.
			err = tc.update(t, db, stale)
			if !tc.allowSaveError {
				require.NoError(t, err)
			}

			var loaded map[string]any
			require.NoError(t, db.Unscoped().Model(tc.model).
				Where("id = ?", gormPrimaryKey(row)).Take(&loaded).Error)
			deletedAt := loaded["deleted_at"]
			require.NotNil(t, deletedAt, "deleted_at must survive the update")
			ts, ok := deletedAt.(time.Time)
			require.True(t, ok, "deleted_at should read back as a timestamp, got %T", deletedAt)
			require.False(t, ts.IsZero(), "row was resurrected by a full-row save")
		})
	}
}

// newSoftDeletableRow builds the minimal row each table accepts.
func newSoftDeletableRow(kind string) any {
	switch kind {
	case "knowledge base":
		return &types.KnowledgeBase{ID: "kb-1", TenantID: 1, Name: "kb"}
	case "chunk":
		return &types.Chunk{ID: "c-1", TenantID: 1, KnowledgeID: "k-1", KnowledgeBaseID: "kb-1", Content: "text"}
	case "mcp endpoint":
		return &types.MCPEndpoint{ID: "ep-1", TenantID: 1, Name: "ep"}
	case "embed channel":
		return &types.EmbedChannel{ID: "ch-1", TenantID: 1, Name: "ch"}
	case "custom agent":
		return &types.CustomAgent{ID: "ag-1", TenantID: 1, Name: "agent"}
	case "user":
		return &types.User{ID: "u-1", TenantID: 1, Username: "u", Email: "u@example.com", PasswordHash: "x"}
	}
	panic("unknown kind " + kind)
}

func gormPrimaryKey(row any) any {
	switch v := row.(type) {
	case *types.KnowledgeBase:
		return v.ID
	case *types.Chunk:
		return v.ID
	case *types.MCPEndpoint:
		return v.ID
	case *types.EmbedChannel:
		return v.ID
	case *types.CustomAgent:
		return v.ID
	case *types.User:
		return v.ID
	}
	panic("unknown row type")
}
