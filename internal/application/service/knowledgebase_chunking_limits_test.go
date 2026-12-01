package service

import (
	"context"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

// The chunking fields carry documented bounds (chunk_size 100..10000,
// chunk_overlap 0..5000, parent 1..20000, child 1..10000, token_limit
// 0..100000) in the API schema, but nothing enforced them: a client could
// store a configuration the splitters were never designed for, and every
// document indexed afterwards inherited it.
func TestCreateKnowledgeBaseRejectsOutOfRangeChunking(t *testing.T) {
	repo := newFakeKBRepo()
	svc := newPR3KBService(repo, &fakeRegistry{registered: map[string]struct{}{}}, &fakeOwnership{})
	ctx := ctxWithTenantStorage(1, "minio")

	for _, tc := range []struct {
		name string
		cfg  types.ChunkingConfig
	}{
		{name: "chunk size below the minimum", cfg: types.ChunkingConfig{ChunkSize: 99}},
		{name: "chunk size above the maximum", cfg: types.ChunkingConfig{ChunkSize: 10001}},
		{name: "chunk overlap above the maximum", cfg: types.ChunkingConfig{ChunkSize: 500, ChunkOverlap: 5001}},
		{name: "negative chunk overlap", cfg: types.ChunkingConfig{ChunkSize: 500, ChunkOverlap: -1}},
		{name: "parent chunk above the maximum", cfg: types.ChunkingConfig{
			EnableParentChild: true, ParentChunkSize: 20001,
		}},
		{name: "child chunk above the maximum", cfg: types.ChunkingConfig{
			EnableParentChild: true, ChildChunkSize: 10001,
		}},
		{name: "token limit above the maximum", cfg: types.ChunkingConfig{TokenLimit: 100001}},
		{name: "token limit too small to be meaningful", cfg: types.ChunkingConfig{TokenLimit: 1}},
		{name: "unknown strategy", cfg: types.ChunkingConfig{Strategy: "bogus"}},
		{name: "overlong separator", cfg: types.ChunkingConfig{
			Separators: []string{strings.Repeat("x", 129)},
		}},
		{name: "parent chunk smaller than child", cfg: types.ChunkingConfig{
			EnableParentChild: true, ParentChunkSize: 256, ChildChunkSize: 512,
		}},
		{name: "default parent smaller than explicit child", cfg: types.ChunkingConfig{
			EnableParentChild: true, ChildChunkSize: 5000,
		}},
		{name: "too many languages", cfg: types.ChunkingConfig{
			Languages: make([]string, types.ChunkLanguagesMax+1),
		}},
		{name: "table metadata instructions over the byte cap", cfg: types.ChunkingConfig{
			TableMetadataInstructions: strings.Repeat("x", types.TableMetadataInstructionsMaxBytes+1),
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := svc.CreateKnowledgeBase(ctx, &types.KnowledgeBase{Name: "kb", ChunkingConfig: tc.cfg})
			require.Error(t, err, "an out-of-range chunking config must be refused")
		})
	}
}

// A configuration inside the documented bounds still has to be accepted, and
// the zero value keeps meaning "use the server default".
func TestCreateKnowledgeBaseAcceptsChunkingWithinBounds(t *testing.T) {
	repo := newFakeKBRepo()
	svc := newPR3KBService(repo, &fakeRegistry{registered: map[string]struct{}{}}, &fakeOwnership{})
	ctx := ctxWithTenantStorage(1, "minio")

	for _, cfg := range []types.ChunkingConfig{
		{},
		{ChunkSize: 100},
		{ChunkSize: 10000, ChunkOverlap: 5000},
		{EnableParentChild: true, ParentChunkSize: 20000, ChildChunkSize: 10000},
		{EnableParentChild: true, ChildChunkSize: 384},
		{Languages: make([]string, types.ChunkLanguagesMax)},
		{TableMetadataInstructions: strings.Repeat("x", types.TableMetadataInstructionsMaxBytes)},
		{TokenLimit: 100000},
	} {
		_, err := svc.CreateKnowledgeBase(ctx, &types.KnowledgeBase{Name: "kb", ChunkingConfig: cfg})
		require.NoError(t, err, "an in-range chunking config must be accepted: %+v", cfg)
	}
}

// Document-level process overrides reach the splitter through the same merge
// path as the knowledge base, but they were never validated: an upload could
// carry chunk_size=1 for that one document even though the base config was
// checked. Validate the merged config.
func TestValidateProcessOverridesRejectsOutOfRangeChunking(t *testing.T) {
	kb := &types.KnowledgeBase{ChunkingConfig: types.ChunkingConfig{ChunkSize: 512, ChunkOverlap: 0}}
	overrides := &types.KnowledgeProcessOverrides{
		ChunkingConfig: &types.ChunkingConfigOverride{
			ChunkingConfig: types.ChunkingConfig{ChunkSize: 1},
		},
	}
	require.Error(t, ValidateProcessOverrides(context.Background(), kb, overrides, nil),
		"a document override must not bypass the chunking bounds")
}
