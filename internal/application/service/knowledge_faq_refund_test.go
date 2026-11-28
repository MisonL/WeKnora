package service

// Dev item 3 (storage-meter idempotent refund): the bytes of a deleted FAQ
// chunk must return to the storage ledgers exactly once, no matter whether the
// synchronous vector delete, the durable cleanup task, or several retries of
// either performed the removal. The claim lives per chunk row: whoever flips
// vector_refunded_at from NULL owns that row's refund, and the claim, the
// tenant meter and the knowledge ledger commit together or not at all.

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/hibiken/asynq"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/models/embedding"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// newFAQVectorSettlementRepo opens a fresh sqlite database carrying every table
// the settlement touches: the chunk rows that own the claim marker, the tenant
// meter and the per-knowledge ledger. The raw handle is returned for the tests
// that must read or delete rows the repositories scope out.
func newFAQVectorSettlementRepo(t *testing.T) (
	interfaces.ChunkRepository, interfaces.TenantRepository, interfaces.KnowledgeRepository, *gorm.DB,
) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
	require.NoError(t, db.AutoMigrate(&types.Chunk{}, &types.Tenant{}, &types.TenantMember{}, &types.Knowledge{}))
	return repository.NewChunkRepository(db),
		repository.NewTenantRepository(db),
		repository.NewKnowledgeRepository(db),
		db
}

func newFAQVectorSettlementFixture(t *testing.T) (
	ctx context.Context,
	chunkRepo interfaces.ChunkRepository,
	tenantRepo interfaces.TenantRepository,
	knowledgeRepo interfaces.KnowledgeRepository,
	db *gorm.DB,
) {
	t.Helper()
	ctx = context.Background()
	chunkRepo, tenantRepo, knowledgeRepo, db = newFAQVectorSettlementRepo(t)
	require.NoError(t, tenantRepo.CreateTenant(ctx, &types.Tenant{ID: 7, StorageUsed: 1000}))
	require.NoError(t, knowledgeRepo.CreateKnowledge(ctx, &types.Knowledge{
		ID: "k1", TenantID: 7, KnowledgeBaseID: "kb", StorageSize: 600,
	}))
	require.NoError(t, knowledgeRepo.CreateKnowledge(ctx, &types.Knowledge{
		ID: "k2", TenantID: 7, KnowledgeBaseID: "kb", StorageSize: 100,
	}))
	require.NoError(t, chunkRepo.CreateChunks(ctx, []*types.Chunk{
		{ID: "live", TenantID: 7, KnowledgeBaseID: "kb", KnowledgeID: "k1",
			ChunkType: types.ChunkTypeFAQ, Content: "q", IsEnabled: true},
		{ID: "dead", TenantID: 7, KnowledgeBaseID: "kb", KnowledgeID: "k1",
			ChunkType: types.ChunkTypeFAQ, Content: "q", IsEnabled: true},
		{ID: "dead2", TenantID: 7, KnowledgeBaseID: "kb", KnowledgeID: "k2",
			ChunkType: types.ChunkTypeFAQ, Content: "q", IsEnabled: true},
		{ID: "foreign", TenantID: 8, KnowledgeBaseID: "kb", KnowledgeID: "k1",
			ChunkType: types.ChunkTypeFAQ, Content: "q", IsEnabled: true},
	}))
	require.NoError(t, chunkRepo.DeleteChunk(ctx, 7, "dead"))
	require.NoError(t, chunkRepo.DeleteChunk(ctx, 7, "dead2"))
	require.NoError(t, chunkRepo.DeleteChunk(ctx, 8, "foreign"))
	return ctx, chunkRepo, tenantRepo, knowledgeRepo, db
}

func TestSettleVectorRefundsClaimsEachRowOnce(t *testing.T) {
	ctx, chunkRepo, tenantRepo, knowledgeRepo, _ := newFAQVectorSettlementFixture(t)

	sizes := map[string]int64{
		"live": 501, "dead": 100, "dead2": 50, "foreign": 999, "missing": 42,
	}
	settlement, err := chunkRepo.SettleVectorRefunds(ctx, 7, sizes)
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"dead", "dead2"}, settlement.ChunkIDs,
		"only this tenant's soft-deleted rows with a known size are claimable")
	require.Equal(t, int64(150), settlement.Total)
	require.Equal(t, map[string]int64{"k1": 100, "k2": 50}, settlement.PerKnowledge)

	tenant, err := tenantRepo.GetTenantByID(ctx, 7)
	require.NoError(t, err)
	require.Equal(t, int64(850), tenant.StorageUsed, "the claimed bytes leave the tenant meter")
	k1, err := knowledgeRepo.GetKnowledgeByID(ctx, 7, "k1")
	require.NoError(t, err)
	require.Equal(t, int64(500), k1.StorageSize, "the knowledge ledger moves with the meter")
	k2, err := knowledgeRepo.GetKnowledgeByID(ctx, 7, "k2")
	require.NoError(t, err)
	require.Equal(t, int64(50), k2.StorageSize)

	// A second settlement of the same rows is the dedup: nothing is refunded.
	again, err := chunkRepo.SettleVectorRefunds(ctx, 7, sizes)
	require.NoError(t, err)
	require.Empty(t, again.ChunkIDs, "a claimed row is never refunded twice")
	require.Zero(t, again.Total)
	tenant, err = tenantRepo.GetTenantByID(ctx, 7)
	require.NoError(t, err)
	require.Equal(t, int64(850), tenant.StorageUsed)
}

// The marker must survive a full-row save of a stale in-memory chunk: callers
// that edit a row keep ownership of vector_refunded_at only through the claim.
func TestVectorRefundMarkerSurvivesFullRowSave(t *testing.T) {
	ctx, chunkRepo, _, _, _ := newFAQVectorSettlementFixture(t)

	settled, err := chunkRepo.SettleVectorRefunds(ctx, 7, map[string]int64{"dead": 10})
	require.NoError(t, err)
	require.Len(t, settled.ChunkIDs, 1)

	// A stale struct loaded before the claim must not clear the marker.
	stale := &types.Chunk{ID: "dead", TenantID: 7, KnowledgeBaseID: "kb", KnowledgeID: "k1",
		ChunkType: types.ChunkTypeFAQ, Content: "edited", IsEnabled: true,
		CreatedAt: time.Now().Add(-time.Hour), UpdatedAt: time.Now()}
	require.NoError(t, chunkRepo.UpdateChunk(ctx, stale))

	settled, err = chunkRepo.SettleVectorRefunds(ctx, 7, map[string]int64{"dead": 10})
	require.NoError(t, err)
	require.Empty(t, settled.ChunkIDs, "a full-row save must not reopen a settled refund")
}

func TestSettleVectorRefundsClampsLedgersAtZero(t *testing.T) {
	chunkRepo, tenantRepo, knowledgeRepo, _ := newFAQVectorSettlementRepo(t)
	ctx := context.Background()
	require.NoError(t, tenantRepo.CreateTenant(ctx, &types.Tenant{ID: 7, StorageUsed: 20}))
	require.NoError(t, knowledgeRepo.CreateKnowledge(ctx, &types.Knowledge{
		ID: "k1", TenantID: 7, KnowledgeBaseID: "kb", StorageSize: 30,
	}))
	require.NoError(t, chunkRepo.CreateChunks(ctx, []*types.Chunk{
		{ID: "dead", TenantID: 7, KnowledgeBaseID: "kb", KnowledgeID: "k1",
			ChunkType: types.ChunkTypeFAQ, Content: "q", IsEnabled: true},
	}))
	require.NoError(t, chunkRepo.DeleteChunk(ctx, 7, "dead"))

	settlement, err := chunkRepo.SettleVectorRefunds(ctx, 7, map[string]int64{"dead": 100})
	require.NoError(t, err)
	require.Equal(t, int64(30), settlement.Total,
		"the refund is bounded by what the knowledge ledger still holds for these chunks")

	tenant, err := tenantRepo.GetTenantByID(ctx, 7)
	require.NoError(t, err)
	require.Zero(t, tenant.StorageUsed, "the meter never goes negative")
	k1, err := knowledgeRepo.GetKnowledgeByID(ctx, 7, "k1")
	require.NoError(t, err)
	require.Zero(t, k1.StorageSize, "the knowledge ledger never goes negative")
}

// A knowledge row that no longer exists (whole-document deletion already
// refunded it in bulk) must not fail the settlement: the tenant meter is still
// returned, the missing ledger simply has nothing left to decrement.
func TestSettleVectorRefundsToleratesMissingKnowledgeRow(t *testing.T) {
	chunkRepo, tenantRepo, _, _ := newFAQVectorSettlementRepo(t)
	ctx := context.Background()
	require.NoError(t, tenantRepo.CreateTenant(ctx, &types.Tenant{ID: 7, StorageUsed: 1000}))
	require.NoError(t, chunkRepo.CreateChunks(ctx, []*types.Chunk{
		{ID: "dead", TenantID: 7, KnowledgeBaseID: "kb", KnowledgeID: "ghost",
			ChunkType: types.ChunkTypeFAQ, Content: "q", IsEnabled: true},
	}))
	require.NoError(t, chunkRepo.DeleteChunk(ctx, 7, "dead"))

	settlement, err := chunkRepo.SettleVectorRefunds(ctx, 7, map[string]int64{"dead": 60})
	require.NoError(t, err)
	require.Equal(t, int64(60), settlement.Total)
	tenant, err := tenantRepo.GetTenantByID(ctx, 7)
	require.NoError(t, err)
	require.Equal(t, int64(940), tenant.StorageUsed)
}

// A soft-deleted tenant still owns its storage meter: a document deleted from
// it must get its bytes back, and the durable cleanup task must be able to do
// the same.
func TestSettleVectorRefundsRefundsSoftDeletedTenant(t *testing.T) {
	ctx, chunkRepo, tenantRepo, _, db := newFAQVectorSettlementFixture(t)
	require.NoError(t, tenantRepo.DeleteTenant(ctx, 7))

	settlement, err := chunkRepo.SettleVectorRefunds(ctx, 7, map[string]int64{"dead": 100, "dead2": 50})
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"dead", "dead2"}, settlement.ChunkIDs,
		"the meter of a soft-deleted tenant still exists and is still owed the refund")
	require.Equal(t, int64(150), settlement.Total)

	var used int64
	require.NoError(t, db.Unscoped().Model(&types.Tenant{}).Where("id = ?", 7).
		Select("storage_used").Scan(&used).Error)
	require.Equal(t, int64(850), used)
}

// A physically purged tenant has no meter left to move; settlement must not
// fail (the durable task would retry forever over bytes nobody bills any more),
// and above all it must not mark the rows refunded: a marker means the bytes
// were returned, and committing one without paying would lose them for good.
func TestSettleVectorRefundsSkipsPurgedTenant(t *testing.T) {
	ctx, chunkRepo, _, _, db := newFAQVectorSettlementFixture(t)
	require.NoError(t, db.Unscoped().Where("id = ?", 7).Delete(&types.Tenant{}).Error)

	settlement, err := chunkRepo.SettleVectorRefunds(ctx, 7, map[string]int64{"dead": 100})
	require.NoError(t, err)
	require.Empty(t, settlement.ChunkIDs)

	var marked int64
	require.NoError(t, db.Unscoped().Model(&types.Chunk{}).
		Where("id IN ? AND vector_refunded_at IS NOT NULL", []string{"dead", "dead2"}).
		Count(&marked).Error)
	require.Zero(t, marked, "a settlement that paid nothing may claim nothing")

	// Restore the meter and the same rows settle normally.
	require.NoError(t, db.Unscoped().Create(&types.Tenant{ID: 7, StorageUsed: 1000}).Error)
	settlement, err = chunkRepo.SettleVectorRefunds(ctx, 7, map[string]int64{"dead": 100})
	require.NoError(t, err)
	require.Equal(t, []string{"dead"}, settlement.ChunkIDs)
}

// sizedFAQVectorEngine estimates a fixed byte count per index entry, so the
// refund paths have a non-zero size to report.
type sizedFAQVectorEngine struct {
	interfaces.RetrieveEngineService
	perIndex int64
	err      error
	mu       sync.Mutex
	batches  [][]string
}

func (*sizedFAQVectorEngine) EngineType() types.RetrieverEngineType {
	return types.SQLiteRetrieverEngineType
}

func (*sizedFAQVectorEngine) Support() []types.RetrieverType {
	return []types.RetrieverType{types.VectorRetrieverType}
}

func (e *sizedFAQVectorEngine) EstimateStorageSize(
	_ context.Context, _ embedding.Embedder, list []*types.IndexInfo, _ []types.RetrieverType,
) int64 {
	return e.perIndex * int64(len(list))
}

func (e *sizedFAQVectorEngine) DeleteByChunkIDList(_ context.Context, ids []string, _ int, _ string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.err != nil {
		return e.err
	}
	e.batches = append(e.batches, append([]string(nil), ids...))
	return nil
}

func setupFAQRefundService(t *testing.T, perIndex int64, vectorErr error) (
	*knowledgeService, *sizedFAQVectorEngine, interfaces.TenantRepository, interfaces.KnowledgeRepository,
) {
	t.Helper()
	chunkRepo, tenantRepo, knowledgeRepo, _ := newFAQVectorSettlementRepo(t)
	engine := &sizedFAQVectorEngine{perIndex: perIndex, err: vectorErr}
	svc := &knowledgeService{
		chunkRepo:      chunkRepo,
		tenantRepo:     tenantRepo,
		modelService:   faqVectorEmbeddings{embedding: &faqVectorEmbedder{}},
		retrieveEngine: recordingVectorRegistry{engine: engine},
		repo:           knowledgeRepo,
	}
	return svc, engine, tenantRepo, knowledgeRepo
}

func TestDeleteFAQChunkVectorsRefundsEachRowOnce(t *testing.T) {
	svc, engine, tenantRepo, knowledgeRepo := setupFAQRefundService(t, 40, nil)
	ctx := faqVectorFallbackContext() // tenant 1

	require.NoError(t, tenantRepo.CreateTenant(context.Background(), &types.Tenant{ID: 1, StorageUsed: 1000}))
	require.NoError(t, knowledgeRepo.CreateKnowledge(context.Background(), &types.Knowledge{
		ID: "knowledge", TenantID: 1, KnowledgeBaseID: "kb", StorageSize: 1000,
	}))
	chunks := []*types.Chunk{
		{ID: "c1", TenantID: 1, KnowledgeBaseID: "kb", KnowledgeID: "knowledge",
			ChunkType: types.ChunkTypeFAQ, Content: "q1", IsEnabled: true},
		{ID: "c2", TenantID: 1, KnowledgeBaseID: "kb", KnowledgeID: "knowledge",
			ChunkType: types.ChunkTypeFAQ, Content: "q2", IsEnabled: true},
	}
	require.NoError(t, svc.chunkRepo.CreateChunks(context.Background(), chunks))
	// The caller deletes the rows before asking for their vectors.
	require.NoError(t, svc.chunkRepo.DeleteChunk(context.Background(), 1, "c1"))
	require.NoError(t, svc.chunkRepo.DeleteChunk(context.Background(), 1, "c2"))

	kb := &types.KnowledgeBase{ID: "kb", TenantID: 1, EmbeddingModelID: "model",
		Type: types.KnowledgeBaseTypeFAQ}
	knowledge := &types.Knowledge{ID: "knowledge", TenantID: 1, KnowledgeBaseID: "kb", StorageSize: 1000}

	require.NoError(t, svc.deleteFAQChunkVectors(ctx, kb, knowledge, chunks))
	require.Equal(t, int64(920), knowledge.StorageSize, "the in-memory copy mirrors the settlement")

	tenant, err := tenantRepo.GetTenantByID(context.Background(), 1)
	require.NoError(t, err)
	require.Equal(t, int64(920), tenant.StorageUsed)
	stored, err := knowledgeRepo.GetKnowledgeByID(context.Background(), 1, "knowledge")
	require.NoError(t, err)
	require.Equal(t, int64(920), stored.StorageSize)

	// Retrying the same delete (a replayed import batch) must not refund again.
	require.NoError(t, svc.deleteFAQChunkVectors(ctx, kb, knowledge, chunks))
	tenant, err = tenantRepo.GetTenantByID(context.Background(), 1)
	require.NoError(t, err)
	require.Equal(t, int64(920), tenant.StorageUsed, "a retry finds the markers and refunds nothing")
	stored, err = knowledgeRepo.GetKnowledgeByID(context.Background(), 1, "knowledge")
	require.NoError(t, err)
	require.Equal(t, int64(920), stored.StorageSize)
	require.Len(t, engine.batches, 2, "the vector delete itself still runs on every attempt (idempotent)")
}

// The settlement transaction stamps the knowledge row's updated_at whenever it
// pays, so the container document shows the deletion. A repeat that pays nothing
// is not a change to the document and must leave the row alone: that is the
// behaviour a claim-based refund has in place of refunding unconditionally.
func TestDeleteFAQChunkVectorsTimestampsOnlyWhenItPays(t *testing.T) {
	svc, _, tenantRepo, knowledgeRepo := setupFAQRefundService(t, 40, nil)
	ctx := faqVectorFallbackContext()

	require.NoError(t, tenantRepo.CreateTenant(context.Background(), &types.Tenant{ID: 1, StorageUsed: 1000}))
	stale := time.Now().Add(-time.Hour)
	require.NoError(t, knowledgeRepo.CreateKnowledge(context.Background(), &types.Knowledge{
		ID: "knowledge", TenantID: 1, KnowledgeBaseID: "kb", StorageSize: 1000, UpdatedAt: stale,
	}))
	chunks := []*types.Chunk{
		{ID: "c1", TenantID: 1, KnowledgeBaseID: "kb", KnowledgeID: "knowledge",
			ChunkType: types.ChunkTypeFAQ, Content: "q1", IsEnabled: true},
	}
	require.NoError(t, svc.chunkRepo.CreateChunks(context.Background(), chunks))
	require.NoError(t, svc.chunkRepo.DeleteChunk(context.Background(), 1, "c1"))

	kb := &types.KnowledgeBase{ID: "kb", TenantID: 1, EmbeddingModelID: "model",
		Type: types.KnowledgeBaseTypeFAQ}
	knowledge := &types.Knowledge{ID: "knowledge", TenantID: 1, KnowledgeBaseID: "kb", StorageSize: 1000}
	require.NoError(t, svc.deleteFAQChunkVectors(ctx, kb, knowledge, chunks))

	stored, err := knowledgeRepo.GetKnowledgeByID(context.Background(), 1, "knowledge")
	require.NoError(t, err)
	require.Equal(t, int64(960), stored.StorageSize)
	require.True(t, stored.UpdatedAt.After(stale), "the refund is recorded on the document")

	beforeRepeat := stored.UpdatedAt
	require.NoError(t, svc.deleteFAQChunkVectors(ctx, kb, knowledge, chunks))
	stored, err = knowledgeRepo.GetKnowledgeByID(context.Background(), 1, "knowledge")
	require.NoError(t, err)
	require.Equal(t, beforeRepeat, stored.UpdatedAt,
		"a repeat that refunds nothing is not a change to the document")
}

func TestDeleteFAQChunkVectorsRefundsNothingWhenVectorsRemain(t *testing.T) {
	svc, _, tenantRepo, knowledgeRepo := setupFAQRefundService(t, 40, errors.New("vector store unavailable"))
	ctx := faqVectorFallbackContext()

	require.NoError(t, tenantRepo.CreateTenant(context.Background(), &types.Tenant{ID: 1, StorageUsed: 1000}))
	require.NoError(t, knowledgeRepo.CreateKnowledge(context.Background(), &types.Knowledge{
		ID: "knowledge", TenantID: 1, KnowledgeBaseID: "kb", StorageSize: 1000,
	}))
	chunks := []*types.Chunk{
		{ID: "c1", TenantID: 1, KnowledgeBaseID: "kb", KnowledgeID: "knowledge",
			ChunkType: types.ChunkTypeFAQ, Content: "q1", IsEnabled: true},
	}
	require.NoError(t, svc.chunkRepo.CreateChunks(context.Background(), chunks))
	require.NoError(t, svc.chunkRepo.DeleteChunk(context.Background(), 1, "c1"))

	kb := &types.KnowledgeBase{ID: "kb", TenantID: 1, EmbeddingModelID: "model",
		Type: types.KnowledgeBaseTypeFAQ}
	knowledge := &types.Knowledge{ID: "knowledge", TenantID: 1, KnowledgeBaseID: "kb", StorageSize: 1000}

	require.Error(t, svc.deleteFAQChunkVectors(ctx, kb, knowledge, chunks))
	tenant, err := tenantRepo.GetTenantByID(context.Background(), 1)
	require.NoError(t, err)
	require.Equal(t, int64(1000), tenant.StorageUsed,
		"bytes whose vectors were not deleted stay billed")
	stored, err := knowledgeRepo.GetKnowledgeByID(context.Background(), 1, "knowledge")
	require.NoError(t, err)
	require.Equal(t, int64(1000), stored.StorageSize)
}

// --- durable cleanup task ------------------------------------------------

type faqRefundKBService struct {
	interfaces.KnowledgeBaseService
	kb  *types.KnowledgeBase
	err error
}

func (s faqRefundKBService) GetKnowledgeBaseByID(context.Context, string) (*types.KnowledgeBase, error) {
	if s.err != nil {
		return nil, s.err
	}
	return s.kb, nil
}

func setupFAQRefundCleanupTask(t *testing.T, perIndex int64) (
	*knowledgeTagService, *sizedFAQVectorEngine, interfaces.TenantRepository, interfaces.KnowledgeRepository,
) {
	t.Helper()
	chunkRepo, tenantRepo, knowledgeRepo, _ := newFAQVectorSettlementRepo(t)
	engine := &sizedFAQVectorEngine{perIndex: perIndex}
	svc := &knowledgeTagService{
		chunkRepo:      chunkRepo,
		modelService:   faqVectorEmbeddings{embedding: &faqVectorEmbedder{}},
		retrieveEngine: recordingVectorRegistry{engine: engine},
		kbService: faqRefundKBService{kb: &types.KnowledgeBase{
			ID: "kb", TenantID: 1, Type: types.KnowledgeBaseTypeFAQ, EmbeddingModelID: "model",
		}},
		knowledgeRepo: knowledgeRepo,
	}
	return svc, engine, tenantRepo, knowledgeRepo
}

func indexDeletePayloadTask(t *testing.T, payload types.IndexDeletePayload) *asynq.Task {
	t.Helper()
	raw, err := json.Marshal(payload)
	require.NoError(t, err)
	return asynq.NewTask(types.TypeIndexDeleteIfDeleted, raw)
}

// The cleanup task is the durable half of the refund: rows whose synchronous
// delete never refunded (the process died between row and vector delete) come
// back through it, and a retry of the task must not pay twice.
func TestProcessIndexDeleteRefundsDeletedFAQVectorsOnce(t *testing.T) {
	svc, engine, tenantRepo, knowledgeRepo := setupFAQRefundCleanupTask(t, 40)
	ctx := context.Background()

	require.NoError(t, tenantRepo.CreateTenant(ctx, &types.Tenant{ID: 1, StorageUsed: 1000}))
	require.NoError(t, knowledgeRepo.CreateKnowledge(ctx, &types.Knowledge{
		ID: "knowledge", TenantID: 1, KnowledgeBaseID: "kb", StorageSize: 1000,
	}))
	require.NoError(t, svc.chunkRepo.CreateChunks(ctx, []*types.Chunk{
		{ID: "c1", TenantID: 1, KnowledgeBaseID: "kb", KnowledgeID: "knowledge",
			ChunkType: types.ChunkTypeFAQ, Content: "q1", IsEnabled: true},
		{ID: "c2", TenantID: 1, KnowledgeBaseID: "kb", KnowledgeID: "knowledge",
			ChunkType: types.ChunkTypeFAQ, Content: "q2", IsEnabled: true},
	}))
	require.NoError(t, svc.chunkRepo.DeleteChunk(ctx, 1, "c2"))

	task := indexDeletePayloadTask(t, types.IndexDeletePayload{
		TenantID: 1, KnowledgeBaseID: "kb", EmbeddingModelID: "model",
		KBType: types.KnowledgeTypeFAQ, ChunkIDs: []string{"c1", "c2"},
		OnlyIfDeleted:    true,
		RefundStorage:    true,
		EffectiveEngines: faqVectorEngineParams(),
	})

	require.NoError(t, svc.ProcessIndexDelete(ctx, task))
	require.Equal(t, [][]string{{"c2"}}, engine.batches, "only the deleted row's vectors are touched")

	tenant, err := tenantRepo.GetTenantByID(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, int64(960), tenant.StorageUsed, "the cleanup task returns the bytes it freed")
	stored, err := knowledgeRepo.GetKnowledgeByID(ctx, 1, "knowledge")
	require.NoError(t, err)
	require.Equal(t, int64(960), stored.StorageSize)

	require.NoError(t, svc.ProcessIndexDelete(ctx, task))
	tenant, err = tenantRepo.GetTenantByID(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, int64(960), tenant.StorageUsed, "a task retry cannot refund twice")
	stored, err = knowledgeRepo.GetKnowledgeByID(ctx, 1, "knowledge")
	require.NoError(t, err)
	require.Equal(t, int64(960), stored.StorageSize)
}

// Only the FAQ cleanup producer sets OnlyIfDeleted. A payload that names a
// non-FAQ base keeps the old behaviour: vectors are removed, no refund.
func TestProcessIndexDeleteSkipsRefundForNonFAQPayload(t *testing.T) {
	svc, _, tenantRepo, _ := setupFAQRefundCleanupTask(t, 40)
	ctx := context.Background()

	require.NoError(t, tenantRepo.CreateTenant(ctx, &types.Tenant{ID: 1, StorageUsed: 1000}))
	require.NoError(t, svc.chunkRepo.CreateChunks(ctx, []*types.Chunk{
		{ID: "c1", TenantID: 1, KnowledgeBaseID: "kb", KnowledgeID: "knowledge",
			ChunkType: types.ChunkTypeText, Content: "q1", IsEnabled: true},
	}))
	require.NoError(t, svc.chunkRepo.DeleteChunk(ctx, 1, "c1"))

	task := indexDeletePayloadTask(t, types.IndexDeletePayload{
		TenantID: 1, KnowledgeBaseID: "kb", EmbeddingModelID: "model",
		KBType: types.KnowledgeTypeManual, ChunkIDs: []string{"c1"},
		OnlyIfDeleted:    true,
		RefundStorage:    true,
		EffectiveEngines: faqVectorEngineParams(),
	})
	require.NoError(t, svc.ProcessIndexDelete(ctx, task))
	tenant, err := tenantRepo.GetTenantByID(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, int64(1000), tenant.StorageUsed)
}

// A bulk path that refunds a document's bytes in bulk claims its chunk rows in
// the same transaction. Otherwise the durable worker that removed a chunk's
// vectors but died before refunding them hands the same bytes back after the
// bulk subtraction -- over-refunding the tenant, which is the failure direction
// this scheme exists to avoid.
func TestBulkSettlementClaimsRowsBeforePerChunkSettlement(t *testing.T) {
	ctx, chunkRepo, tenantRepo, knowledgeRepo, db := newFAQVectorSettlementFixture(t)

	bulk, err := chunkRepo.SettleBulkKnowledgeRefunds(ctx, 7, []string{"k1", "k2"})
	require.NoError(t, err)
	require.Equal(t, int64(700), bulk.Total, "the whole remaining ledger of both knowledges is paid")

	settlement, err := chunkRepo.SettleVectorRefunds(ctx, 7, map[string]int64{"dead": 100, "dead2": 50})
	require.NoError(t, err)
	require.Empty(t, settlement.ChunkIDs, "the bulk refund owns those bytes, so the worker pays nothing")

	var used int64
	require.NoError(t, db.Unscoped().Model(&types.Tenant{}).Where("id = ?", 7).
		Select("storage_used").Scan(&used).Error)
	require.Equal(t, int64(300), used, "the bulk settlement moved the meter exactly once")

	// A row of a knowledge the bulk refund never touched is still settled on
	// its own: the claim covered the rows that existed when the bulk refund ran.
	require.NoError(t, knowledgeRepo.CreateKnowledge(ctx, &types.Knowledge{
		ID: "k3", TenantID: 7, KnowledgeBaseID: "kb", StorageSize: 40,
	}))
	require.NoError(t, tenantRepo.AdjustStorageUsed(ctx, 7, 40))
	require.NoError(t, chunkRepo.CreateChunks(ctx, []*types.Chunk{
		{ID: "live3", TenantID: 7, KnowledgeBaseID: "kb", KnowledgeID: "k3",
			ChunkType: types.ChunkTypeFAQ, Content: "q", IsEnabled: true},
	}))
	require.NoError(t, chunkRepo.DeleteChunk(ctx, 7, "live3"))
	settlement, err = chunkRepo.SettleVectorRefunds(ctx, 7, map[string]int64{"live3": 40})
	require.NoError(t, err)
	require.Equal(t, []string{"live3"}, settlement.ChunkIDs)
	require.Equal(t, int64(40), settlement.Total, "the untouched knowledge still pays its own bytes")
}

// An old producer's payload (no RefundStorage) keeps the pre-fix behaviour: the
// vectors are removed and nothing is refunded, because nothing proves the chunk
// row still describes what those vectors held.
func TestProcessIndexDeleteSkipsRefundWithoutFlag(t *testing.T) {
	svc, engine, tenantRepo, _ := setupFAQRefundCleanupTask(t, 40)
	ctx := context.Background()

	require.NoError(t, tenantRepo.CreateTenant(ctx, &types.Tenant{ID: 1, StorageUsed: 1000}))
	require.NoError(t, svc.chunkRepo.CreateChunks(ctx, []*types.Chunk{
		{ID: "c1", TenantID: 1, KnowledgeBaseID: "kb", KnowledgeID: "knowledge",
			ChunkType: types.ChunkTypeFAQ, Content: "q1", IsEnabled: true},
	}))
	require.NoError(t, svc.chunkRepo.DeleteChunk(ctx, 1, "c1"))

	task := indexDeletePayloadTask(t, types.IndexDeletePayload{
		TenantID: 1, KnowledgeBaseID: "kb", EmbeddingModelID: "model",
		KBType: types.KnowledgeTypeFAQ, ChunkIDs: []string{"c1"},
		OnlyIfDeleted:    true,
		EffectiveEngines: faqVectorEngineParams(),
	})
	require.NoError(t, svc.ProcessIndexDelete(ctx, task))
	tenant, err := tenantRepo.GetTenantByID(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, int64(1000), tenant.StorageUsed, "a payload that does not ask for a refund gets none")
	require.Equal(t, [][]string{{"c1"}}, engine.batches, "the vectors are still removed")

	// The row stays unclaimed, so a later producer that does ask for the refund
	// can still settle it.
	settled, err := svc.chunkRepo.SettleVectorRefunds(ctx, 1, map[string]int64{"c1": 40})
	require.NoError(t, err)
	require.Equal(t, []string{"c1"}, settled.ChunkIDs)
}

// A transient failure to read the knowledge base must reach Asynq. The task
// already removed the vectors by then, so only a retry can still settle their
// refund; reporting success would leave the bytes billed forever.
func TestProcessIndexDeleteRetriesRefundWhenKBReadFails(t *testing.T) {
	svc, _, tenantRepo, knowledgeRepo := setupFAQRefundCleanupTask(t, 40)
	ctx := context.Background()

	require.NoError(t, tenantRepo.CreateTenant(ctx, &types.Tenant{ID: 1, StorageUsed: 1000}))
	require.NoError(t, knowledgeRepo.CreateKnowledge(ctx, &types.Knowledge{
		ID: "knowledge", TenantID: 1, KnowledgeBaseID: "kb", StorageSize: 1000,
	}))
	require.NoError(t, svc.chunkRepo.CreateChunks(ctx, []*types.Chunk{
		{ID: "c1", TenantID: 1, KnowledgeBaseID: "kb", KnowledgeID: "knowledge",
			ChunkType: types.ChunkTypeFAQ, Content: "q1", IsEnabled: true},
	}))
	require.NoError(t, svc.chunkRepo.DeleteChunk(ctx, 1, "c1"))

	task := indexDeletePayloadTask(t, types.IndexDeletePayload{
		TenantID: 1, KnowledgeBaseID: "kb", EmbeddingModelID: "model",
		KBType: types.KnowledgeTypeFAQ, ChunkIDs: []string{"c1"},
		OnlyIfDeleted:    true,
		RefundStorage:    true,
		EffectiveEngines: faqVectorEngineParams(),
	})

	svc.kbService = faqRefundKBService{err: errors.New("database unavailable")}
	err := svc.ProcessIndexDelete(ctx, task)
	require.ErrorContains(t, err, "database unavailable")
	require.NotErrorIs(t, err, asynq.SkipRetry)
	tenant, err := tenantRepo.GetTenantByID(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, int64(1000), tenant.StorageUsed, "a failed read leaves the refund unpaid")

	svc.kbService = faqRefundKBService{kb: &types.KnowledgeBase{
		ID: "kb", TenantID: 1, Type: types.KnowledgeBaseTypeFAQ, EmbeddingModelID: "model",
	}}
	require.NoError(t, svc.ProcessIndexDelete(ctx, task))
	tenant, err = tenantRepo.GetTenantByID(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, int64(960), tenant.StorageUsed, "the retry settles the refund once")
}

// A knowledge base that is really gone leaves nothing to size a refund against;
// the task completes instead of retrying a read that can never succeed.
func TestProcessIndexDeleteCompletesWhenKBIsGone(t *testing.T) {
	svc, _, tenantRepo, knowledgeRepo := setupFAQRefundCleanupTask(t, 40)
	ctx := context.Background()

	require.NoError(t, tenantRepo.CreateTenant(ctx, &types.Tenant{ID: 1, StorageUsed: 1000}))
	require.NoError(t, knowledgeRepo.CreateKnowledge(ctx, &types.Knowledge{
		ID: "knowledge", TenantID: 1, KnowledgeBaseID: "kb", StorageSize: 1000,
	}))
	require.NoError(t, svc.chunkRepo.CreateChunks(ctx, []*types.Chunk{
		{ID: "c1", TenantID: 1, KnowledgeBaseID: "kb", KnowledgeID: "knowledge",
			ChunkType: types.ChunkTypeFAQ, Content: "q1", IsEnabled: true},
	}))
	require.NoError(t, svc.chunkRepo.DeleteChunk(ctx, 1, "c1"))

	svc.kbService = faqRefundKBService{err: repository.ErrKnowledgeBaseNotFound}
	task := indexDeletePayloadTask(t, types.IndexDeletePayload{
		TenantID: 1, KnowledgeBaseID: "kb", EmbeddingModelID: "model",
		KBType: types.KnowledgeTypeFAQ, ChunkIDs: []string{"c1"},
		OnlyIfDeleted:    true,
		RefundStorage:    true,
		EffectiveEngines: faqVectorEngineParams(),
	})
	require.NoError(t, svc.ProcessIndexDelete(ctx, task))
	tenant, err := tenantRepo.GetTenantByID(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, int64(1000), tenant.StorageUsed)
}

// The refund needs both flags: sizing a refund from a chunk row is only correct
// once the worker restricted itself to already-deleted rows. A payload that asks
// for the refund without that restriction gets the vectors removed but pays
// nothing.
func TestProcessIndexDeleteSkipsRefundWithoutOnlyIfDeleted(t *testing.T) {
	svc, engine, tenantRepo, _ := setupFAQRefundCleanupTask(t, 40)
	ctx := context.Background()

	require.NoError(t, tenantRepo.CreateTenant(ctx, &types.Tenant{ID: 1, StorageUsed: 1000}))
	require.NoError(t, svc.chunkRepo.CreateChunks(ctx, []*types.Chunk{
		{ID: "c1", TenantID: 1, KnowledgeBaseID: "kb", KnowledgeID: "knowledge",
			ChunkType: types.ChunkTypeFAQ, Content: "q1", IsEnabled: true},
	}))
	require.NoError(t, svc.chunkRepo.DeleteChunk(ctx, 1, "c1"))

	task := indexDeletePayloadTask(t, types.IndexDeletePayload{
		TenantID: 1, KnowledgeBaseID: "kb", EmbeddingModelID: "model",
		KBType: types.KnowledgeTypeFAQ, ChunkIDs: []string{"c1"},
		RefundStorage:    true,
		EffectiveEngines: faqVectorEngineParams(),
	})
	require.NoError(t, svc.ProcessIndexDelete(ctx, task))
	tenant, err := tenantRepo.GetTenantByID(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, int64(1000), tenant.StorageUsed, "an unrestricted payload proves nothing about the row's vectors")
	require.Equal(t, [][]string{{"c1"}}, engine.batches, "the vectors are still removed")
}

// The bulk refund storms its chunk rows, so a later per-chunk settlement of the
// same rows pays nothing *and* leaves the rows claimed: the marker, not the
// zeroed ledger, is what proves the bytes were paid by the bulk transaction.
func TestBulkRefundSettlementStampsTheClaimedRows(t *testing.T) {
	ctx, chunkRepo, _, _, db := newFAQVectorSettlementFixture(t)

	_, err := chunkRepo.SettleBulkKnowledgeRefunds(ctx, 7, []string{"k1"})
	require.NoError(t, err)

	var stamped int64
	require.NoError(t, db.Unscoped().Model(&types.Chunk{}).
		Where("tenant_id = ? AND knowledge_id = ? AND vector_refunded_at IS NOT NULL", 7, "k1").
		Count(&stamped).Error)
	require.Equal(t, int64(1), stamped, "the knowledge's soft-deleted row is claimed in the bulk transaction")
	var others int64
	require.NoError(t, db.Unscoped().Model(&types.Chunk{}).
		Where("tenant_id = ? AND knowledge_id = ? AND vector_refunded_at IS NOT NULL", 7, "k2").
		Count(&others).Error)
	require.Zero(t, others, "rows outside the named knowledge are not claimed")
}
