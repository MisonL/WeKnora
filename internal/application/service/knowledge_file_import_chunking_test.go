package service

import (
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The file import gate is the only validation the upload path passes through,
// so a process_config with an out-of-range chunking config must be rejected
// here (it used to be accepted and produce a pathological split at parse time).
func TestResolveFileImportProcessConfigRejectsInvalidChunking(t *testing.T) {
	h := newReplaceFileHarness(t)
	kb := &types.KnowledgeBase{ID: "kb-1", TenantID: 7, Type: types.KnowledgeBaseTypeDocument}
	overrides := &types.KnowledgeProcessOverrides{
		ChunkingConfig: &types.ChunkingConfigOverride{ChunkingConfig: types.ChunkingConfig{ChunkSize: 1}},
	}

	_, err := resolveFileImportProcessConfig(h.ctx, kb, "md", overrides, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "chunk_size")

	tokenLimit := 1
	overrides = &types.KnowledgeProcessOverrides{
		ChunkingConfig: &types.ChunkingConfigOverride{TokenLimit: &tokenLimit},
	}
	_, err = resolveFileImportProcessConfig(h.ctx, kb, "md", overrides, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "token_limit")

	// A valid override still passes.
	overrides = &types.KnowledgeProcessOverrides{
		ChunkingConfig: &types.ChunkingConfigOverride{ChunkingConfig: types.ChunkingConfig{ChunkSize: 500}},
	}
	_, err = resolveFileImportProcessConfig(h.ctx, kb, "md", overrides, nil)
	require.NoError(t, err)
}
