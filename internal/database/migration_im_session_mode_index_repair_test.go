package database

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// Fork-era SQLite databases recorded users_oidc_identity at version 53, so the
// upstream 0.9.1 index migration has to live above the fork's head: reusing 53
// would make golang-migrate fail to load the source, while replaying the OIDC
// column additions during the upgrade fails because SQLite has no ADD COLUMN
// IF NOT EXISTS. This walks the upgrade path of a database whose version 53
// slot was already taken.
func TestSQLiteMigrationsUpgradeForkEraIMSessionModeIndexes(t *testing.T) {
	root := sqliteRepoRoot(t)
	path := filepath.Join(t.TempDir(), "im-index-upgrade.db")
	opts := MigrationOptions{SQLiteDBPath: path}
	chdirAndRestore(t, copySQLiteMigrationsThrough(t, root, 55))
	require.NoError(t, RunMigrationsWithOptions("sqlite3://unused", opts))
	db := openSQLiteDB(t, path)

	// A fork-era database at this point already carries the OIDC columns and
	// index (the old version 53) but still the pre-0.9.1 lookups. Restore those
	// definitions so the upgrade has to narrow them.
	_, err := db.Exec(`
		DROP INDEX IF EXISTS idx_channel_lookup;
		CREATE UNIQUE INDEX idx_channel_lookup ON im_channel_sessions
			(platform, user_id, chat_id, tenant_id) WHERE deleted_at IS NULL;
		DROP INDEX IF EXISTS idx_channel_thread_lookup;
		CREATE UNIQUE INDEX idx_channel_thread_lookup ON im_channel_sessions
			(platform, chat_id, thread_id, tenant_id)
			WHERE deleted_at IS NULL AND thread_id != ''`)
	require.NoError(t, err)
	insertIMMapping(t, db, "legacy", "alice", "", "agent-1", false)
	_, err = db.Exec(`INSERT INTO im_channel_sessions
		(id, platform, user_id, chat_id, session_id, tenant_id, agent_id, thread_id)
		VALUES ('topic-1', 'feishu', 'alice', 'group', 'session-legacy', 1, 'agent-1', 'thread-1')`)
	require.ErrorContains(t, err, "UNIQUE constraint failed",
		"the stale constraint must be visible before the upgrade")

	chdirAndRestore(t, root)
	require.NoError(t, RunMigrationsWithOptions("sqlite3://unused", opts))
	assertIMMappingConstraints(t, db)
	version, dirty := sqliteMigrationState(t, db)
	require.Equal(t, expectedSQLiteMigrationVersion, version)
	require.False(t, dirty)
}
