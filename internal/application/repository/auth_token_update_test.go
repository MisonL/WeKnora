package repository

// Revoking a token must not write back the other columns of the snapshot it was
// loaded from. The reuse flag can be set by another request in between, and a
// full-row Save would erase it -- which is exactly the flag the rotation that
// won the race re-checks after minting its replacement pair.

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"github.com/Tencent/WeKnora/internal/types"
)

func TestUpdateTokenKeepsConcurrentReuseMark(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file:auth-token-update?mode=memory&cache=shared"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
	require.NoError(t, db.AutoMigrate(&types.AuthToken{}))

	token := &types.AuthToken{
		ID: "tok-1", UserID: "user-1", Token: "value", TokenType: "refresh_token",
		ExpiresAt: time.Now().Add(time.Hour),
	}
	require.NoError(t, db.Create(token).Error)
	repo := NewAuthTokenRepository(db)
	ctx := context.Background()

	// This request loaded the row before the replay was detected.
	snapshot, err := repo.GetTokenByValue(ctx, "value")
	require.NoError(t, err)

	// Another request marks the token as reused.
	require.NoError(t, repo.MarkRefreshTokenReuse(ctx, "value"))

	snapshot.IsRevoked = true
	snapshot.UpdatedAt = time.Now()
	require.NoError(t, repo.UpdateToken(ctx, snapshot))

	stored, err := repo.GetTokenByValue(ctx, "value")
	require.NoError(t, err)
	require.True(t, stored.IsRevoked, "the revocation is written")
	require.True(t, stored.ReuseMarked, "the concurrent reuse mark survives the revocation")
}
