package repository

import (
	"context"
	"os"
	"sync"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// The per-knowledge advisory lock in OpenAttempt only exists on PostgreSQL;
// SQLite serializes writers, so the in-memory tests above cannot exercise it.
// This test runs against a real server when WEKNORA_SPAN_TEST_POSTGRES_DSN is
// set (same opt-in pattern as the other PostgreSQL integration tests).
const spansTestPostgresDDL = `
CREATE TABLE knowledge_processing_spans (
    id              BIGSERIAL PRIMARY KEY,
    knowledge_id    VARCHAR(64) NOT NULL,
    attempt         INTEGER     NOT NULL DEFAULT 1,
    span_id         VARCHAR(64) NOT NULL,
    parent_span_id  VARCHAR(64),
    name            VARCHAR(255) NOT NULL,
    kind            VARCHAR(16) NOT NULL,
    status          VARCHAR(16) NOT NULL,
    input           JSONB,
    output          JSONB,
    metadata        JSONB,
    error_code      VARCHAR(64),
    error_message   TEXT,
    error_detail    TEXT,
    started_at      TIMESTAMPTZ,
    finished_at     TIMESTAMPTZ,
    duration_ms     BIGINT,
    created_at      TIMESTAMPTZ DEFAULT now(),
    updated_at      TIMESTAMPTZ DEFAULT now(),
    UNIQUE (knowledge_id, attempt, span_id)
);`

func TestKnowledgeSpanRepo_OpenAttemptPostgresConcurrency(t *testing.T) {
	dsn := os.Getenv("WEKNORA_SPAN_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("set WEKNORA_SPAN_TEST_POSTGRES_DSN to run the PostgreSQL concurrency test")
	}
	admin, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Discard})
	require.NoError(t, err)
	adminSQL, err := admin.DB()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, adminSQL.Close()) })

	schema := "span_open_" + uuid.NewString()[:8]
	require.NoError(t, admin.Exec("CREATE SCHEMA "+schema).Error)
	t.Cleanup(func() { require.NoError(t, admin.Exec("DROP SCHEMA "+schema+" CASCADE").Error) })
	db, err := gorm.Open(postgres.Open(dsn+" search_path="+schema+",public"), &gorm.Config{Logger: logger.Discard})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(8)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
	require.NoError(t, db.Exec(spansTestPostgresDDL).Error)

	repo := NewKnowledgeSpanRepository(db)
	ctx := context.Background()
	kid := uuid.NewString()

	const workers = 16
	attempts := make([]int, workers)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			row := &types.KnowledgeProcessingSpan{
				KnowledgeID: kid, SpanID: uuid.NewString(),
				Name: "knowledge_processing", Kind: types.SpanKindRoot, Status: types.SpanStatusRunning,
			}
			attempts[i], errs[i] = repo.OpenAttempt(ctx, row)
		}(i)
	}
	wg.Wait()

	seen := make(map[int]struct{}, workers)
	for i := 0; i < workers; i++ {
		require.NoError(t, errs[i])
		_, dup := seen[attempts[i]]
		assert.False(t, dup, "attempt %d was handed out twice", attempts[i])
		seen[attempts[i]] = struct{}{}
	}
	assert.Len(t, seen, workers, "every concurrent open must get its own attempt")
}
