package handler

import (
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
)

// ContentApprovalHandler serves the approval center: request lists, details,
// attachments and the review actions. All routes are JWT-only — API keys are
// not valid reviewers.
type ContentApprovalHandler struct {
	approvalService interfaces.ContentApprovalService
	fileSvc         interfaces.FileService
}

// NewContentApprovalHandler constructs the handler.
func NewContentApprovalHandler(
	approvalService interfaces.ContentApprovalService,
	fileSvc interfaces.FileService,
) *ContentApprovalHandler {
	return &ContentApprovalHandler{approvalService: approvalService, fileSvc: fileSvc}
}

// approvalListResponse is the list envelope.
type approvalListResponse struct {
	Success bool                      `json:"success"`
	Data    *types.ApprovalListResult `json:"data"`
}

// approvalDetailResponse is the detail envelope.
type approvalDetailResponse struct {
	Success bool                     `json:"success"`
	Data    *types.KBApprovalRequest `json:"data"`
}

// approvalActionResponse wraps review mutations.
type approvalActionResponse struct {
	Success bool                     `json:"success"`
	Data    *types.KBApprovalRequest `json:"data"`
}

// List godoc
// @Summary      审批申请列表
// @Description  box=pending 待我审批；box=submitted 我的提交；box=records 审批记录（有审批权者）。支持知识库、状态、操作类型、关键字、时间范围与分页。
// @Tags         审批中心
// @Produce      json
// @Param        box               query string false "pending | submitted | records"
// @Param        knowledge_base_id query string false "知识库ID"
// @Param        status            query string false "状态"
// @Param        operation         query string false "操作类型"
// @Param        batch_id          query string false "批次ID"
// @Param        keyword           query string false "关键字"
// @Param        start_time        query string false "开始时间 RFC3339"
// @Param        end_time          query string false "结束时间 RFC3339"
// @Param        page              query int    false "页码，默认1"
// @Param        page_size         query int    false "页大小，默认20"
// @Success      200  {object}  approvalListResponse
// @Security     Bearer
// @Router       /approvals [get]
func (h *ContentApprovalHandler) List(c *gin.Context) {
	ctx := c.Request.Context()
	box := c.Query("box")
	if box == "" {
		// The dedicated box paths (/pending, /submitted, /records) imply the
		// box; the bare collection defaults to the reviewer history.
		switch c.FullPath() {
		case "/api/v1/approvals/pending":
			box = "pending"
		case "/api/v1/approvals/submitted":
			box = "submitted"
		case "/api/v1/approvals/records", "/api/v1/approvals":
			box = "records"
		default:
			box = "pending"
		}
	}
	q := &types.ApprovalListQuery{
		Box:             box,
		KnowledgeBaseID: c.Query("knowledge_base_id"),
		Status:          c.Query("status"),
		Operation:       c.Query("operation"),
		BatchID:         c.Query("batch_id"),
		Keyword:         c.Query("keyword"),
	}
	if v, err := strconv.Atoi(c.DefaultQuery("page", "1")); err == nil {
		q.Page = v
	}
	if v, err := strconv.Atoi(c.DefaultQuery("page_size", "20")); err == nil {
		q.PageSize = v
	}
	if v, err := time.Parse(time.RFC3339, c.Query("start_time")); err == nil {
		q.StartTime = &v
	}
	if v, err := time.Parse(time.RFC3339, c.Query("end_time")); err == nil {
		q.EndTime = &v
	}
	result, err := h.approvalService.List(ctx, q)
	if err != nil {
		respondApprovalError(c, err)
		return
	}
	c.JSON(http.StatusOK, approvalListResponse{Success: true, Data: result})
}

// GetRequest godoc
// @Summary      审批申请详情
// @Description  返回申请的完整内容，含待执行参数与原内容快照。
// @Tags         审批中心
// @Produce      json
// @Param        id path string true "申请ID"
// @Success      200  {object}  approvalDetailResponse
// @Security     Bearer
// @Router       /approvals/{id} [get]
func (h *ContentApprovalHandler) GetRequest(c *gin.Context) {
	ctx := c.Request.Context()
	req, err := h.approvalService.GetRequest(ctx, c.Param("id"))
	if err != nil {
		respondApprovalError(c, err)
		return
	}
	c.JSON(http.StatusOK, approvalDetailResponse{Success: true, Data: req})
}

// Approve godoc
// @Summary      通过审批
// @Description  将 Pending 申请标记为通过并调度正式执行。禁止自审。
// @Tags         审批中心
// @Accept       json
// @Produce      json
// @Param        id      path string true "申请ID"
// @Param        body    body types.ApprovalReviewRequest false "审批意见（可选）"
// @Success      200  {object}  approvalActionResponse
// @Security     Bearer
// @Router       /approvals/{id}/approve [post]
func (h *ContentApprovalHandler) Approve(c *gin.Context) {
	body := readApprovalComment(c)
	req, err := h.approvalService.Approve(c.Request.Context(), c.Param("id"), body)
	if err != nil {
		respondApprovalError(c, err)
		return
	}
	c.JSON(http.StatusOK, approvalActionResponse{Success: true, Data: req})
}

// Reject godoc
// @Summary      驳回审批
// @Description  驳回 Pending 申请；必须填写审批意见。
// @Tags         审批中心
// @Accept       json
// @Produce      json
// @Param        id      path string true "申请ID"
// @Param        body    body types.ApprovalReviewRequest true "审批意见（必填）"
// @Success      200  {object}  approvalActionResponse
// @Security     Bearer
// @Router       /approvals/{id}/reject [post]
func (h *ContentApprovalHandler) Reject(c *gin.Context) {
	body := readApprovalComment(c)
	req, err := h.approvalService.Reject(c.Request.Context(), c.Param("id"), body)
	if err != nil {
		respondApprovalError(c, err)
		return
	}
	c.JSON(http.StatusOK, approvalActionResponse{Success: true, Data: req})
}

// Cancel godoc
// @Summary      撤回申请
// @Description  申请人撤回自己的 Pending 申请。
// @Tags         审批中心
// @Produce      json
// @Param        id path string true "申请ID"
// @Success      200  {object}  approvalActionResponse
// @Security     Bearer
// @Router       /approvals/{id}/cancel [post]
func (h *ContentApprovalHandler) Cancel(c *gin.Context) {
	req, err := h.approvalService.Cancel(c.Request.Context(), c.Param("id"))
	if err != nil {
		respondApprovalError(c, err)
		return
	}
	c.JSON(http.StatusOK, approvalActionResponse{Success: true, Data: req})
}

// Retry godoc
// @Summary      重试失败申请
// @Description  对执行失败（Failed）的申请重新调度执行。
// @Tags         审批中心
// @Produce      json
// @Param        id path string true "申请ID"
// @Success      200  {object}  approvalActionResponse
// @Security     Bearer
// @Router       /approvals/{id}/retry [post]
func (h *ContentApprovalHandler) Retry(c *gin.Context) {
	req, err := h.approvalService.Retry(c.Request.Context(), c.Param("id"))
	if err != nil {
		respondApprovalError(c, err)
		return
	}
	c.JSON(http.StatusOK, approvalActionResponse{Success: true, Data: req})
}

// BatchReview godoc
// @Summary      批量审批
// @Description  批量通过或驳回多条 Pending 申请。action = approve | reject，驳回时 comment 必填。
// @Tags         审批中心
// @Accept       json
// @Produce      json
// @Param        body body types.BatchReviewRequest true "ids + action(approve|reject) + comment"
// @Success      200  {object}  map[string]interface{}
// @Security     Bearer
// @Router       /approvals/batch-review [post]
func (h *ContentApprovalHandler) BatchReview(c *gin.Context) {
	var body types.BatchReviewRequest
	if err := c.ShouldBindJSON(&body); err != nil {
		c.Error(errors.NewBadRequestError("请求参数错误: " + err.Error()))
		return
	}
	res, err := h.approvalService.BatchReview(c.Request.Context(), body.IDs, body.Action, body.Comment)
	if err != nil && (res == nil || len(res.Succeeded) == 0) {
		respondApprovalError(c, err)
		return
	}
	if err != nil {
		// Partial success: return result with error info.
		c.JSON(http.StatusOK, gin.H{
			"success": true,
			"data":    res,
			"message": err.Error(),
		})
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": res})
}

// PendingCount godoc
// PendingCount godoc
// @Summary      待审批数量
// @Description  当前用户可审批的 Pending 申请数量，用于菜单角标。
// @Tags         审批中心
// @Produce      json
// @Success      200  {object}  map[string]interface{}
// @Security     Bearer
// @Router       /approvals/pending-count [get]
func (h *ContentApprovalHandler) PendingCount(c *gin.Context) {
	count, err := h.approvalService.PendingCount(c.Request.Context())
	if err != nil {
		respondApprovalError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": gin.H{"count": count}})
}

// Stats godoc
// @Summary      审批统计
// @Description  审批中心统计卡片：状态分布、通过率、平均审批时长。
// @Tags         审批中心
// @Produce      json
// @Param        window_days query int false "统计窗口天数，默认30"
// @Success      200  {object}  map[string]interface{}
// @Security     Bearer
// @Router       /approvals/stats [get]
func (h *ContentApprovalHandler) Stats(c *gin.Context) {
	windowDays := 0
	if v, err := strconv.Atoi(c.DefaultQuery("window_days", "30")); err == nil {
		windowDays = v
	}
	stats, err := h.approvalService.Stats(c.Request.Context(), windowDays)
	if err != nil {
		respondApprovalError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": stats})
}

// ListAttachments godoc
// @Summary      审批附件列表
// @Description  返回申请的暂存附件元数据（申请人与审批人可见）。
// @Tags         审批中心
// @Produce      json
// @Param        id path string true "申请ID"
// @Success      200  {object}  map[string]interface{}
// @Security     Bearer
// @Router       /approvals/{id}/attachments [get]
func (h *ContentApprovalHandler) ListAttachments(c *gin.Context) {
	atts, err := h.approvalService.ListAttachments(c.Request.Context(), c.Param("id"))
	if err != nil {
		respondApprovalError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": atts})
}

// DownloadAttachment godoc
// @Summary      下载审批附件
// @Description  下载暂存的审批附件；申请人与审批人可见。
// @Tags         审批中心
// @Produce      octet-stream
// @Param        id             path string true "申请ID"
// @Param        attachment_id  path string true "附件ID"
// @Success      200  {file} file
// @Security     Bearer
// @Router       /approvals/{id}/attachments/{attachment_id} [get]
func (h *ContentApprovalHandler) DownloadAttachment(c *gin.Context) {
	ctx := c.Request.Context()
	att, err := h.approvalService.GetAttachmentFile(ctx, c.Param("id"), c.Param("attachment_id"))
	if err != nil {
		respondApprovalError(c, err)
		return
	}
	rc, err := h.fileSvc.GetFile(ctx, att.StorageKey)
	if err != nil {
		c.Error(errors.NewNotFoundError("附件文件不可用"))
		return
	}
	defer rc.Close()
	filename := att.OriginalFilename
	if filename == "" {
		filename = "attachment"
	}
	c.Header("Content-Disposition", `attachment; filename="`+filename+`"`)
	if att.MimeType != "" {
		c.Header("Content-Type", att.MimeType)
	}
	c.Status(http.StatusOK)
	_, _ = io.Copy(c.Writer, rc)
}

// readApprovalComment binds the optional review comment body.
func readApprovalComment(c *gin.Context) string {
	var body types.ApprovalReviewRequest
	if err := c.ShouldBindJSON(&body); err != nil {
		return ""
	}
	return body.Comment
}

// respondApprovalError maps service errors onto HTTP responses.
func respondApprovalError(c *gin.Context, err error) {
	logger.Warnf(c.Request.Context(), "approval handler error: %v", err)
	c.Error(err)
}

// respondApprovalRequired renders the doc-specified compatible wrapper for
// mutations that became pending approval requests instead of executing.
func respondApprovalRequired(c *gin.Context, requestID, batchID string) {
	respondApprovalRequiredWithStatus(c, requestID, batchID, types.ApprovalStatusPending)
}

// respondApprovalRequiredWithStatus renders the approval wrapper; status is
// "approved" for auto-approved submissions (the applicant holds review rights).
func respondApprovalRequiredWithStatus(c *gin.Context, requestID, batchID, status string) {
	message := "变更已提交，审批通过后生效"
	if status == types.ApprovalStatusApproved {
		message = "提交人具备审批权限，已自动通过并执行"
	}
	data := gin.H{
		"approval_required":   true,
		"approval_request_id": requestID,
		"status":              status,
		"message":             message,
	}
	if batchID != "" {
		data["approval_batch_id"] = batchID
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": data})
}

// tryRespondApprovalRequired inspects a service error; when it is the approval
// gate's "converted into a request" signal it renders the approval response
// and returns true (handler should stop).
func tryRespondApprovalRequired(c *gin.Context, err error) bool {
	requestID, batchID, status, ok := errors.ApprovalRequiredDetails(err)
	if !ok {
		return false
	}
	respondApprovalRequiredWithStatus(c, requestID, batchID, status)
	return true
}
