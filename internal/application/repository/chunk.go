package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/common"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var ErrChunkRevisionConflict = errors.New("chunk revision conflict")

// ErrChunkNotFound is returned when a chunk lookup finds no row. A typed
// sentinel (matching the ErrXNotFound convention used by the other repos)
// so callers can errors.Is it safely through wrapping — replacing the
// previous bare errors.New("chunk not found") that forced fragile
// string-equality matching in the service layer.
var ErrChunkNotFound = errors.New("chunk not found")

// chunkRepository implements the ChunkRepository interface
type chunkRepository struct {
	db *gorm.DB
}

// NewChunkRepository creates a new chunk repository
func NewChunkRepository(db *gorm.DB) interfaces.ChunkRepository {
	return &chunkRepository{db: db}
}

// createChunksBatchSize is the number of rows per INSERT statement. Chunk rows
// carry long text columns, so the batch is kept well below the bind-parameter
// limits of the supported drivers while still amortizing round trips.
const createChunksBatchSize = 500

// updateChunksBatchSize bounds the rows per batch UPDATE so the bind-parameter
// count (6 per row) stays far below the PostgreSQL limit of 65535.
const updateChunksBatchSize = 1000

// updateByIDsBatchSize bounds the IN list for UPDATE ... WHERE id IN (...).
const updateByIDsBatchSize = 5000

// CreateChunks creates multiple chunks in batches inside a single transaction.
//
// chunkFlagsForInsert resolves the flags value the insert must carry explicitly.
//
// The column is NOT NULL DEFAULT 1, but GORM writes NULL for a nil pointer
// field instead of omitting the column, so the insert has to always bind a
// value. Non-FAQ chunks therefore fall back to the same default the schema
// would have applied; FAQ chunks keep an explicit zero, which is how
// is_recommended=false is persisted.
func chunkFlagsForInsert(chunk *types.Chunk) types.ChunkFlags {
	if chunk == nil {
		return types.ChunkFlagRecommended
	}
	if chunk.ChunkType != types.ChunkTypeFAQ && chunk.Flags == 0 {
		return types.ChunkFlagRecommended
	}
	return chunk.Flags
}

// SourceContent is intentionally left empty on create. It records the parser
// output only once a user edits the chunk (see chunkService.UpdateDocumentChunk,
// which backfills it from Content on the first edit). Writing a copy of Content
// for every chunk doubled the insert volume and the TOAST footprint for no
// benefit.
func (r *chunkRepository) CreateChunks(ctx context.Context, chunks []*types.Chunk) error {
	if len(chunks) == 0 {
		return nil
	}
	for _, chunk := range chunks {
		chunk.Content = common.CleanInvalidUTF8(chunk.Content)
		chunk.ContextHeader = common.CleanInvalidUTF8(chunk.ContextHeader)
		if chunk.SourceContent != "" {
			chunk.SourceContent = common.CleanInvalidUTF8(chunk.SourceContent)
		}
		if chunk.IndexStatus == "" {
			chunk.IndexStatus = "ready"
		}
	}

	// GORM substitutes default:true / default:1 for zero bool/int values even
	// with Select("*"), and it writes NULL for a nil pointer field rather than
	// omitting the column — which bypasses a NOT NULL DEFAULT and fails the
	// insert outright. Both shadowed fields are therefore always non-nil:
	// IsEnabled carries the real value, and Flags carries the DB default
	// (recommended) unless the chunk is FAQ-typed or already carries flags,
	// where an explicit zero has to be persisted as "not recommended".
	type chunkInsert struct {
		*types.Chunk
		IsEnabled *bool
		Flags     *types.ChunkFlags
	}
	rows := make([]chunkInsert, len(chunks))
	for i, chunk := range chunks {
		chunk.Flags = chunkFlagsForInsert(chunk)
		rows[i] = chunkInsert{Chunk: chunk, IsEnabled: &chunk.IsEnabled, Flags: &chunk.Flags}
	}

	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// SQLite doesn't support autoIncrement on non-PK columns, so SeqIDs are
		// pre-assigned from MAX(seq_id). Doing it inside the write transaction
		// keeps the read and the insert on the same connection.
		// PostgreSQL uses a DB sequence — skip to avoid duplicate key races.
		if tx.Name() == "sqlite" {
			if err := types.AssignChunkSeqIDs(tx, chunks); err != nil {
				return fmt.Errorf("failed to assign chunk seq_ids: %w", err)
			}
		}

		// SeqID=0 is skipped by GORM automatically (autoIncrement tag).
		return tx.Table("chunks").Select("*").CreateInBatches(rows, createChunksBatchSize).Error
	})
}

// GetChunkByID retrieves a chunk by its ID and tenant ID
func (r *chunkRepository) GetChunkByID(ctx context.Context, tenantID uint64, id string) (*types.Chunk, error) {
	var chunk types.Chunk
	if err := r.db.WithContext(ctx).Where("tenant_id = ? AND id = ?", tenantID, id).First(&chunk).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrChunkNotFound
		}
		return nil, err
	}
	return &chunk, nil
}

// GetChunkByIDOnly retrieves a chunk by ID without tenant filter (for permission resolution).
func (r *chunkRepository) GetChunkByIDOnly(ctx context.Context, id string) (*types.Chunk, error) {
	var chunk types.Chunk
	if err := r.db.WithContext(ctx).Where("id = ?", id).First(&chunk).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrChunkNotFound
		}
		return nil, err
	}
	return &chunk, nil
}

// GetChunkBySeqID retrieves a chunk by its seq_id and tenant ID
func (r *chunkRepository) GetChunkBySeqID(ctx context.Context, tenantID uint64, seqID int64) (*types.Chunk, error) {
	var chunk types.Chunk
	if err := r.db.WithContext(ctx).Where("tenant_id = ? AND seq_id = ?", tenantID, seqID).First(&chunk).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrChunkNotFound
		}
		return nil, err
	}
	return &chunk, nil
}

// ListChunksByID retrieves multiple chunks by their IDs
func (r *chunkRepository) ListChunksByID(
	ctx context.Context, tenantID uint64, ids []string,
) ([]*types.Chunk, error) {
	var chunks []*types.Chunk
	if err := r.db.WithContext(ctx).
		Where("tenant_id = ? AND id IN ?", tenantID, ids).
		Find(&chunks).Error; err != nil {
		return nil, err
	}
	return chunks, nil
}

// ListChunksByIDOnly retrieves multiple chunks by their IDs without tenant filter (for shared KB resolution).
func (r *chunkRepository) ListChunksByIDOnly(ctx context.Context, ids []string) ([]*types.Chunk, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var chunks []*types.Chunk
	if err := r.db.WithContext(ctx).Where("id IN ?", ids).Find(&chunks).Error; err != nil {
		return nil, err
	}
	return chunks, nil
}

// ListChunkEvidenceByIDOnly validates graph references without loading content.
// Find retains Chunk's default soft-delete scope; the caller checks KB access.
func (r *chunkRepository) ListChunkEvidenceByIDOnly(ctx context.Context, ids []string) ([]*types.Chunk, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var chunks []*types.Chunk
	if err := r.db.WithContext(ctx).
		Select("id, knowledge_base_id, knowledge_id, is_enabled").
		Where("id IN ?", ids).Find(&chunks).Error; err != nil {
		return nil, err
	}
	return chunks, nil
}

// ListChunksBySeqID retrieves multiple chunks by their seq_ids
func (r *chunkRepository) ListChunksBySeqID(
	ctx context.Context, tenantID uint64, seqIDs []int64,
) ([]*types.Chunk, error) {
	if len(seqIDs) == 0 {
		return []*types.Chunk{}, nil
	}
	var chunks []*types.Chunk
	if err := r.db.WithContext(ctx).
		Where("tenant_id = ? AND seq_id IN ?", tenantID, seqIDs).
		Find(&chunks).Error; err != nil {
		return nil, err
	}
	return chunks, nil
}

// ListChunksByKnowledgeID lists all chunks for a knowledge ID
func (r *chunkRepository) ListChunksByKnowledgeID(
	ctx context.Context, tenantID uint64, knowledgeID string,
) ([]*types.Chunk, error) {
	var chunks []*types.Chunk
	if err := r.db.WithContext(ctx).
		Where("tenant_id = ? AND knowledge_id = ? and chunk_type = ?", tenantID, knowledgeID, "text").
		Order("chunk_index ASC").
		Find(&chunks).Error; err != nil {
		return nil, err
	}
	return chunks, nil
}

// ListChunksByKnowledgeIDAndTypes lists a knowledge's chunks restricted to the
// given chunk types. ListChunksByKnowledgeID is text-only by design, so callers
// that also need summary / parent_text / image chunks come through here rather
// than widening that query underneath its existing callers.
func (r *chunkRepository) ListChunksByKnowledgeIDAndTypes(
	ctx context.Context, tenantID uint64, knowledgeID string, chunkTypes []types.ChunkType,
) ([]*types.Chunk, error) {
	if len(chunkTypes) == 0 {
		return nil, nil
	}
	var chunks []*types.Chunk
	if err := r.db.WithContext(ctx).
		Where("tenant_id = ? AND knowledge_id = ? AND chunk_type IN ?", tenantID, knowledgeID, chunkTypes).
		Order("chunk_index ASC").
		Find(&chunks).Error; err != nil {
		return nil, err
	}
	return chunks, nil
}

// ListPagedChunksByKnowledgeID lists chunks for a knowledge ID with pagination
func (r *chunkRepository) ListPagedChunksByKnowledgeID(
	ctx context.Context,
	tenantID uint64,
	knowledgeID string,
	page *types.Pagination,
	chunkType []types.ChunkType,
	tagIDs []string,
	keyword string,
	searchField string,
	sortOrder string,
	knowledgeType string,
	isEnabled *bool,
) ([]*types.Chunk, int64, error) {
	var chunks []*types.Chunk
	var total int64
	keyword = strings.TrimSpace(keyword)

	baseFilter := func(db *gorm.DB) *gorm.DB {
		db = db.Where("tenant_id = ? AND knowledge_id = ? AND chunk_type IN (?) AND status in (?)",
			tenantID, knowledgeID, chunkType, []int{int(types.ChunkStatusIndexed), int(types.ChunkStatusDefault)})
		if len(tagIDs) > 0 {
			db = db.Where("tag_id IN ?", tagIDs)
		}
		if isEnabled != nil {
			db = db.Where("is_enabled = ?", *isEnabled)
		}
		if keyword != "" {
			like := "%" + escapeLikeKeyword(keyword) + "%"

			// Document type: search content only
			if knowledgeType != types.KnowledgeTypeFAQ {
				db = db.Where("content LIKE ? ESCAPE ?", like, likeEscapeChar)
				return db
			}

			// FAQ type: search based on searchField
			// 根据数据库类型使用不同的 JSON 查询语法
			isPostgres := db.Dialector.Name() == "postgres"

			switch searchField {
			case "standard_question":
				// Search only in standard_question field of metadata
				if isPostgres {
					db = db.Where("metadata->>'standard_question' ILIKE ? ESCAPE ?", like, likeEscapeChar)
				} else {
					// MySQL: metadata->>'$.standard_question' (MySQL 5.7.13+)
					// 也可以用 JSON_UNQUOTE(JSON_EXTRACT(metadata, '$.standard_question'))
					db = db.Where("metadata->>'$.standard_question' LIKE ? ESCAPE ?", like, likeEscapeChar)
				}
			case "similar_questions":
				// Search in similar_questions array of metadata
				if isPostgres {
					db = db.Where("(metadata->'similar_questions')::text ILIKE ? ESCAPE ?", like, likeEscapeChar)
				} else {
					db = db.Where("JSON_EXTRACT(metadata, '$.similar_questions') LIKE ? ESCAPE ?",
						like, likeEscapeChar)
				}
			case "answers":
				// Search in answers array of metadata
				if isPostgres {
					db = db.Where("(metadata->'answers')::text ILIKE ? ESCAPE ?", like, likeEscapeChar)
				} else {
					db = db.Where("JSON_EXTRACT(metadata, '$.answers') LIKE ? ESCAPE ?", like, likeEscapeChar)
				}
			default:
				// Search in all fields (content and metadata)
				if isPostgres {
					db = db.Where("(content ILIKE ? ESCAPE ? OR metadata::text ILIKE ? ESCAPE ?)",
						like, likeEscapeChar, like, likeEscapeChar)
				} else {
					db = db.Where("(content LIKE ? ESCAPE ? OR CAST(metadata AS CHAR) LIKE ? ESCAPE ?)",
						like, likeEscapeChar, like, likeEscapeChar)
				}
			}
		}
		return db
	}

	query := baseFilter(r.db.WithContext(ctx).Model(&types.Chunk{}))

	// First query the total count
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, err
	}

	// Then query the paginated data
	dataQuery := baseFilter(r.db.WithContext(ctx))

	// Determine sort order based on knowledge type
	var orderClause string
	if knowledgeType == types.KnowledgeTypeFAQ {
		// FAQ: sort by updated_at, then ID to keep pagination stable when
		// bulk imports give multiple entries the same timestamp.
		orderClause = "updated_at DESC, id DESC"
		if sortOrder == "asc" {
			orderClause = "updated_at ASC, id ASC"
		}
	} else {
		// Document: sort by chunk_index, then ID. FAQ entries read through this
		// branch all have chunk_index 0, so without the ID their pages can
		// repeat and omit entries.
		orderClause = "chunk_index ASC, id ASC"
		if sortOrder == "desc" {
			orderClause = "chunk_index DESC, id DESC"
		}
	}

	if err := dataQuery.
		Order(orderClause).
		Offset(page.Offset()).
		Limit(page.Limit()).
		Find(&chunks).Error; err != nil {
		return nil, 0, err
	}

	return chunks, total, nil
}

func (r *chunkRepository) ListChunkByParentID(
	ctx context.Context,
	tenantID uint64,
	parentID string,
) ([]*types.Chunk, error) {
	var chunks []*types.Chunk
	if err := r.db.WithContext(ctx).
		Where("tenant_id = ? AND parent_chunk_id = ?", tenantID, parentID).
		Find(&chunks).Error; err != nil {
		return nil, err
	}
	return chunks, nil
}

// ListChunkNeighbors implements interfaces.ChunkRepository.
func (r *chunkRepository) ListChunkNeighbors(
	ctx context.Context,
	tenantID uint64,
	knowledgeID string,
	chunkIndex int,
	before int,
	after int,
	chunkTypes []types.ChunkType,
) ([]*types.Chunk, error) {
	base := func() *gorm.DB {
		return r.db.WithContext(ctx).
			Where("tenant_id = ? AND knowledge_id = ? AND chunk_type IN (?) AND status in (?) AND is_enabled = ?",
				tenantID, knowledgeID, chunkTypes,
				[]int{int(types.ChunkStatusIndexed), int(types.ChunkStatusDefault)}, true)
	}
	var preceding, following []*types.Chunk
	if before > 0 {
		if err := base().Where("chunk_index < ?", chunkIndex).
			Order("chunk_index DESC").Limit(before).Find(&preceding).Error; err != nil {
			return nil, err
		}
	}
	if after > 0 {
		if err := base().Where("chunk_index > ?", chunkIndex).
			Order("chunk_index ASC").Limit(after).Find(&following).Error; err != nil {
			return nil, err
		}
	}
	out := make([]*types.Chunk, 0, len(preceding)+len(following))
	for i := len(preceding) - 1; i >= 0; i-- {
		out = append(out, preceding[i])
	}
	return append(out, following...), nil
}

func (r *chunkRepository) ListChunksByParentIDs(
	ctx context.Context,
	tenantID uint64,
	parentIDs []string,
) ([]*types.Chunk, error) {
	if len(parentIDs) == 0 {
		return nil, nil
	}
	var chunks []*types.Chunk
	if err := r.db.WithContext(ctx).
		Where("tenant_id = ? AND parent_chunk_id IN ?", tenantID, parentIDs).
		Find(&chunks).Error; err != nil {
		return nil, err
	}
	return chunks, nil
}

// ListChunksByParentIDsOnly retrieves chunks by parent IDs without tenant
// filter, for expansions whose parent IDs come from org-shared KB retrieval
// results owned by another workspace (#3342).
func (r *chunkRepository) ListChunksByParentIDsOnly(
	ctx context.Context, parentIDs []string,
) ([]*types.Chunk, error) {
	if len(parentIDs) == 0 {
		return nil, nil
	}
	var chunks []*types.Chunk
	if err := r.db.WithContext(ctx).
		Where("parent_chunk_id IN ?", parentIDs).
		Find(&chunks).Error; err != nil {
		return nil, err
	}
	return chunks, nil
}

// UpdateChunk updates a chunk using GORM Save, which updates ALL fields
// except SeqID (auto-increment, must not be overwritten).
// Make sure the chunk object is complete (e.g., fetched from DB) before calling this method.
func (r *chunkRepository) UpdateChunk(ctx context.Context, chunk *types.Chunk) error {
	return r.db.WithContext(ctx).Omit("SeqID", "DeletedAt", "VectorRefundedAt").Save(chunk).Error
}

func (r *chunkRepository) CreateChunkRevision(ctx context.Context, revision *types.ChunkRevision) error {
	return r.db.WithContext(ctx).Create(revision).Error
}

func (r *chunkRepository) SaveChunkRevision(
	ctx context.Context, chunk *types.Chunk, revision *types.ChunkRevision, expectedRevision int,
) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		imageText := chunk.ChunkType == types.ChunkTypeImageOCR || chunk.ChunkType == types.ChunkTypeImageCaption
		if imageText {
			if err := syncEditedImageCopies(tx, chunk, expectedRevision); err != nil {
				return err
			}
		}
		fields := map[string]interface{}{
			"content":          common.CleanInvalidUTF8(chunk.Content),
			"source_content":   common.CleanInvalidUTF8(chunk.SourceContent),
			"source_locators":  chunk.SourceLocators,
			"content_revision": chunk.ContentRevision,
			"is_enabled":       chunk.IsEnabled,
			"metadata":         chunk.Metadata,
			"index_status":     chunk.IndexStatus,
			"last_editor_id":   chunk.LastEditorID,
			"updated_at":       chunk.UpdatedAt,
		}
		if imageText {
			fields["image_info"] = chunk.ImageInfo
			fields["content_hash"] = chunk.ContentHash
		}
		result := tx.Model(&types.Chunk{}).
			Where("id = ? AND tenant_id = ? AND content_revision = ?", chunk.ID, chunk.TenantID, expectedRevision).
			Updates(fields)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrChunkRevisionConflict
		}
		return tx.Create(revision).Error
	})
}

func (r *chunkRepository) ListChunkRevisions(
	ctx context.Context, tenantID uint64, chunkID string,
) ([]*types.ChunkRevision, error) {
	var revisions []*types.ChunkRevision
	err := r.db.WithContext(ctx).
		Where("tenant_id = ? AND chunk_id = ?", tenantID, chunkID).
		Order("revision DESC").Find(&revisions).Error
	return revisions, err
}

func (r *chunkRepository) GetChunkRevision(
	ctx context.Context, tenantID uint64, chunkID string, revision int,
) (*types.ChunkRevision, error) {
	var item types.ChunkRevision
	err := r.db.WithContext(ctx).
		Where("tenant_id = ? AND chunk_id = ? AND revision = ?", tenantID, chunkID, revision).
		First(&item).Error
	return &item, err
}

// SaveChunks persists full chunk objects in a single transaction using GORM Save (UPDATE).
func (r *chunkRepository) SaveChunks(ctx context.Context, chunks []*types.Chunk) error {
	if len(chunks) == 0 {
		return nil
	}
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for _, chunk := range chunks {
			if err := tx.Omit("SeqID", "DeletedAt", "VectorRefundedAt").Save(chunk).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// UpdateChunks updates chunks in batch using raw SQL for efficiency.
// Uses raw SQL to bypass GORM's default value handling for boolean fields.
//
// IMPORTANT: This method only updates the following fields:
//   - content
//   - is_enabled
//   - tag_id
//   - flags
//   - status
//   - updated_at
//
// Fields NOT updated by this method (will retain their original values):
//   - metadata
//   - content_hash
//   - embedding-related fields
//   - other fields not listed above
//
// If you need to update metadata or content_hash, use UpdateChunk (single) instead.
//
// On PostgreSQL the rows are joined against a VALUES list, so the statement
// costs O(N) instead of the O(N²) of a CASE-per-column chain. Other dialects
// run one small UPDATE per row inside a single transaction, which is also
// O(N) and keeps the statement well within their bind-parameter limits.
func (r *chunkRepository) UpdateChunks(ctx context.Context, chunks []*types.Chunk) error {
	if len(chunks) == 0 {
		return nil
	}

	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for start := 0; start < len(chunks); start += updateChunksBatchSize {
			end := start + updateChunksBatchSize
			if end > len(chunks) {
				end = len(chunks)
			}
			batch := chunks[start:end]

			var err error
			if tx.Name() == "postgres" {
				err = updateChunksPostgres(tx, batch)
			} else {
				err = updateChunksRowByRow(tx, batch)
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
}

// updateChunksPostgres issues a single UPDATE ... FROM (VALUES ...) statement.
// Every value is cast explicitly so PostgreSQL can type the VALUES columns
// without inspecting the bind parameters.
func updateChunksPostgres(tx *gorm.DB, chunks []*types.Chunk) error {
	rows := make([]string, 0, len(chunks))
	args := make([]interface{}, 0, len(chunks)*6)
	for _, chunk := range chunks {
		rows = append(rows, "(?::varchar, ?::text, ?::boolean, ?::varchar, ?::integer, ?::integer)")
		args = append(args,
			chunk.ID,
			common.CleanInvalidUTF8(chunk.Content),
			chunk.IsEnabled,
			chunk.TagID,
			int(chunk.Flags),
			chunk.Status,
		)
	}

	sql := fmt.Sprintf(`
		UPDATE chunks AS c SET
			content = v.content,
			is_enabled = v.is_enabled,
			tag_id = v.tag_id,
			flags = v.flags,
			status = v.status,
			updated_at = NOW()
		FROM (VALUES %s) AS v(id, content, is_enabled, tag_id, flags, status)
		WHERE c.id = v.id
	`, strings.Join(rows, ",\n"))

	return tx.Exec(sql, args...).Error
}

// updateChunksRowByRow updates each chunk with its own statement. GORM sets
// updated_at automatically for map-based Updates, which also sidesteps the
// NOW() vs datetime('now') dialect difference.
func updateChunksRowByRow(tx *gorm.DB, chunks []*types.Chunk) error {
	for _, chunk := range chunks {
		err := tx.Unscoped().Model(&types.Chunk{}).
			Where("id = ?", chunk.ID).
			Updates(map[string]interface{}{
				"content":    common.CleanInvalidUTF8(chunk.Content),
				"is_enabled": chunk.IsEnabled,
				"tag_id":     chunk.TagID,
				"flags":      int(chunk.Flags),
				"status":     chunk.Status,
			}).Error
		if err != nil {
			return err
		}
	}
	return nil
}

// UpdateChunkFieldsByIDs sets the same column values on every listed chunk
// with one UPDATE per batch of IDs. Use it for uniform state transitions
// (for example flipping status after indexing) instead of UpdateChunks, which
// has to ship every row's content back to the database.
//
// fields maps column names to values. updated_at is set automatically.
func (r *chunkRepository) UpdateChunkFieldsByIDs(
	ctx context.Context, tenantID uint64, ids []string, fields map[string]interface{},
) error {
	if len(ids) == 0 || len(fields) == 0 {
		return nil
	}
	updates := make(map[string]interface{}, len(fields)+1)
	for column, value := range fields {
		updates[column] = value
	}
	if _, ok := updates["updated_at"]; !ok {
		updates["updated_at"] = time.Now()
	}

	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for start := 0; start < len(ids); start += updateByIDsBatchSize {
			end := start + updateByIDsBatchSize
			if end > len(ids) {
				end = len(ids)
			}
			err := tx.Model(&types.Chunk{}).
				Where("tenant_id = ? AND id IN ?", tenantID, ids[start:end]).
				Updates(updates).Error
			if err != nil {
				return err
			}
		}
		return nil
	})
}

// DeleteChunk deletes a chunk by its ID
func (r *chunkRepository) DeleteChunk(ctx context.Context, tenantID uint64, id string) error {
	return r.db.WithContext(ctx).Where("tenant_id = ? AND id = ?", tenantID, id).Delete(&types.Chunk{}).Error
}

// UnchangedChunks returns the planned chunks whose rows still hold the same
// identity the plan selected them by (seq id, content hash, tag, enabled and
// recommended flags, answer strategy). A replace-mode import plans its
// deletions from a snapshot taken before it re-checks ownership, so between the
// two a concurrent writer can rewrite a row the plan had picked; deleting that
// row would discard the newer content. The comparison is on the identity the
// plan selected the row by, which is exactly what makes it a valid target.
func (r *chunkRepository) UnchangedChunks(
	ctx context.Context, tenantID uint64, chunks []*types.Chunk,
) ([]*types.Chunk, error) {
	if len(chunks) == 0 {
		return nil, nil
	}
	// One IN list would put every id into a single statement's bind parameters;
	// the FAQ import cap is configurable, so the list's size is not bounded by
	// anything this repository controls.
	unchanged := make([]*types.Chunk, 0, len(chunks))
	for i := 0; i < len(chunks); i += chunkFenceBatchSize {
		end := i + chunkFenceBatchSize
		if end > len(chunks) {
			end = len(chunks)
		}
		batch := chunks[i:end]
		ids := make([]string, 0, len(batch))
		for _, c := range batch {
			ids = append(ids, c.ID)
		}
		var rows []*types.Chunk
		if err := r.db.WithContext(ctx).
			Select("id, seq_id, COALESCE(content_hash, '') AS content_hash, COALESCE(tag_id, '') AS tag_id, "+
				"COALESCE(is_enabled, false) AS is_enabled, COALESCE(flags, 0) AS flags, metadata").
			Where("tenant_id = ? AND id IN ?", tenantID, ids).
			Find(&rows).Error; err != nil {
			return nil, err
		}
		current := make(map[string]*types.Chunk, len(rows))
		for _, row := range rows {
			current[row.ID] = row
		}
		for _, planned := range batch {
			row := current[planned.ID]
			if !sameChunkIdentity(row, planned) {
				continue
			}
			unchanged = append(unchanged, planned)
		}
	}
	return unchanged, nil
}

// chunkFenceBatchSize bounds how many ids one fence statement carries.
const chunkFenceBatchSize = 200

// sameChunkIdentity reports whether a re-read row still carries everything the
// plan selected it by. Content hash covers the question and answers only, so a
// concurrent edit that changes nothing but the tag, the enabled flag or the
// recommended flag leaves it identical -- and that edit is exactly what a
// replace import must not discard. The answer strategy lives in the metadata
// JSON, outside the hash, and a replace plan inherits it for entries that omit
// it: a row whose strategy moved must be left alone too, or the plan's stale
// copy replaces the edit. A nil row (the id vanished) is never a match.
func sameChunkIdentity(row, planned *types.Chunk) bool {
	if row == nil || planned == nil {
		return false
	}
	return row.SeqID == planned.SeqID &&
		row.ContentHash == planned.ContentHash &&
		row.TagID == planned.TagID &&
		row.IsEnabled == planned.IsEnabled &&
		row.Flags == planned.Flags &&
		chunkAnswerStrategy(row) == chunkAnswerStrategy(planned)
}

// chunkAnswerStrategy reads the strategy a row carries, with an absent field or
// absent metadata reading as the empty string -- which is how a plan taken
// before the field existed reads it.
func chunkAnswerStrategy(chunk *types.Chunk) string {
	if chunk == nil {
		return ""
	}
	meta, err := chunk.FAQMetadata()
	if err != nil || meta == nil {
		return ""
	}
	return string(meta.AnswerStrategy)
}

// answerStrategySQL returns the dialect expression for the strategy a row's
// metadata carries. It must agree with chunkAnswerStrategy: NULL metadata and a
// missing field both read as the empty string.
func (r *chunkRepository) answerStrategySQL() string {
	switch r.db.Dialector.Name() {
	case "postgres":
		return "COALESCE(metadata->>'answer_strategy', '')"
	case "mysql":
		return "COALESCE(JSON_UNQUOTE(JSON_EXTRACT(metadata, '$.answer_strategy')), '')"
	default: // sqlite
		return "COALESCE(json_extract(metadata, '$.answer_strategy'), '')"
	}
}

// DeleteChunksIfUnchanged deletes each chunk only while its row still carries
// the planned identity (see sameChunkIdentity), and returns the ids it left
// soft-deleted. Rows a concurrent write changed since the plan are left
// untouched and are not in the result.
//
// Each batch runs as one transaction: it selects the still-live ids under the
// same identity predicate, deletes exactly those ids, and commits. On Postgres
// and MySQL the select takes row locks, so the identity cannot move between the
// select and the delete. The result is therefore exactly the rows this batch
// deleted -- a row another writer soft-deleted before the select is not live
// and is never reported, and a read-back failure rolls the batch back instead
// of losing ids the caller needs to delete vectors for. Earlier committed
// batches stay in the result alongside the error.
func (r *chunkRepository) DeleteChunksIfUnchanged(
	ctx context.Context, tenantID uint64, chunks []*types.Chunk,
) ([]string, error) {
	if len(chunks) == 0 {
		return nil, nil
	}
	deleted := make([]string, 0, len(chunks))
	for i := 0; i < len(chunks); i += chunkFenceBatchSize {
		end := i + chunkFenceBatchSize
		if end > len(chunks) {
			end = len(chunks)
		}
		batch := chunks[i:end]
		var conds []string
		var args []interface{}
		strategySQL := r.answerStrategySQL()
		for _, c := range batch {
			// COALESCE: a row whose seq id was never assigned (lite/SQLite, no
			// sequence) holds NULL, which `= 0` would not match even though the
			// planned chunk reads back as 0. The same holds for the columns of
			// an FAQ row written before they existed. The tag, enabled, flags
			// and strategy predicates are what plugin edits touch without moving
			// the content hash; the re-read above and this statement must agree
			// on the identity.
			conds = append(conds, "(id = ? AND COALESCE(seq_id, 0) = ? AND COALESCE(content_hash, '') = ?"+
				" AND COALESCE(tag_id, '') = ? AND COALESCE(is_enabled, false) = ? AND COALESCE(flags, 0) = ?"+
				" AND "+strategySQL+" = ?)")
			args = append(args, c.ID, c.SeqID, c.ContentHash, c.TagID, c.IsEnabled, int(c.Flags),
				chunkAnswerStrategy(c))
		}
		var batchDeleted []string
		txErr := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			// The model's soft-delete scope adds deleted_at IS NULL, so only
			// rows still in the world are selected.
			selectQuery := tx.Model(&types.Chunk{}).
				Where("tenant_id = ?", tenantID).
				Where(strings.Join(conds, " OR "), args...)
			// SQLite has no row-level locking; its transaction already holds
			// the write lock by the time the delete runs.
			if tx.Dialector.Name() != "sqlite" {
				selectQuery = selectQuery.Clauses(clause.Locking{Strength: "UPDATE"})
			}
			var ids []string
			if err := selectQuery.Pluck("id", &ids).Error; err != nil {
				return err
			}
			if len(ids) == 0 {
				return nil
			}
			res := tx.Where("tenant_id = ? AND id IN ?", tenantID, ids).Delete(&types.Chunk{})
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected == 0 {
				return nil
			}
			// With row locks the delete reached every selected id. Without them
			// (SQLite) a row can vanish between the select and the delete, and
			// nothing in the row can prove whether this statement or another
			// writer removed it. Reporting none of the batch keeps ids another
			// writer already claimed out of the caller's refund; the vectors of
			// any row this statement did reach are covered by the flagged
			// index-delete task the caller queues before deleting.
			if int(res.RowsAffected) < len(ids) {
				return nil
			}
			batchDeleted = ids
			return nil
		})
		if txErr != nil {
			return deleted, txErr
		}
		deleted = append(deleted, batchDeleted...)
	}
	return deleted, nil
}

// SettleVectorRefunds pays a deleted chunk's vector bytes back to the storage
// ledgers exactly once. Each batch runs one transaction that selects this
// tenant's soft-deleted and still-unrefunded rows under a row lock (where the
// dialect has one), stamps vector_refunded_at on exactly those ids, subtracts
// their total from tenants.storage_used and each knowledge's share from
// knowledges.storage_size, and commits. Doing all four in one transaction is
// what makes the marker meaningful: a refund that failed after the claim would
// otherwise leave a row marked but never paid back, and the next refund path --
// which cannot claim it again -- would then be unable to fix that.
//
// A batch whose rows changed between the select and the stamp refunds nothing
// for that batch (SQLite has no row locks, so this is the only way to keep ids
// another writer settled out of this caller's hands); the bytes stay billed,
// which errs the same way every other refund failure in this subsystem does.
// Both ledger columns clamp at zero, matching AdjustStorageUsed.
// errVectorRefundRollback aborts one settlement batch's transaction after it
// has already stamped the marker, so a batch that ends up paying nothing also
// claims nothing. Returning nil here would commit the stamp and lose those
// bytes for good: the marker means "refunded", and no later refund path can
// claim a row it already carries. The outer loop treats it as "this batch
// settled nothing" and moves on without reporting an error.
var errVectorRefundRollback = errors.New("chunk repository: vector refund batch rolled back")

func (r *chunkRepository) SettleVectorRefunds(
	ctx context.Context, tenantID uint64, sizes map[string]int64,
) (*types.VectorRefundSettlement, error) {
	settlement := &types.VectorRefundSettlement{PerKnowledge: map[string]int64{}}
	if len(sizes) == 0 {
		return settlement, nil
	}
	ids := make([]string, 0, len(sizes))
	for id := range sizes {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for i := 0; i < len(ids); i += chunkFenceBatchSize {
		end := i + chunkFenceBatchSize
		if end > len(ids) {
			end = len(ids)
		}
		batch := ids[i:end]
		batchSizes := make(map[string]int64, len(batch))
		for _, id := range batch {
			batchSizes[id] = sizes[id]
		}
		// Merged only after the transaction commits: a closure-local append
		// would report rows whose commit failed, and a caller that mirrored
		// those bytes into its own copies would then differ from the stored
		// ledgers it just refused to move.
		var batchSettled *types.VectorRefundSettlement
		txErr := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			selectQuery := tx.Unscoped().
				Where("tenant_id = ? AND id IN ? AND deleted_at IS NOT NULL AND vector_refunded_at IS NULL",
					tenantID, batch)
			if tx.Dialector.Name() != "sqlite" {
				selectQuery = selectQuery.Clauses(clause.Locking{Strength: "UPDATE"})
			}
			var open []types.Chunk
			if err := selectQuery.Select("id", "knowledge_id").Find(&open).Error; err != nil {
				return err
			}
			if len(open) == 0 {
				return nil
			}
			openIDs := make([]string, 0, len(open))
			claimedSizes := int64(0)
			perKnowledge := make(map[string]int64)
			for _, row := range open {
				openIDs = append(openIDs, row.ID)
				claimedSizes += batchSizes[row.ID]
				perKnowledge[row.KnowledgeID] += batchSizes[row.ID]
			}
			// The predicate repeats vector_refunded_at IS NULL so a row another
			// writer claimed in between is not stamped twice; the count then
			// disagrees with the selection.
			res := tx.Unscoped().Model(&types.Chunk{}).
				Where("tenant_id = ? AND id IN ? AND deleted_at IS NOT NULL AND vector_refunded_at IS NULL",
					tenantID, openIDs).
				UpdateColumn("vector_refunded_at", time.Now())
			if res.Error != nil {
				return res.Error
			}
			if int(res.RowsAffected) != len(open) {
				// Another writer settled part of the batch between the select and
				// the stamp (possible without row locks). Roll the whole batch
				// back and report nothing so no row is both marked and unpaid, or
				// refunded by both writers.
				return errVectorRefundRollback
			}
			// Pay the knowledge ledgers first: each ledger caps what its chunks
			// are allowed to return, so the paid amounts (not the requested
			// ones) are what the tenant meter moves by. Lock order chunks ->
			// knowledges -> tenants matches the bulk settlement and the
			// knowledge transfer path, so no deadlock cycle forms between them.
			paid, err := moveKnowledgeLedgers(tx, tenantID, perKnowledge)
			if err != nil {
				return err
			}
			paidTotal := int64(0)
			for _, amount := range paid {
				paidTotal += amount
			}
			if len(paid) == 0 {
				// Every ledger this batch touched is gone (whole-knowledge
				// deletes); the stamp above already keeps any later settlement
				// from paying, so commit the claim and settle nothing.
				batchSettled = &types.VectorRefundSettlement{
					ChunkIDs:     openIDs,
					PerKnowledge: map[string]int64{},
				}
				return nil
			}
			tenantMoved, err := settleTenantStorageUsed(tx, tenantID, paidTotal)
			if err != nil {
				return err
			}
			if !tenantMoved {
				// The tenant meter row is gone for good; nothing bills these
				// bytes, so undo the stamp (and the ledger writes) rather than
				// leaving a false record of a refund that never happened.
				return errVectorRefundRollback
			}
			batchSettled = &types.VectorRefundSettlement{
				ChunkIDs:     openIDs,
				Total:        paidTotal,
				PerKnowledge: paid,
			}
			return nil
		})
		if errors.Is(txErr, errVectorRefundRollback) {
			// Nothing was claimed or paid for this batch: the rows belonged to
			// another writer by the time this one stamped, or the tenant meter
			// row is gone. The bytes stay billed, which a retry of either refund
			// path can still settle.
			logger.Warnf(ctx,
				"Skipped one vector refund batch: the claim was lost to a concurrent writer or the tenant meter is gone",
			)
			continue
		}
		if txErr != nil {
			return settlement, txErr
		}
		if batchSettled == nil {
			continue
		}
		settlement.ChunkIDs = append(settlement.ChunkIDs, batchSettled.ChunkIDs...)
		settlement.Total += batchSettled.Total
		for knowledgeID, size := range batchSettled.PerKnowledge {
			settlement.PerKnowledge[knowledgeID] += size
		}
	}
	return settlement, nil
}

// settleTenantStorageUsed subtracts refunded bytes from one tenant's meter
// inside the caller's transaction, clamping at zero. The row is locked before
// it is read so a concurrent reservation or refund cannot be lost.
//
// A tenant row that no longer exists at all (physically purged) refunds nothing
// and is not an error: the meter it would have moved is gone, and reporting an
// error here would make the durable cleanup task retry forever over bytes nobody
// bills. Soft-deleted tenants are read through Unscoped, matching the meter's
// own lifetime: their storage_used still exists.
func settleTenantStorageUsed(tx *gorm.DB, tenantID uint64, refunded int64) (bool, error) {
	if refunded <= 0 {
		return true, nil
	}
	var tenant types.Tenant
	query := tx.Unscoped().Model(&types.Tenant{})
	if tx.Dialector.Name() != "sqlite" {
		query = query.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	if err := query.Where("id = ?", tenantID).First(&tenant).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return false, nil
		}
		return false, err
	}
	used := tenant.StorageUsed - refunded
	if used < 0 {
		used = 0
	}
	// A single-column write, not Save: a full-row write would re-encode the
	// jsonb config columns from this snapshot and clobber credentials whose
	// decryption failed in the meantime. Unscoped because a soft-deleted
	// tenant's meter still exists and is still owed the refund; a scoped write
	// would match nothing and silently lose it.
	if err := tx.Unscoped().Model(&types.Tenant{}).Where("id = ?", tenantID).
		UpdateColumn("storage_used", used).Error; err != nil {
		return false, err
	}
	return true, nil
}

// moveKnowledgeLedgers reduces each knowledge's ledger by at most the receipt
// in perKnowledge, never below zero, and reports what each ledger actually
// paid.
//
// A knowledge that still exists but holds fewer bytes than the receipt pays
// only what it holds: the ledger is the record of what it was charged, so it
// never returns bytes nobody billed (a clone into this KB, a re-index path that
// did not charge). A knowledge row that is gone entirely pays the whole receipt:
// the chunk rows that survived it were billed to the tenant meter before the
// row was deleted, and nothing is left to double-count against.
//
// Writes run in knowledge-id order so two concurrent settlement transactions
// lock the knowledge rows in the same sequence, which keeps them from forming
// a deadlock cycle with each other.
func moveKnowledgeLedgers(
	tx *gorm.DB, tenantID uint64, perKnowledge map[string]int64,
) (map[string]int64, error) {
	paid := make(map[string]int64, len(perKnowledge))
	ids := make([]string, 0, len(perKnowledge))
	for knowledgeID := range perKnowledge {
		ids = append(ids, knowledgeID)
	}
	sort.Strings(ids)
	for _, knowledgeID := range ids {
		size := perKnowledge[knowledgeID]
		if size <= 0 {
			continue
		}
		var knowledge types.Knowledge
		query := tx.Unscoped().Model(&types.Knowledge{})
		if tx.Dialector.Name() != "sqlite" {
			query = query.Clauses(clause.Locking{Strength: "UPDATE"})
		}
		err := query.Where("tenant_id = ? AND id = ?", tenantID, knowledgeID).First(&knowledge).Error
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, err
		}
		amount := size
		ledger := int64(0)
		if err == nil {
			ledger = knowledge.StorageSize
			if ledger < amount {
				amount = ledger
			}
		}
		if amount <= 0 {
			continue
		}
		if err == nil {
			if uerr := tx.Unscoped().Model(&types.Knowledge{}).
				Where("tenant_id = ? AND id = ?", tenantID, knowledgeID).
				UpdateColumns(map[string]interface{}{"storage_size": ledger - amount, "updated_at": time.Now()}).Error; uerr != nil {
				return nil, uerr
			}
		}
		paid[knowledgeID] = amount
	}
	return paid, nil
}

// SettleBulkKnowledgeRefunds pays out the whole remaining ledger of each
// knowledge in one transaction. See the interface for the contract.
func (r *chunkRepository) SettleBulkKnowledgeRefunds(
	ctx context.Context, tenantID uint64, knowledgeIDs []string,
) (*types.VectorRefundSettlement, error) {
	settlement := &types.VectorRefundSettlement{PerKnowledge: map[string]int64{}}
	if len(knowledgeIDs) == 0 {
		return settlement, nil
	}
	ids := append([]string(nil), knowledgeIDs...)
	sort.Strings(ids)
	// The transaction commits the claim, both ledgers and the meter together:
	// a failure at any step rolls the claim back too, so the bytes stay billed
	// (never claimed-but-unpaid) and a retry can pay them.
	txErr := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for i := 0; i < len(ids); i += chunkFenceBatchSize {
			end := i + chunkFenceBatchSize
			if end > len(ids) {
				end = len(ids)
			}
			res := tx.Unscoped().Model(&types.Chunk{}).
				Where("tenant_id = ? AND knowledge_id IN ? AND deleted_at IS NOT NULL AND vector_refunded_at IS NULL",
					tenantID, ids[i:end]).
				UpdateColumn("vector_refunded_at", time.Now())
			if res.Error != nil {
				return res.Error
			}
		}
		var total int64
		for i := 0; i < len(ids); i += chunkFenceBatchSize {
			end := i + chunkFenceBatchSize
			if end > len(ids) {
				end = len(ids)
			}
			// Read the ledger NOW, inside the transaction, and lock it: a
			// per-chunk settlement that won the race has already reduced it, and
			// the plan-time snapshot the caller holds is stale by then.
			query := tx.Unscoped().Model(&types.Knowledge{}).
				Where("tenant_id = ? AND id IN ?", tenantID, ids[i:end]).
				Select("id", "storage_size")
			if tx.Dialector.Name() != "sqlite" {
				query = query.Clauses(clause.Locking{Strength: "UPDATE"})
			}
			var rows []types.Knowledge
			if err := query.Find(&rows).Error; err != nil {
				return err
			}
			sort.Slice(rows, func(a, b int) bool { return rows[a].ID < rows[b].ID })
			for _, row := range rows {
				if row.StorageSize <= 0 {
					continue
				}
				// Do not bump updated_at here: the document is being deleted,
				// and the transfer CAS (UpdateKnowledgeForTransfer) matches the
				// timestamp a caller loaded before this cleanup ran. Changing it
				// under the caller fails the move/reparse checkpoint. The
				// per-chunk settlement still records its refund on the row.
				if err := tx.Unscoped().Model(&types.Knowledge{}).
					Where("tenant_id = ? AND id = ?", tenantID, row.ID).
					UpdateColumn("storage_size", 0).Error; err != nil {
					return err
				}
				settlement.PerKnowledge[row.ID] = row.StorageSize
				total += row.StorageSize
			}
		}
		if total <= 0 {
			return nil
		}
		moved, err := settleTenantStorageUsed(tx, tenantID, total)
		if err != nil {
			return err
		}
		if !moved {
			// The meter row is gone: nothing bills these bytes any more. That is
			// not an error, and the ledgers were just zeroed, which is still the
			// right end state.
			return nil
		}
		settlement.Total = total
		return nil
	})
	if txErr != nil {
		return nil, txErr
	}
	return settlement, nil
}

// SoftDeletedChunksByIDs returns the full rows of this tenant's soft-deleted
// chunks among the given ids. A refund path uses it to rebuild the index info a
// chunk indexed, because that is the only way to size a refund for a row whose
// vectors were already removed by another path. Batched to stay under the
// dialects' bind-parameter limits.
func (r *chunkRepository) SoftDeletedChunksByIDs(
	ctx context.Context, tenantID uint64, ids []string,
) ([]*types.Chunk, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	known := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		known[id] = struct{}{}
	}
	out := make([]*types.Chunk, 0, len(ids))
	for i := 0; i < len(ids); i += chunkFenceBatchSize {
		end := i + chunkFenceBatchSize
		if end > len(ids) {
			end = len(ids)
		}
		var batch []*types.Chunk
		if err := r.db.WithContext(ctx).Unscoped().
			Where("tenant_id = ? AND id IN ? AND deleted_at IS NOT NULL", tenantID, ids[i:end]).
			Find(&batch).Error; err != nil {
			return out, err
		}
		for _, chunk := range batch {
			if _, ok := known[chunk.ID]; ok {
				out = append(out, chunk)
			}
		}
	}
	return out, nil
}

// SoftDeletedChunkIDs returns the subset of ids whose chunk row of the tenant
// is soft-deleted. Batched to stay under the dialects' bind-parameter limits.
func (r *chunkRepository) SoftDeletedChunkIDs(
	ctx context.Context, tenantID uint64, ids []string,
) ([]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	out := make([]string, 0, len(ids))
	for i := 0; i < len(ids); i += chunkFenceBatchSize {
		end := i + chunkFenceBatchSize
		if end > len(ids) {
			end = len(ids)
		}
		var batch []string
		if err := r.db.WithContext(ctx).Unscoped().
			Model(&types.Chunk{}).
			Where("tenant_id = ? AND id IN ? AND deleted_at IS NOT NULL", tenantID, ids[i:end]).
			Pluck("id", &batch).Error; err != nil {
			return out, err
		}
		out = append(out, batch...)
	}
	return out, nil
}

// DeleteChunks deletes chunks by IDs in batch.
// To avoid MySQL Error 1390 (too many placeholders), IDs are split into batches.
func (r *chunkRepository) DeleteChunks(ctx context.Context, tenantID uint64, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	const batchSize = 5000
	for i := 0; i < len(ids); i += batchSize {
		end := i + batchSize
		if end > len(ids) {
			end = len(ids)
		}
		if err := r.db.WithContext(ctx).Where("tenant_id = ? AND id IN ?", tenantID, ids[i:end]).Delete(&types.Chunk{}).Error; err != nil {
			return err
		}
	}
	return nil
}

// DeleteChunksByKnowledgeID soft-deletes all active chunks for a knowledge ID.
// The rows remain available for recovery until a later successful replacement
// proves that a newer chunk with the same document position is now active.
func (r *chunkRepository) DeleteChunksByKnowledgeID(ctx context.Context, tenantID uint64, knowledgeID string) error {
	return r.db.WithContext(ctx).Where(
		"tenant_id = ? AND knowledge_id = ?", tenantID, knowledgeID,
	).Delete(&types.Chunk{}).Error
}

// ListChunkIDsByKnowledgeID returns every chunk id recorded for the knowledge,
// soft-deleted rows included. A parse cleanup deletes engine-side vectors by
// these ids so it cannot touch chunks a newer attempt wrote after the
// snapshot.
func (r *chunkRepository) ListChunkIDsByKnowledgeID(
	ctx context.Context, tenantID uint64, knowledgeID string,
) ([]string, error) {
	var ids []string
	err := r.db.WithContext(ctx).Unscoped().Model(&types.Chunk{}).
		Where("tenant_id = ? AND knowledge_id = ?", tenantID, knowledgeID).
		Pluck("id", &ids).Error
	return ids, err
}

// DeleteChunksByKnowledgeIDIfAttemptCurrent deletes the knowledge's chunks in
// the same transaction that proves `attempt` is still the newest run. On
// PostgreSQL it takes the per-knowledge advisory lock OpenAttempt takes, so a
// newer attempt either waits for this delete or is visible here and turns it
// into a no-op. The bool reports whether the delete ran.
func (r *chunkRepository) DeleteChunksByKnowledgeIDIfAttemptCurrent(
	ctx context.Context, tenantID uint64, knowledgeID string, attempt int,
) (bool, error) {
	deleted := false
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if tx.Dialector.Name() == "postgres" {
			if err := tx.Exec(
				"SELECT pg_advisory_xact_lock(hashtext(?))", knowledgeID,
			).Error; err != nil {
				return err
			}
		}
		var latest int
		if err := tx.Raw(
			"SELECT COALESCE(MAX(attempt), 0) FROM knowledge_processing_spans WHERE knowledge_id = ?",
			knowledgeID,
		).Scan(&latest).Error; err != nil {
			return err
		}
		if latest > attempt {
			return nil
		}
		if err := tx.Where("tenant_id = ? AND knowledge_id = ?", tenantID, knowledgeID).
			Delete(&types.Chunk{}).Error; err != nil {
			return err
		}
		deleted = true
		return nil
	})
	return deleted, err
}

// PurgeSupersededChunksByKnowledgeID permanently removes only soft-deleted
// chunks that have an active replacement from a later parse at the same
// document position and chunk type. This intentionally does not purge an
// arbitrary soft-deleted row: a user-deleted chunk, or a row from a failed or
// cancelled replacement, remains recoverable until a successful replacement
// supersedes it.
//
// The revision snapshots belong to the obsolete chunk ID and are removed in
// the same transaction. SQLite's chunk_images projection is maintained by its
// existing DELETE trigger; other stores have already removed their indexes
// before this method is called.
func (r *chunkRepository) PurgeSupersededChunksByKnowledgeID(
	ctx context.Context, tenantID uint64, knowledgeID string,
) (int64, error) {
	var chunkIDs []string
	var purged int64

	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// A replacement must have been created after the previous row was
		// soft-deleted. Comparing against deleted_at avoids treating a manual
		// delete as superseded merely because an older live chunk has the same
		// index. COALESCE keeps legacy NULL chunk_type rows comparable.
		if err := tx.Unscoped().Model(&types.Chunk{}).Where(
			`chunks.tenant_id = ? AND chunks.knowledge_id = ?
				AND chunks.deleted_at IS NOT NULL
				AND EXISTS (
					SELECT 1 FROM chunks AS replacement
					WHERE replacement.tenant_id = chunks.tenant_id
						AND replacement.knowledge_id = chunks.knowledge_id
						AND replacement.deleted_at IS NULL
						AND replacement.chunk_index = chunks.chunk_index
						AND COALESCE(replacement.chunk_type, '') = COALESCE(chunks.chunk_type, '')
						AND replacement.created_at >= chunks.deleted_at
				)`,
			tenantID, knowledgeID,
		).Pluck("chunks.id", &chunkIDs).Error; err != nil {
			return err
		}
		if len(chunkIDs) == 0 {
			return nil
		}

		if err := tx.Where("chunk_id IN ?", chunkIDs).Delete(&types.ChunkRevision{}).Error; err != nil {
			return err
		}
		result := tx.Unscoped().Where("id IN ?", chunkIDs).Delete(&types.Chunk{})
		if result.Error != nil {
			return result.Error
		}
		purged = result.RowsAffected
		return nil
	})
	return purged, err
}

// ListImageInfoByKnowledgeIDs returns non-empty image_info values for the given knowledge IDs.
// No chunk_type filter — collects from text, image_ocr, and image_caption chunks.
func (r *chunkRepository) ListImageInfoByKnowledgeIDs(
	ctx context.Context, tenantID uint64, knowledgeIDs []string,
) ([]interfaces.ChunkImageInfo, error) {
	var results []interfaces.ChunkImageInfo
	err := r.db.WithContext(ctx).
		Model(&types.Chunk{}).
		Select("knowledge_id, image_info").
		Where("tenant_id = ? AND knowledge_id IN ? AND image_info != ''", tenantID, knowledgeIDs).
		Scan(&results).Error
	return results, err
}

// DeleteByKnowledgeList deletes all chunks for a knowledge list
func (r *chunkRepository) DeleteByKnowledgeList(ctx context.Context, tenantID uint64, knowledgeIDs []string) error {
	return r.db.WithContext(ctx).Where(
		"tenant_id = ? AND knowledge_id in ?", tenantID, knowledgeIDs,
	).Delete(&types.Chunk{}).Error
}

// MoveChunksByKnowledgeID updates knowledge_base_id for all chunks of a knowledge item
func (r *chunkRepository) MoveChunksByKnowledgeID(ctx context.Context, tenantID uint64, knowledgeID string, targetKBID string) error {
	return r.db.WithContext(ctx).Model(&types.Chunk{}).
		Where("tenant_id = ? AND knowledge_id = ?", tenantID, knowledgeID).
		Updates(map[string]any{"knowledge_base_id": targetKBID, "tag_id": ""}).Error
}

// DeleteChunksByTagID deletes all chunks with the specified tag ID
// Returns the IDs of deleted chunks for index cleanup
func (r *chunkRepository) DeleteChunksByTagID(ctx context.Context, tenantID uint64, kbID string, tagID string, excludeIDs []string) ([]string, error) {
	// Build exclude set for O(1) lookup
	excludeSet := make(map[string]struct{}, len(excludeIDs))
	for _, id := range excludeIDs {
		excludeSet[id] = struct{}{}
	}

	// Get all chunk IDs for this tag
	var allIDs []string
	if err := r.db.WithContext(ctx).Model(&types.Chunk{}).
		Where("tenant_id = ? AND knowledge_base_id = ? AND tag_id = ?", tenantID, kbID, tagID).
		Pluck("id", &allIDs).Error; err != nil {
		return nil, err
	}

	// Filter out excluded IDs
	toDelete := make([]string, 0, len(allIDs))
	for _, id := range allIDs {
		if _, excluded := excludeSet[id]; !excluded {
			toDelete = append(toDelete, id)
		}
	}

	if len(toDelete) == 0 {
		return nil, nil
	}

	// Delete in batches
	const batchSize = 1000
	for i := 0; i < len(toDelete); i += batchSize {
		end := i + batchSize
		if end > len(toDelete) {
			end = len(toDelete)
		}
		batch := toDelete[i:end]

		if err := r.db.WithContext(ctx).Where("id IN ?", batch).Delete(&types.Chunk{}).Error; err != nil {
			// Return already planned deletions up to this point for index cleanup
			return toDelete[:i], err
		}
	}

	return toDelete, nil
}

// CountChunksByKnowledgeBaseID counts the number of chunks in a knowledge base
func (r *chunkRepository) CountChunksByKnowledgeBaseID(
	ctx context.Context,
	tenantID uint64,
	kbID string,
) (int64, error) {
	var count int64
	err := r.db.WithContext(ctx).Model(&types.Chunk{}).
		Where("tenant_id = ? AND knowledge_base_id = ?", tenantID, kbID).
		Count(&count).Error
	return count, err
}

// DeleteUnindexedChunks by knowledge id and chunk index range
func (r *chunkRepository) DeleteUnindexedChunks(
	ctx context.Context,
	tenantID uint64,
	knowledgeID string,
) ([]*types.Chunk, error) {
	var chunks []*types.Chunk
	if err := r.db.WithContext(ctx).
		Where("tenant_id = ? AND knowledge_id = ? AND status = ?", tenantID, knowledgeID, types.ChunkStatusStored).
		Find(&chunks).Error; err != nil {
		return nil, err
	}
	if len(chunks) > 0 {
		if err := r.db.WithContext(ctx).
			Where("tenant_id = ? AND knowledge_id = ? AND status = ?", tenantID, knowledgeID, types.ChunkStatusStored).
			Delete(&types.Chunk{}).Error; err != nil {
			return nil, err
		}
	}
	return chunks, nil
}

// ListAllFAQChunksByKnowledgeID lists all FAQ chunks for a knowledge ID.
// Projection covers every column the replace-mode diff reads (hash, tag,
// enabled/flags, metadata, seq_id) plus what index cleanup needs to rebuild
// per-chunk index info, while keeping the large Content column out of the
// scan. Uses batch query to handle large datasets.
func (r *chunkRepository) ListAllFAQChunksByKnowledgeID(
	ctx context.Context,
	tenantID uint64,
	knowledgeID string,
) ([]*types.Chunk, error) {
	const batchSize = 1000 // 每批查询1000条
	var allChunks []*types.Chunk
	offset := 0

	for {
		var batchChunks []*types.Chunk
		if err := r.db.WithContext(ctx).
			Select("id, seq_id, knowledge_id, knowledge_base_id, tag_id, content_hash, is_enabled, flags, chunk_type, metadata").
			Where("tenant_id = ? AND knowledge_id = ? AND chunk_type = ?", tenantID, knowledgeID, types.ChunkTypeFAQ).
			Offset(offset).
			Limit(batchSize).
			Find(&batchChunks).Error; err != nil {
			return nil, err
		}

		// 如果没有查询到数据，说明已经查询完毕
		if len(batchChunks) == 0 {
			break
		}

		allChunks = append(allChunks, batchChunks...)

		// 如果返回的数据少于批次大小，说明已经是最后一批
		if len(batchChunks) < batchSize {
			break
		}

		offset += batchSize
	}

	return allChunks, nil
}

// ListAllFAQChunksWithMetadataByKnowledgeBaseID lists all FAQ chunks for a knowledge base ID
// Returns ID and Metadata fields for duplicate question checking
// Uses batch query to handle large datasets
func (r *chunkRepository) ListAllFAQChunksWithMetadataByKnowledgeBaseID(
	ctx context.Context,
	tenantID uint64,
	kbID string,
) ([]*types.Chunk, error) {
	const batchSize = 1000 // 每批查询1000条
	var allChunks []*types.Chunk
	offset := 0

	for {
		var batchChunks []*types.Chunk
		if err := r.db.WithContext(ctx).
			Select("id, metadata").
			Where("tenant_id = ? AND knowledge_base_id = ? AND chunk_type = ? AND status = ?",
				tenantID, kbID, types.ChunkTypeFAQ, types.ChunkStatusIndexed).
			Offset(offset).
			Limit(batchSize).
			Find(&batchChunks).Error; err != nil {
			return nil, err
		}

		// 如果没有查询到数据，说明已经查询完毕
		if len(batchChunks) == 0 {
			break
		}

		allChunks = append(allChunks, batchChunks...)

		// 如果返回的数据少于批次大小，说明已经是最后一批
		if len(batchChunks) < batchSize {
			break
		}

		offset += batchSize
	}

	return allChunks, nil
}

// FindFAQChunkWithDuplicateQuestion finds a single FAQ chunk whose standard_question or
// similar_questions overlap with the given question list.
// Uses dialect-specific JSON queries (MySQL / PostgreSQL / SQLite).
func (r *chunkRepository) FindFAQChunkWithDuplicateQuestion(
	ctx context.Context,
	tenantID uint64,
	kbID string,
	excludeChunkID string,
	questions []string,
) (*types.Chunk, error) {
	if len(questions) == 0 {
		return nil, nil
	}

	// Every non-deleted status counts, including ChunkStatusStored: a chunk that
	// is written but not yet indexed is a sibling create still in flight, and
	// skipping it lets a retried request insert a second row for the same
	// question. Soft-deleted rows are excluded by GORM.
	db := r.db.WithContext(ctx).
		Select("id, metadata").
		Where("tenant_id = ? AND knowledge_base_id = ? AND chunk_type = ? AND status IN (?) AND id != ?",
			tenantID, kbID, types.ChunkTypeFAQ,
			[]int{
				int(types.ChunkStatusDefault),
				int(types.ChunkStatusStored),
				int(types.ChunkStatusIndexed),
			},
			excludeChunkID)

	switch r.db.Name() {
	case "mysql":
		// MySQL 5.7+: JSON_EXTRACT for standard_question, JSON_CONTAINS for similar_questions
		parts := []string{
			"JSON_UNQUOTE(JSON_EXTRACT(metadata, '$.standard_question')) IN ?",
		}
		args := []interface{}{questions}
		for _, q := range questions {
			parts = append(parts,
				"JSON_CONTAINS(metadata, ?, '$.similar_questions')")
			jsonVal, _ := json.Marshal(q)
			args = append(args, string(jsonVal))
		}
		db = db.Where(strings.Join(parts, " OR "), args...)
	case "postgres":
		db = db.Where(
			"(metadata->>'standard_question' IN ? OR EXISTS ("+
				"SELECT 1 FROM jsonb_array_elements_text("+
				"COALESCE(metadata->'similar_questions', '[]'::jsonb)) elem "+
				"WHERE elem.value IN ?))",
			questions, questions)
	default: // sqlite
		db = db.Where(
			"(json_extract(metadata, '$.standard_question') IN ? OR EXISTS ("+
				"SELECT 1 FROM json_each("+
				"CASE WHEN json_extract(metadata, '$.similar_questions') IS NOT NULL "+
				"THEN json_extract(metadata, '$.similar_questions') ELSE '[]' END) "+
				"WHERE value IN ?))",
			questions, questions)
	}

	var chunk types.Chunk
	if err := db.Limit(1).Find(&chunk).Error; err != nil {
		return nil, err
	}
	if chunk.ID == "" {
		return nil, nil
	}
	return &chunk, nil
}

// SeqIDsInUse reports which of the given chunk seq ids are already taken.
// Unscoped: a soft-deleted row still occupies its value in the unique index.
func (r *chunkRepository) SeqIDsInUse(ctx context.Context, ids []int64) (map[int64]bool, error) {
	inUse := make(map[int64]bool, len(ids))
	const batchSize = 1000
	for start := 0; start < len(ids); start += batchSize {
		end := start + batchSize
		if end > len(ids) {
			end = len(ids)
		}
		var found []int64
		if err := r.db.WithContext(ctx).Unscoped().Model(&types.Chunk{}).
			Where("seq_id IN ?", ids[start:end]).
			Pluck("seq_id", &found).Error; err != nil {
			return nil, err
		}
		for _, id := range found {
			inUse[id] = true
		}
	}
	return inUse, nil
}

// ListAllFAQChunksForExport lists all FAQ chunks for export with full metadata, tag_id, is_enabled, and flags.
// Uses batch query to handle large datasets.
func (r *chunkRepository) ListAllFAQChunksForExport(
	ctx context.Context,
	tenantID uint64,
	knowledgeID string,
) ([]*types.Chunk, error) {
	const batchSize = 1000 // 每批查询1000条
	var allChunks []*types.Chunk
	offset := 0

	for {
		var batchChunks []*types.Chunk
		if err := r.db.WithContext(ctx).
			Select("id, seq_id, metadata, tag_id, is_enabled, flags").
			Where("tenant_id = ? AND knowledge_id = ? AND chunk_type = ? AND status = ?",
				tenantID, knowledgeID, types.ChunkTypeFAQ, types.ChunkStatusIndexed).
			Order("created_at ASC").
			Offset(offset).
			Limit(batchSize).
			Find(&batchChunks).Error; err != nil {
			return nil, err
		}

		// 如果没有查询到数据，说明已经查询完毕
		if len(batchChunks) == 0 {
			break
		}

		allChunks = append(allChunks, batchChunks...)

		// 如果返回的数据少于批次大小，说明已经是最后一批
		if len(batchChunks) < batchSize {
			break
		}

		offset += batchSize
	}

	return allChunks, nil
}

// UpdateChunkFlagsBatch updates flags for multiple chunks in batch using SQL CASE expressions.
// This is more efficient than updating chunks one by one.
// setFlags: map of chunk ID to flags to set (OR operation)
// clearFlags: map of chunk ID to flags to clear (AND NOT operation)
func (r *chunkRepository) UpdateChunkFlagsBatch(
	ctx context.Context,
	tenantID uint64,
	kbID string,
	setFlags map[string]types.ChunkFlags,
	clearFlags map[string]types.ChunkFlags,
) error {
	if len(setFlags) == 0 && len(clearFlags) == 0 {
		return nil
	}

	// Collect all IDs
	allIDs := make([]string, 0, len(setFlags)+len(clearFlags))
	for id := range setFlags {
		allIDs = append(allIDs, id)
	}
	for id := range clearFlags {
		if _, exists := setFlags[id]; !exists {
			allIDs = append(allIDs, id)
		}
	}

	if len(allIDs) == 0 {
		return nil
	}

	// Build CASE expression for flags update
	// flags = (flags | setFlag) & ~clearFlag
	var setCases, clearCases []string
	var args []interface{}

	// Build SET cases: flags | value
	for id, flag := range setFlags {
		setCases = append(setCases, "WHEN id = ? THEN ?")
		args = append(args, id, int(flag))
	}

	// Build CLEAR cases: flags & ~value
	for id, flag := range clearFlags {
		clearCases = append(clearCases, "WHEN id = ? THEN ?")
		args = append(args, id, int(flag))
	}

	setExpr := "0"
	clearExpr := "0"

	if len(setCases) > 0 {
		setExpr = fmt.Sprintf("CASE %s ELSE 0 END", strings.Join(setCases, " "))
	}

	if len(clearCases) > 0 {
		clearExpr = fmt.Sprintf("CASE %s ELSE 0 END", strings.Join(clearCases, " "))
	}

	// Build IN clause placeholders manually for raw SQL
	inPlaceholders := make([]string, len(allIDs))
	for i := range allIDs {
		inPlaceholders[i] = "?"
	}

	nowFunc := "NOW()"
	if r.db.Dialector.Name() == "sqlite" {
		nowFunc = "datetime('now')"
	}
	sql := fmt.Sprintf(`
	UPDATE chunks
    SET flags = (flags | (%s)) & ~(%s),
        updated_at = %s
    WHERE tenant_id = ?
      AND knowledge_base_id = ?
      AND id IN (%s)
`, setExpr, clearExpr, nowFunc, strings.Join(inPlaceholders, ","))

	args = append(args, tenantID, kbID)
	for _, id := range allIDs {
		args = append(args, id)
	}

	return r.db.WithContext(ctx).Exec(sql, args...).Error
}

// UpdateChunkFieldsByTagID updates fields for all chunks with the specified tag ID.
// Returns the list of affected chunk IDs for syncing with retriever engines.
// newTagID: if not nil, updates tag_id to this value (empty string means uncategorized)
func (r *chunkRepository) UpdateChunkFieldsByTagID(
	ctx context.Context,
	tenantID uint64,
	kbID string,
	tagID string,
	isEnabled *bool,
	setFlags types.ChunkFlags,
	clearFlags types.ChunkFlags,
	newTagID *string,
	excludeIDs []string,
) ([]string, error) {
	if isEnabled == nil && setFlags == 0 && clearFlags == 0 && newTagID == nil {
		return nil, nil
	}
	// Return every affected entry, including tag-only and flag-only changes.
	// Callers use these IDs for index synchronization and subsequent patches.
	var affectedIDs []string
	selection := r.db.WithContext(ctx).Model(&types.Chunk{}).
		Where("tenant_id = ? AND knowledge_base_id = ? AND chunk_type = ?", tenantID, kbID, types.ChunkTypeFAQ)
	if tagID != "" {
		selection = selection.Where("tag_id = ?", tagID)
	}
	if len(excludeIDs) > 0 {
		selection = selection.Where("id NOT IN ?", excludeIDs)
	}
	if err := selection.Pluck("id", &affectedIDs).Error; err != nil {
		return nil, err
	}

	// Build update query
	updates := map[string]interface{}{
		"updated_at": time.Now(),
	}

	if isEnabled != nil {
		updates["is_enabled"] = *isEnabled
	}

	// Handle newTagID update
	if newTagID != nil {
		updates["tag_id"] = *newTagID
	}

	query := r.db.WithContext(ctx).Model(&types.Chunk{}).
		Where("tenant_id = ? AND knowledge_base_id = ? AND chunk_type = ?",
			tenantID, kbID, types.ChunkTypeFAQ)

	if tagID != "" {
		query = query.Where("tag_id = ?", tagID)
	}

	if len(excludeIDs) > 0 {
		query = query.Where("id NOT IN ?", excludeIDs)
	}

	// Handle flags update
	if setFlags != 0 || clearFlags != 0 {
		flagsExpr := "flags"
		if setFlags != 0 {
			flagsExpr = fmt.Sprintf("(%s | %d)", flagsExpr, int(setFlags))
		}
		if clearFlags != 0 {
			flagsExpr = fmt.Sprintf("(%s & ~%d)", flagsExpr, int(clearFlags))
		}
		updates["flags"] = r.db.Raw(flagsExpr)
	}

	if err := query.Updates(updates).Error; err != nil {
		return nil, err
	}

	return affectedIDs, nil
}

type chunkIDHash struct {
	ID          string `gorm:"column:id"`
	ContentHash string `gorm:"column:content_hash"`
}

const faqChunkDiffBatchSize = 5000

// listFAQChunkIDHashesByKB loads id/content_hash pairs for all FAQ chunks in a KB.
func (r *chunkRepository) listFAQChunkIDHashesByKB(
	ctx context.Context,
	tenantID uint64,
	kbID string,
) ([]chunkIDHash, error) {
	var all []chunkIDHash
	var lastID string

	for {
		var batch []chunkIDHash
		query := r.db.WithContext(ctx).Model(&types.Chunk{}).
			Select("id, content_hash").
			Where("tenant_id = ? AND knowledge_base_id = ? AND chunk_type = ?",
				tenantID, kbID, types.ChunkTypeFAQ).
			Order("id ASC").
			Limit(faqChunkDiffBatchSize)
		if lastID != "" {
			query = query.Where("id > ?", lastID)
		}
		if err := query.Find(&batch).Error; err != nil {
			return nil, err
		}
		if len(batch) == 0 {
			break
		}
		all = append(all, batch...)
		lastID = batch[len(batch)-1].ID
		if len(batch) < faqChunkDiffBatchSize {
			break
		}
	}
	return all, nil
}

func diffFAQChunkIDsByContentHash(src, dst []chunkIDHash) (
	chunksToAdd, chunksToDelete []string,
	matched []types.FAQChunkSyncPair,
) {
	dstHashes := make(map[string]struct{}, len(dst))
	dstIDByHash := make(map[string]string, len(dst))
	dstIDsByHash := make(map[string][]string, len(dst))
	for _, pair := range dst {
		dstHashes[pair.ContentHash] = struct{}{}
		if _, ok := dstIDByHash[pair.ContentHash]; !ok {
			dstIDByHash[pair.ContentHash] = pair.ID
		}
		dstIDsByHash[pair.ContentHash] = append(dstIDsByHash[pair.ContentHash], pair.ID)
	}
	srcHashes := make(map[string]struct{}, len(src))
	for _, pair := range src {
		srcHashes[pair.ContentHash] = struct{}{}
	}

	for _, pair := range src {
		if _, exists := dstHashes[pair.ContentHash]; !exists {
			chunksToAdd = append(chunksToAdd, pair.ID)
			continue
		}
		if dstID, ok := dstIDByHash[pair.ContentHash]; ok {
			matched = append(matched, types.FAQChunkSyncPair{
				SrcChunkID: pair.ID,
				DstChunkID: dstID,
			})
		}
	}
	for _, pair := range dst {
		if _, exists := srcHashes[pair.ContentHash]; !exists {
			chunksToDelete = append(chunksToDelete, pair.ID)
		}
	}
	for hash, ids := range dstIDsByHash {
		if hash == "" || len(ids) <= 1 {
			continue
		}
		if _, inSrc := srcHashes[hash]; !inSrc {
			continue
		}
		canonical := dstIDByHash[hash]
		for _, id := range ids {
			if id != canonical {
				chunksToDelete = append(chunksToDelete, id)
			}
		}
	}
	return chunksToAdd, chunksToDelete, matched
}

// FAQChunkDiff compares FAQ chunks between two knowledge bases and returns the differences.
// Returns: chunksToAdd (IDs of chunks in src whose content_hash is not in dst),
//
//	chunksToDelete (IDs of chunks in dst whose content_hash is not in src, plus
//	duplicate dst chunks that share a content_hash with another dst chunk when
//	that hash still exists in src)
func (r *chunkRepository) FAQChunkDiff(
	ctx context.Context,
	srcTenantID uint64, srcKBID string,
	dstTenantID uint64, dstKBID string,
) (*types.FAQChunkDiffResult, error) {
	srcPairs, err := r.listFAQChunkIDHashesByKB(ctx, srcTenantID, srcKBID)
	if err != nil {
		return nil, fmt.Errorf("failed to list source FAQ chunks: %w", err)
	}
	dstPairs, err := r.listFAQChunkIDHashesByKB(ctx, dstTenantID, dstKBID)
	if err != nil {
		return nil, fmt.Errorf("failed to list destination FAQ chunks: %w", err)
	}

	add, del, matched := diffFAQChunkIDsByContentHash(srcPairs, dstPairs)
	return &types.FAQChunkDiffResult{
		ChunksToAdd:    add,
		ChunksToDelete: del,
		MatchedPairs:   matched,
	}, nil
}

// ListFAQChunkStatusByIDs loads status fields for FAQ clone sync.
func (r *chunkRepository) ListFAQChunkStatusByIDs(
	ctx context.Context,
	tenantID uint64,
	ids []string,
) (map[string]*types.FAQChunkStatus, error) {
	if len(ids) == 0 {
		return map[string]*types.FAQChunkStatus{}, nil
	}
	const batchSize = 5000
	var chunks []*types.Chunk
	for i := 0; i < len(ids); i += batchSize {
		end := i + batchSize
		if end > len(ids) {
			end = len(ids)
		}
		var batch []*types.Chunk
		if err := r.db.WithContext(ctx).
			Select("id, tag_id, is_enabled, flags, metadata").
			Where("tenant_id = ? AND id IN ?", tenantID, ids[i:end]).
			Find(&batch).Error; err != nil {
			return nil, err
		}
		chunks = append(chunks, batch...)
	}
	out := make(map[string]*types.FAQChunkStatus, len(chunks))
	for _, chunk := range chunks {
		strategy := types.AnswerStrategyAll
		if meta, err := chunk.FAQMetadata(); err == nil && meta != nil {
			strategy = meta.AnswerStrategy
		}
		out[chunk.ID] = &types.FAQChunkStatus{
			ID:             chunk.ID,
			TagID:          chunk.TagID,
			IsEnabled:      chunk.IsEnabled,
			Flags:          chunk.Flags,
			AnswerStrategy: strategy,
			Metadata:       chunk.Metadata,
		}
	}
	return out, nil
}

// ListRecommendedFAQChunks lists FAQ chunks with the recommended flag set.
// Filter by explicitly selected kbIDs, knowledgeIDs, and/or FAQ tagIDs (OR relationship).
// Returns up to `limit` chunks sorted by updated_at descending.
func (r *chunkRepository) ListRecommendedFAQChunks(
	ctx context.Context,
	tenantID uint64,
	kbIDs []string,
	knowledgeIDs []string,
	tagIDs []string,
	limit int,
) ([]*types.Chunk, error) {
	if limit <= 0 {
		limit = 10
	}
	if len(kbIDs) == 0 && len(knowledgeIDs) == 0 && len(tagIDs) == 0 {
		return nil, nil
	}
	var chunks []*types.Chunk
	query := r.db.WithContext(ctx).
		Select("id, knowledge_id, knowledge_base_id, chunk_type, metadata, flags, updated_at").
		Where("tenant_id = ? AND chunk_type = ? AND status IN ? AND is_enabled = ? AND flags & ? != 0",
			tenantID, types.ChunkTypeFAQ, []int{int(types.ChunkStatusIndexed), int(types.ChunkStatusDefault)}, true, int(types.ChunkFlagRecommended))
	var scopeClauses []string
	var scopeArgs []interface{}
	if len(kbIDs) > 0 {
		scopeClauses = append(scopeClauses, "knowledge_base_id IN ?")
		scopeArgs = append(scopeArgs, kbIDs)
	}
	if len(knowledgeIDs) > 0 {
		scopeClauses = append(scopeClauses, "knowledge_id IN ?")
		scopeArgs = append(scopeArgs, knowledgeIDs)
	}
	if len(tagIDs) > 0 {
		scopeClauses = append(scopeClauses, "tag_id IN ?")
		scopeArgs = append(scopeArgs, tagIDs)
	}
	query = query.Where("("+strings.Join(scopeClauses, " OR ")+")", scopeArgs...)

	orderClause := "RANDOM()"
	if r.db.Dialector.Name() == "mysql" {
		orderClause = "RAND()"
	}

	if err := query.
		Order(orderClause).
		Limit(limit).
		Find(&chunks).Error; err != nil {
		return nil, err
	}
	return chunks, nil
}

// ListRecentDocumentChunksWithQuestions lists recent document chunks that have generated questions.
// Filter by kbIDs and/or knowledgeIDs (OR relationship). At least one must be non-empty.
// Returns up to `limit` chunks sorted by updated_at descending.
func (r *chunkRepository) ListRecentDocumentChunksWithQuestions(
	ctx context.Context,
	tenantID uint64,
	kbIDs []string,
	knowledgeIDs []string,
	limit int,
) ([]*types.Chunk, error) {
	if limit <= 0 {
		limit = 10
	}
	if len(kbIDs) == 0 && len(knowledgeIDs) == 0 {
		return nil, nil
	}
	var chunks []*types.Chunk

	baseQuery := r.db.WithContext(ctx).
		Select("id, knowledge_id, knowledge_base_id, chunk_type, metadata, updated_at").
		Where("tenant_id = ? AND chunk_type = ? AND status IN ? AND is_enabled = ?",
			tenantID, types.ChunkTypeText, []int{int(types.ChunkStatusIndexed), int(types.ChunkStatusDefault)}, true)

	if len(kbIDs) > 0 && len(knowledgeIDs) > 0 {
		baseQuery = baseQuery.Where("knowledge_base_id IN ? OR knowledge_id IN ?", kbIDs, knowledgeIDs)
	} else if len(knowledgeIDs) > 0 {
		// 指定了具体知识文档，直接按 knowledge_id 过滤（忽略 kbIDs）
		baseQuery = baseQuery.Where("knowledge_id IN ?", knowledgeIDs)
	} else if len(kbIDs) > 0 {
		baseQuery = baseQuery.Where("knowledge_base_id IN ?", kbIDs)
	}

	orderClause := "RANDOM()"
	if r.db.Dialector.Name() == "mysql" {
		orderClause = "RAND()"
	}

	// Query chunks that have non-empty generated_questions in metadata
	switch r.db.Name() {
	case "postgres":
		if err := baseQuery.
			Where("metadata IS NOT NULL AND metadata::text != '{}' AND jsonb_array_length(COALESCE(metadata->'generated_questions', '[]'::jsonb)) > 0").
			Order(orderClause).
			Limit(limit).
			Find(&chunks).Error; err != nil {
			return nil, err
		}
	case "mysql":
		if err := baseQuery.
			Where("metadata IS NOT NULL AND JSON_LENGTH(JSON_EXTRACT(metadata, '$.generated_questions')) > 0").
			Order(orderClause).
			Limit(limit).
			Find(&chunks).Error; err != nil {
			return nil, err
		}
	default: // sqlite
		if err := baseQuery.
			Where("metadata IS NOT NULL AND json_array_length(json_extract(metadata, '$.generated_questions')) > 0").
			Order(orderClause).
			Limit(limit).
			Find(&chunks).Error; err != nil {
			return nil, err
		}
	}

	return chunks, nil
}

func (r *chunkRepository) ListAllChunksByKnowledgeID(
	ctx context.Context,
	tenantID uint64,
	knowledgeID string,
) ([]*types.Chunk, error) {
	var chunks []*types.Chunk
	err := r.db.WithContext(ctx).
		Where("tenant_id = ? AND knowledge_id = ?", tenantID, knowledgeID).
		Order("id ASC").
		Find(&chunks).
		Error
	return chunks, err
}
