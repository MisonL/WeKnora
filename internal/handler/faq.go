package handler

import (
	"encoding/json"
	stderrors "errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"

	"github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	secutils "github.com/Tencent/WeKnora/internal/utils"
)

// FAQHandler handles FAQ knowledge base operations.
//
// All KB-access checks (own / org-shared / via shared agent) are now
// performed by the route-level g.KBAccessRead / g.KBAccessWrite
// guards in router.go — the guard rewrites c.Request.Context() to
// carry the effective tenant ID for the duration of the handler, so
// the handler reads tenant from context the way it always did.
type FAQHandler struct {
	knowledgeService interfaces.KnowledgeService
	kbService        interfaces.KnowledgeBaseService
}

// NewFAQHandler creates a new FAQ handler.
func NewFAQHandler(
	knowledgeService interfaces.KnowledgeService,
	kbService interfaces.KnowledgeBaseService,
) *FAQHandler {
	return &FAQHandler{
		knowledgeService: knowledgeService,
		kbService:        kbService,
	}
}

// faqDeleteRequest is a request for deleting FAQ entries in batch
type faqDeleteRequest struct {
	// Entries to delete (entry_id).
	//
	// The cap is enforced here, not only advertised to agents: each ID drives a
	// chunk delete and a vector delete, so one request's work has to stay
	// proportional to a bounded list. The web UI scroll-loads 20 rows at a time
	// and its selection accumulates across those pages, so the UI does reach
	// past 20 — it submits in 20-item chunks rather than relying on the server
	// to accept an unbounded list.
	IDs []int64 `json:"ids" binding:"required,min=1,max=20" extensions:"x-agent=entry_ids,x-agent-maximum=20"`
}

// faqEntryTagBatchRequest is a request for updating tags for FAQ entries in batch
// key: entry seq_id, value: tag seq_id (nil to remove tag)
type faqEntryTagBatchRequest struct {
	// Capped like the other entry-list endpoints: each key costs a chunk update
	// plus a retriever sync, and the UI submits selections in 20-item chunks.
	Updates map[int64]*int64 `json:"updates" binding:"required,min=1,max=20" extensions:"x-agent=updates,x-agent-maximum=20"`
}

// addSimilarQuestionsRequest is a request for adding similar questions to a FAQ entry
type addSimilarQuestionsRequest struct {
	// Phrasings to add to the entry.
	SimilarQuestions []string `json:"similar_questions" binding:"required,min=1" extensions:"x-agent"`
}

// bindFAQJSON binds a FAQ route's JSON body under the FAQ byte budget.
//
// Every one of these routes takes a small payload, and without the cap
// ShouldBindJSON reads however much the client sends before validating
// anything. A body over the budget is 413 -- shrinking it is the fix, so a
// caller that retries the same body would fail the same way -- while a
// malformed body stays 400.
func bindFAQJSON(c *gin.Context, dst any) bool {
	ctx := c.Request.Context()
	limitJSONBody(c, faqJSONMaxBytes())
	if err := c.ShouldBindJSON(dst); err != nil {
		logger.Error(ctx, "Failed to bind FAQ JSON payload", err)
		if isRequestBodyTooLarge(err) {
			c.Error(errors.NewPayloadTooLargeError(fmt.Sprintf("请求体超过 %d 字节上限，请减少内容后重试", faqJSONMaxBytes())))
			return false
		}
		c.Error(errors.NewBadRequestError("请求参数不合法").WithDetails(err.Error()))
		return false
	}
	return true
}

// updateLastFAQImportResultDisplayStatusRequest is the request payload for UpdateLastImportResultDisplayStatus
type updateLastFAQImportResultDisplayStatusRequest struct {
	DisplayStatus string `json:"display_status" binding:"required,oneof=open close"`
}

// ListEntries godoc
// @Summary      获取FAQ条目列表
// @Description  获取知识库下的FAQ条目列表，支持分页和筛选
// @Tags         FAQ管理
// @Accept       json
// @Produce      json
// @Param        id           path      string  true   "知识库ID"  extensions(x-agent=knowledge_base_id)
// @Param        page         query     int     false  "页码"  minimum(1)  extensions(x-agent,x-agent-maximum=10000)
// @Param        page_size    query     int     false  "每页数量"  minimum(1)  maximum(1000)  extensions(x-agent,x-agent-maximum=50)
// @Param        tag_id       query     int     false  "标签ID筛选(seq_id)，兼容旧版单标签"
// @Param        tag_ids      query     string  false  "标签UUID筛选，逗号分隔（OR语义）"  extensions(x-agent)
// @Param        keyword      query     string  false  "关键词搜索"  extensions(x-agent)
// @Param        search_field query     string  false  "搜索字段，默认搜索全部"  Enums(standard_question,similar_questions,answers)  extensions(x-agent)
// @Param        sort_order   query     string  false  "排序方式: asc(按更新时间正序), 默认按更新时间倒序"  Enums(asc)  extensions(x-agent)
// @Param        is_enabled   query     bool    false  "启用状态筛选；不传时返回全部"  extensions(x-agent)
// @Success      200        {object}  handler.DataResponse{data=handler.FAQEntryPage}  "FAQ列表"
// @Failure      400        {object}  errors.AppError         "请求参数错误"
// @Security     Bearer
// @Security     ApiKeyAuth
// @x-agent      {"id":"faq.list_entries","risk":"read","root":"data.data"}
// @x-agent-hint "FAQ entries of an FAQ knowledge base, newest first; keyword searches questions and answers."
// @Router       /knowledge-bases/{id}/faq/entries [get]
func (h *FAQHandler) ListEntries(c *gin.Context) {
	ctx := c.Request.Context()
	kbID := secutils.SanitizeForLog(c.Param("id"))

	var page types.Pagination
	if err := c.ShouldBindQuery(&page); err != nil {
		logger.Error(ctx, "Failed to bind pagination query", err)
		c.Error(errors.NewBadRequestError("分页参数不合法").WithDetails(err.Error()))
		return
	}

	tagUUIDs := parseCommaSeparatedTagIDs(c.Query("tag_ids"))
	var legacyTagSeqID int64
	tagIDStr := c.Query("tag_id")
	if tagIDStr != "" {
		var err error
		legacyTagSeqID, err = strconv.ParseInt(tagIDStr, 10, 64)
		if err != nil {
			c.Error(errors.NewBadRequestError("tag_id 必须是整数"))
			return
		}
	}
	keyword := secutils.SanitizeForLog(c.Query("keyword"))
	searchField := secutils.SanitizeForLog(c.Query("search_field"))
	sortOrder := secutils.SanitizeForLog(c.Query("sort_order"))
	isEnabled, err := parseOptionalFAQEnabled(c)
	if err != nil {
		c.Error(err)
		return
	}

	result, err := h.knowledgeService.ListFAQEntries(ctx, kbID, &page, tagUUIDs, legacyTagSeqID, keyword, searchField, sortOrder, isEnabled)
	if err != nil {
		logger.ErrorWithFields(ctx, err, nil)
		c.Error(err)
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"data":    result,
	})
}

// parseOptionalFAQEnabled preserves the distinction between an omitted filter
// and an explicit false value so the management endpoint remains backward compatible.
func parseOptionalFAQEnabled(c *gin.Context) (*bool, error) {
	raw, exists := c.GetQuery("is_enabled")
	if !exists {
		return nil, nil
	}

	var value bool
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "true":
		value = true
	case "false":
		value = false
	default:
		return nil, errors.NewBadRequestError("is_enabled must be true or false")
	}
	return &value, nil
}

// UpsertEntries godoc
// @Summary      批量更新/插入FAQ条目
// @Description  异步批量更新或插入FAQ条目。支持 dry_run 模式（设置 dry_run=true），异步验证不实际导入。
// @Description  dry_run 模式是异步操作，返回 task_id，通过 /faq/import/progress/{task_id} 查询进度和结果。
// @Description  自定义 task_id 除字符集（字母、数字、"_-"）与长度（≤128）外，还必须带有租户段与毫秒时间戳段（形如 faq_import_<tenantID>_<13位时间戳>_<后缀>）：缺段返回 400，租户段既不是提交方空间也不是知识库所属空间同样返回 400。要能轮询进度，租户段必须是提交方自己的空间，否则 GET /faq/import/progress/{task_id} 返回 404。
// @Description  验证内容包括：1) 条目基本格式 2) 重复问题（批次内和知识库已有） 3) 内容安全检查。
// @Tags         FAQ管理
// @Accept       json
// @Produce      json
// @Param        id       path      string                    true  "知识库ID"
// @Param        request  body      types.FAQBatchUpsertPayload  true  "批量操作请求"
// @Success      200      {object}  handler.DataResponse{data=handler.TaskIDData}  "任务ID"
// @Failure      400      {object}  errors.AppError           "请求参数错误"
// @Failure      413      {object}  errors.AppError           "请求体超过 FAQ 字节预算（code 1011）"
// @Failure      429      {object}  errors.AppError           "FAQ 导入请求过多（带 Retry-After）"
// @Security     Bearer
// @Security     ApiKeyAuth
// @Router       /knowledge-bases/{id}/faq/entries [post]
func (h *FAQHandler) UpsertEntries(c *gin.Context) {
	ctx := c.Request.Context()
	kbID := secutils.SanitizeForLog(c.Param("id"))

	// Cap the reader before binding: the payload's entries array has no count
	// limit, and validation only runs after the whole array is materialized.
	maxBytes := faqJSONMaxBytes()
	// The per-request cap bounds one body; this bounds how many are held at
	// once. Taken before the body is read, so a refused request never
	// allocates anything.
	admission, admitErr := admitFAQImport(maxBytes)
	if admitErr != nil {
		c.Error(admitErr)
		return
	}
	defer admission.release()
	limitJSONBody(c, maxBytes)

	// Read the (bounded) body once so the entry count can be checked before the
	// array is materialized. Binding straight into the payload would allocate
	// one struct per entry first, and 32 MiB of `{}` is millions of structs —
	// the byte cap bounds the request, not the decoded heap, and this endpoint
	// runs on hosts where that difference is the whole point.
	raw, readErr := io.ReadAll(c.Request.Body)
	if readErr != nil {
		logger.Error(ctx, "Failed to read FAQ upsert payload", readErr)
		if isRequestBodyTooLarge(readErr) {
			c.Error(errors.NewPayloadTooLargeError(faqImportTooLargeBodyMessage(maxBytes, faqUpsertMode(raw))))
			return
		}
		c.Error(errors.NewBadRequestError("请求参数不合法").WithDetails(readErr.Error()))
		return
	}

	maxEntries := faqImportMaxEntries()
	count, countErr := countJSONArrayEntries(raw, "entries", maxEntries)
	switch {
	case countErr == nil && count > maxEntries:
		logger.Warnf(ctx, "FAQ import rejected: at least %d entries exceeds the limit of %d", count, maxEntries)
		_ = c.Error(errors.NewBadRequestError(faqImportTooManyEntriesMessage(maxEntries, count, faqUpsertMode(raw))))
		return
	case countErr != nil && !stderrors.Is(countErr, errNoEntriesField):
		// The scan is the only thing bounding the decode that follows. Falling
		// through on a scan error would hand an unverified body to the decoder
		// and reintroduce the allocation the scan exists to prevent, so a body
		// whose entries cannot be counted is refused here. errNoEntriesField is
		// the one benign case: nothing to count, and the payload's own
		// required-field validation reports it.
		logger.Warnf(ctx, "FAQ import rejected: cannot count entries: %v", countErr)
		_ = c.Error(errors.NewBadRequestError("请求参数不合法").WithDetails(countErr.Error()))
		return
	}

	var req types.FAQBatchUpsertPayload
	if err := json.Unmarshal(raw, &req); err != nil {
		logger.Error(ctx, "Failed to bind FAQ upsert payload", err)
		if isRequestBodyTooLarge(err) {
			c.Error(errors.NewPayloadTooLargeError(faqImportTooLargeBodyMessage(maxBytes, faqUpsertMode(raw))))
			return
		}
		c.Error(errors.NewBadRequestError("请求参数不合法").WithDetails(err.Error()))
		return
	}

	// Go's decoder ignores the `binding` tags that ShouldBindJSON used to
	// enforce, so validate explicitly: without this, `mode` would accept any
	// string and be reported by the service as a business error rather than as
	// a malformed request.
	//
	// `entries`' own `required` tag is checked here too, but on its own it only
	// rejects a missing array: validator's `required` for a slice means
	// non-nil, so `"entries":[]` would pass it and reach the service, which
	// refuses empty imports anyway. Rejecting it here keeps the answer a 400
	// about the request instead of a business error about the import.
	if err := binding.Validator.ValidateStruct(&req); err != nil {
		logger.Warnf(ctx, "FAQ upsert payload failed validation: %v", err)
		c.Error(errors.NewBadRequestError("请求参数不合法").WithDetails(err.Error()))
		return
	}
	if len(req.Entries) == 0 {
		c.Error(errors.NewBadRequestError("请求参数不合法").WithDetails("entries must not be empty"))
		return
	}

	// The byte cap bounds what this request could allocate; this bounds what
	// the asynchronous import will do with it. Both are needed: a body well
	// under the byte cap can still carry far more entries than a batch is
	// meant to, and every downstream structure grows with the entry count.
	if len(req.Entries) > maxEntries {
		logger.Warnf(ctx, "FAQ import rejected: %d entries exceeds the limit of %d", len(req.Entries), maxEntries)
		_ = c.Error(errors.NewBadRequestError(secutils.FAQTooManyEntriesMessage(maxEntries, len(req.Entries), req.Mode, true)))
		return
	}

	taskID, err := h.knowledgeService.UpsertFAQEntries(ctx, kbID, &req)
	if err != nil {
		logger.ErrorWithFields(ctx, err, nil)
		c.Error(err)
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"data": gin.H{
			"task_id": taskID,
		},
	})
}

// CreateEntry godoc
// @Summary      创建单个FAQ条目
// @Description  同步创建单个FAQ条目
// @Tags         FAQ管理
// @Accept       json
// @Produce      json
// @Param        id       path      string                true  "知识库ID"  extensions(x-agent=knowledge_base_id)
// @Param        request  body      types.FAQEntryPayload true  "FAQ条目"
// @Success      200      {object}  handler.DataResponse{data=types.FAQEntry}  "创建的FAQ条目"
// @Failure      400      {object}  errors.AppError         "请求参数错误"
// @Failure      413       {object}  errors.AppError         "请求体超过 FAQ 字节预算（code 1011）"
// @Security     Bearer
// @Security     ApiKeyAuth
// @x-agent      {"id":"faq.create_entry","risk":"write","target":"knowledge_base.get","label":"name"}
// @x-agent-hint "Adds one FAQ entry. Questions already used by another entry are refused."
// @Router       /knowledge-bases/{id}/faq/entry [post]
func (h *FAQHandler) CreateEntry(c *gin.Context) {
	ctx := c.Request.Context()
	kbID := secutils.SanitizeForLog(c.Param("id"))

	var req types.FAQEntryPayload
	if !bindFAQJSON(c, &req) {
		return
	}

	entry, err := h.knowledgeService.CreateFAQEntry(ctx, kbID, &req)
	if err != nil {
		logger.ErrorWithFields(ctx, err, nil)
		c.Error(err)
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"data":    entry,
	})
}

// UpdateEntry godoc
// @Summary      更新FAQ条目
// @Description  更新指定的FAQ条目
// @Tags         FAQ管理
// @Accept       json
// @Produce      json
// @Param        id        path      string                true  "知识库ID"  extensions(x-agent=knowledge_base_id)
// @Param        entry_id  path      int                   true  "FAQ条目ID(seq_id)"  extensions(x-agent)
// @Param        request   body      types.FAQEntryPayload true  "FAQ条目"
// @Success      200       {object}  handler.DataResponse{data=types.FAQEntry}  "更新成功"
// @Failure      400       {object}  errors.AppError         "请求参数错误"
// @Failure      413       {object}  errors.AppError         "请求体超过 FAQ 字节预算（code 1011）"
// @Security     Bearer
// @Security     ApiKeyAuth
// @x-agent      {"id":"faq.update_entry","risk":"write","require_complete_target":true,"target":"faq.get_entry","label":"standard_question"}
// @x-agent-hint "Replaces the whole entry. Read it with faq.get_entry first and send every field, changed or not, or the rest is lost. Updates are refused if the current entry is truncated; use the FAQ editor for entries beyond the complete-read limits. To only add phrasings, use faq.add_similar_questions."
// @Router       /knowledge-bases/{id}/faq/entries/{entry_id} [put]
func (h *FAQHandler) UpdateEntry(c *gin.Context) {
	ctx := c.Request.Context()
	kbID := secutils.SanitizeForLog(c.Param("id"))

	var req types.FAQEntryPayload
	if !bindFAQJSON(c, &req) {
		return
	}

	entrySeqID, err := strconv.ParseInt(c.Param("entry_id"), 10, 64)
	if err != nil {
		c.Error(errors.NewBadRequestError("entry_id 必须是整数"))
		return
	}

	entry, err := h.knowledgeService.UpdateFAQEntry(ctx, kbID, entrySeqID, &req)
	if err != nil {
		logger.ErrorWithFields(ctx, err, nil)
		c.Error(err)
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"data":    entry,
	})
}

// UpdateEntryTagBatch godoc
// @Summary      批量更新FAQ标签
// @Description  批量更新FAQ条目的标签
// @Tags         FAQ管理
// @Accept       json
// @Produce      json
// @Param        id       path      string  true  "知识库ID"
// @Param        request  body      object  true  "标签更新请求"
// @Success      200      {object}  handler.SuccessResponse  "更新成功"
// @Failure      400      {object}  errors.AppError         "请求参数错误"
// @Failure      413       {object}  errors.AppError         "请求体超过 FAQ 字节预算（code 1011）"
// @Security     Bearer
// @Security     ApiKeyAuth
// @Router       /knowledge-bases/{id}/faq/entries/tags [put]
func (h *FAQHandler) UpdateEntryTagBatch(c *gin.Context) {
	ctx := c.Request.Context()
	kbID := secutils.SanitizeForLog(c.Param("id"))

	var req faqEntryTagBatchRequest
	if !bindFAQJSON(c, &req) {
		return
	}
	if err := h.knowledgeService.UpdateFAQEntryTagBatch(ctx, kbID, req.Updates); err != nil {
		logger.ErrorWithFields(ctx, err, nil)
		c.Error(err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"success": true,
	})
}

// UpdateEntryFieldsBatch godoc
// @Summary      批量更新FAQ字段
// @Description  批量更新FAQ条目的多个字段（is_enabled, is_recommended, tag_id）
// @Tags         FAQ管理
// @Accept       json
// @Produce      json
// @Param        id       path      string                        true  "知识库ID"
// @Param        request  body      types.FAQEntryFieldsBatchUpdate  true  "字段更新请求"
// @Success      200      {object}  handler.SuccessResponse        "更新成功"
// @Failure      400      {object}  errors.AppError               "请求参数错误"
// @Failure      413       {object}  errors.AppError         "请求体超过 FAQ 字节预算（code 1011）"
// @Security     Bearer
// @Security     ApiKeyAuth
// @Router       /knowledge-bases/{id}/faq/entries/fields [put]
func (h *FAQHandler) UpdateEntryFieldsBatch(c *gin.Context) {
	ctx := c.Request.Context()
	kbID := secutils.SanitizeForLog(c.Param("id"))

	var req types.FAQEntryFieldsBatchUpdate
	if !bindFAQJSON(c, &req) {
		return
	}
	if err := types.ValidateFAQEntryFieldsBatch(&req); err != nil {
		logger.Warnf(ctx, "FAQ entry fields batch rejected: %v", err)
		c.Error(errors.NewBadRequestError("请求参数不合法").WithDetails(err.Error()))
		return
	}
	if err := h.knowledgeService.UpdateFAQEntryFieldsBatch(ctx, kbID, &req); err != nil {
		logger.ErrorWithFields(ctx, err, nil)
		c.Error(err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"success": true,
	})
}

// DeleteEntries godoc
// @Summary      批量删除FAQ条目
// @Description  批量删除指定的FAQ条目
// @Tags         FAQ管理
// @Accept       json
// @Produce      json
// @Param        id       path      string  true  "知识库ID"  extensions(x-agent=knowledge_base_id)
// @Param        request  body      faqDeleteRequest  true  "要删除的FAQ ID列表(seq_id)"
// @Success      200      {object}  handler.SuccessResponse  "删除成功"
// @Failure      400      {object}  errors.AppError         "请求参数错误"
// @Failure      413       {object}  errors.AppError         "请求体超过 FAQ 字节预算（code 1011）"
// @Security     Bearer
// @Security     ApiKeyAuth
// @x-agent      {"id":"faq.delete_entries","risk":"destructive","target":"knowledge_base.get","label":"name","items":{"param":"entry_ids","target":"faq.get_entry","as":"entry_id","label":"standard_question"}}
// @x-agent-hint "Removes up to 20 FAQ entries. Cannot be undone; the confirmation lists every question."
// @Router       /knowledge-bases/{id}/faq/entries [delete]
func (h *FAQHandler) DeleteEntries(c *gin.Context) {
	ctx := c.Request.Context()
	kbID := secutils.SanitizeForLog(c.Param("id"))

	var req faqDeleteRequest
	if !bindFAQJSON(c, &req) {
		return
	}

	if err := h.knowledgeService.DeleteFAQEntries(ctx, kbID, req.IDs); err != nil {
		logger.ErrorWithFields(ctx, err, nil)
		c.Error(err)
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"success": true,
	})
}

// SearchFAQ godoc
// @Summary      搜索FAQ
// @Description  使用混合搜索在FAQ中搜索，支持两级优先级标签召回：first_priority_tag_ids优先级最高，second_priority_tag_ids次之
// @Tags         FAQ管理
// @Accept       json
// @Produce      json
// @Param        id       path      string                true  "知识库ID"
// @Param        request  body      types.FAQSearchRequest  true  "搜索请求"
// @Success      200      {object}  handler.DataResponse{data=[]types.FAQEntry}  "搜索结果"
// @Failure      400      {object}  errors.AppError         "请求参数错误"
// @Failure      413       {object}  errors.AppError         "请求体超过 FAQ 字节预算（code 1011）"
// @Security     Bearer
// @Security     ApiKeyAuth
// @Router       /knowledge-bases/{id}/faq/search [post]
func (h *FAQHandler) SearchFAQ(c *gin.Context) {
	ctx := c.Request.Context()
	kbID := secutils.SanitizeForLog(c.Param("id"))

	var req types.FAQSearchRequest
	if !bindFAQJSON(c, &req) {
		return
	}
	req.QueryText = secutils.SanitizeForLog(req.QueryText)
	if req.MatchCount <= 0 {
		req.MatchCount = 10
	}
	if req.MatchCount > 200 {
		req.MatchCount = 200
	}
	entries, err := h.knowledgeService.SearchFAQEntries(ctx, kbID, &req)
	if err != nil {
		logger.ErrorWithFields(ctx, err, nil)
		c.Error(err)
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"data":    entries,
	})
}

// ExportEntries godoc
// @Summary      导出FAQ条目
// @Description  将所有FAQ条目导出为 CSV（默认）或 JSON。?format=json 返回与 FAQEntryPayload 结构兼容的数组。
// @Tags         FAQ管理
// @Accept       json
// @Produce      text/csv
// @Produce      application/json
// @Param        id      path      string  true   "知识库ID"
// @Param        format  query     string  false  "导出格式：csv（默认）或 json"
// @Success      200     {file}    file    "导出文件"
// @Failure      400     {object}  errors.AppError  "请求参数错误"
// @Failure      429     {object}  errors.AppError  "服务器正在执行另一个导出（带 Retry-After）"
// @Security     Bearer
// @Security     ApiKeyAuth
// @Router       /knowledge-bases/{id}/faq/entries/export [get]
func (h *FAQHandler) ExportEntries(c *gin.Context) {
	ctx := c.Request.Context()
	kbID := secutils.SanitizeForLog(c.Param("id"))
	format := strings.ToLower(strings.TrimSpace(c.Query("format")))

	// Both formats build the whole knowledge base in memory; see the gate's
	// own comment for why only one runs at a time.
	if busy, release := admitFAQExport(); busy != nil {
		c.Error(busy)
		return
	} else {
		defer release()
	}

	if format == "json" {
		jsonData, err := h.knowledgeService.ExportFAQEntriesJSON(ctx, kbID)
		if err != nil {
			logger.ErrorWithFields(ctx, err, nil)
			c.Error(err)
			return
		}
		c.Header("Content-Type", "application/json; charset=utf-8")
		c.Header("Content-Disposition", "attachment; filename=faq_export.json")
		c.Data(http.StatusOK, "application/json; charset=utf-8", jsonData)
		return
	}

	csvData, err := h.knowledgeService.ExportFAQEntries(ctx, kbID)
	if err != nil {
		logger.ErrorWithFields(ctx, err, nil)
		c.Error(err)
		return
	}

	// Set response headers for CSV download
	c.Header("Content-Type", "text/csv; charset=utf-8")
	c.Header("Content-Disposition", "attachment; filename=faq_export.csv")
	// Add BOM for Excel compatibility with UTF-8
	bom := []byte{0xEF, 0xBB, 0xBF}
	c.Data(http.StatusOK, "text/csv; charset=utf-8", append(bom, csvData...))
}

// GetEntry godoc
// @Summary      获取FAQ条目详情
// @Description  根据ID获取单个FAQ条目的详情
// @Tags         FAQ管理
// @Accept       json
// @Produce      json
// @Param        id        path      string  true  "知识库ID"  extensions(x-agent=knowledge_base_id)
// @Param        entry_id  path      int     true  "FAQ条目ID(seq_id)"  extensions(x-agent)
// @Success      200       {object}  handler.DataResponse{data=types.FAQEntry}  "FAQ条目详情"
// @Failure      400       {object}  errors.AppError         "请求参数错误"
// @Failure      404       {object}  errors.AppError         "条目不存在"
// @Security     Bearer
// @Security     ApiKeyAuth
// @x-agent      {"id":"faq.get_entry","risk":"read"}
// @Router       /knowledge-bases/{id}/faq/entries/{entry_id} [get]
func (h *FAQHandler) GetEntry(c *gin.Context) {
	ctx := c.Request.Context()
	kbID := secutils.SanitizeForLog(c.Param("id"))

	entrySeqID, err := strconv.ParseInt(c.Param("entry_id"), 10, 64)
	if err != nil {
		c.Error(errors.NewBadRequestError("entry_id 必须是整数"))
		return
	}

	entry, err := h.knowledgeService.GetFAQEntry(ctx, kbID, entrySeqID)
	if err != nil {
		logger.ErrorWithFields(ctx, err, nil)
		c.Error(err)
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"data":    entry,
	})
}

// GetImportProgress godoc
// @Summary      获取FAQ导入进度
// @Description  获取FAQ导入任务的进度
// @Description  task_id 必须带有创建任务时内嵌的空间租户段与毫秒时间戳段；解析不出这两段的 id 返回 400 invalid task ID，内嵌租户与调用方空间不一致的 id 返回 404。
// @Tags         FAQ管理
// @Accept       json
// @Produce      json
// @Param        task_id  path      string  true  "任务ID"
// @Success      200      {object}  handler.DataResponse{data=types.FAQImportProgress}  "导入进度"
// @Failure      400      {object}  errors.AppError         "任务ID格式无效"
// @Failure      404      {object}  errors.AppError         "任务不存在"
// @Security     Bearer
// @Security     ApiKeyAuth
// @Router       /faq/import/progress/{task_id} [get]
func (h *FAQHandler) GetImportProgress(c *gin.Context) {
	ctx := c.Request.Context()
	taskID := secutils.SanitizeForLog(c.Param("task_id"))
	if err := requireTaskProgressTenant(ctx, taskID); err != nil {
		c.Error(err)
		return
	}

	progress, err := h.knowledgeService.GetFAQImportProgress(ctx, taskID)
	if err != nil {
		logger.ErrorWithFields(ctx, err, nil)
		c.Error(err)
		return
	}
	// The instance id and enqueue time are the server's fencing identity for a
	// run; clients address a task by task_id alone. Trim them from the response
	// copy rather than the record, which still needs both for renewals.
	trimmed := *progress
	trimmed.InstanceID = ""
	trimmed.EnqueuedAt = 0

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"data":    &trimmed,
	})
}

// UpdateLastImportResultDisplayStatus godoc
// @Summary      更新FAQ最后一次导入结果显示状态
// @Description  更新FAQ知识库导入结果统计卡片的显示或隐藏状态
// @Tags         FAQ管理
// @Accept       json
// @Produce      json
// @Param        id      path      string                                         true  "知识库ID"
// @Param        request body      updateLastFAQImportResultDisplayStatusRequest  true  "状态更新请求"
// @Success      200     {object}  handler.SuccessResponse                         "更新成功"
// @Failure      400     {object}  errors.AppError                                "请求参数错误"
// @Failure      404     {object}  errors.AppError                                "知识库不存在或无导入记录"
// @Failure      413       {object}  errors.AppError         "请求体超过 FAQ 字节预算（code 1011）"
// @Security     Bearer
// @Security     ApiKeyAuth
// @Router       /knowledge-bases/{id}/faq/import/last-result/display [put]
func (h *FAQHandler) UpdateLastImportResultDisplayStatus(c *gin.Context) {
	ctx := c.Request.Context()
	kbID := secutils.SanitizeForLog(c.Param("id"))

	var req updateLastFAQImportResultDisplayStatusRequest
	if !bindFAQJSON(c, &req) {
		return
	}

	if err := h.knowledgeService.UpdateLastFAQImportResultDisplayStatus(ctx, kbID, req.DisplayStatus); err != nil {
		logger.ErrorWithFields(ctx, err, nil)
		c.Error(err)
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"success": true,
	})
}

// AddSimilarQuestions godoc
// @Summary      添加相似问
// @Description  向指定的FAQ条目添加相似问题
// @Tags         FAQ管理
// @Accept       json
// @Produce      json
// @Param        id        path      string                      true  "知识库ID"  extensions(x-agent=knowledge_base_id)
// @Param        entry_id  path      int                         true  "FAQ条目ID(seq_id)"  extensions(x-agent)
// @Param        request   body      addSimilarQuestionsRequest  true  "相似问列表"
// @Success      200       {object}  handler.DataResponse{data=types.FAQEntry}      "更新后的FAQ条目"
// @Failure      400       {object}  errors.AppError             "请求参数错误"
// @Failure      404       {object}  errors.AppError             "条目不存在"
// @Failure      413       {object}  errors.AppError         "请求体超过 FAQ 字节预算（code 1011）"
// @Security     Bearer
// @Security     ApiKeyAuth
// @x-agent      {"id":"faq.add_similar_questions","risk":"write","target":"faq.get_entry","label":"standard_question"}
// @x-agent-hint "Adds phrasings to an entry and keeps everything else."
// @Router       /knowledge-bases/{id}/faq/entries/{entry_id}/similar-questions [post]
func (h *FAQHandler) AddSimilarQuestions(c *gin.Context) {
	ctx := c.Request.Context()
	kbID := secutils.SanitizeForLog(c.Param("id"))

	entrySeqID, err := strconv.ParseInt(c.Param("entry_id"), 10, 64)
	if err != nil {
		c.Error(errors.NewBadRequestError("entry_id 必须是整数"))
		return
	}

	var req addSimilarQuestionsRequest
	if !bindFAQJSON(c, &req) {
		return
	}

	entry, err := h.knowledgeService.AddSimilarQuestions(ctx, kbID, entrySeqID, req.SimilarQuestions)
	if err != nil {
		logger.ErrorWithFields(ctx, err, nil)
		c.Error(err)
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"data":    entry,
	})
}
