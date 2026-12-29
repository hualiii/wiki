package handler

import (
	"net/http"

	"github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
)

// SynonymHandler handles HTTP requests for tenant-level synonym group CRUD
// and the query-expansion match preview.
type SynonymHandler struct {
	service interfaces.SynonymService
}

// NewSynonymHandler creates a new synonym handler
func NewSynonymHandler(service interfaces.SynonymService) *SynonymHandler {
	return &SynonymHandler{service: service}
}

// --- request DTOs ---

// CreateSynonymGroupRequest defines the request body for creating a group.
type CreateSynonymGroupRequest struct {
	Terms       []string `json:"terms" binding:"required"`
	Description string   `json:"description"`
	Enabled     *bool    `json:"enabled"`
}

// UpdateSynonymGroupRequest defines the request body for updating a group.
// Nil fields keep the stored value; terms must be complete on every update.
type UpdateSynonymGroupRequest struct {
	Terms       []string `json:"terms"`
	Description *string  `json:"description"`
	Enabled     *bool    `json:"enabled"`
}

// MatchSynonymGroupsRequest defines the request body for the match preview.
type MatchSynonymGroupsRequest struct {
	Query string `json:"query" binding:"required"`
}

// --- helpers ---

// getTenantID extracts tenant ID from gin context (set by auth middleware).
func (h *SynonymHandler) getTenantID(c *gin.Context) uint64 {
	return c.GetUint64(types.TenantIDContextKey.String())
}

// --- endpoints ---

// ListSynonymGroups lists all synonym groups of the workspace.
// @Summary      获取同义词组列表
// @Tags         同义词
// @Success      200 {object} object
// @Router       /synonyms [get]
func (h *SynonymHandler) ListSynonymGroups(c *gin.Context) {
	ctx := c.Request.Context()
	groups, err := h.service.ListGroups(ctx)
	if err != nil {
		logger.Errorf(ctx, "Failed to list synonym groups: %v", err)
		c.Error(errors.NewInternalServerError(err.Error()))
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": groups})
}

// CreateSynonymGroup creates a new synonym group.
// @Summary      创建同义词组
// @Tags         同义词
// @Success      201 {object} object
// @Router       /synonyms [post]
func (h *SynonymHandler) CreateSynonymGroup(c *gin.Context) {
	ctx := c.Request.Context()

	var req CreateSynonymGroupRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(errors.NewBadRequestError(err.Error()))
		return
	}

	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	group := &types.SynonymGroup{
		Terms:       types.SynonymTerms(req.Terms),
		Description: req.Description,
		Enabled:     enabled,
	}

	created, err := h.service.CreateGroup(ctx, group)
	if err != nil {
		logger.Warnf(ctx, "Failed to create synonym group: %v", err)
		c.Error(err)
		return
	}
	c.JSON(http.StatusCreated, gin.H{"success": true, "data": created})
}

// UpdateSynonymGroup updates an existing synonym group.
// @Summary      更新同义词组
// @Tags         同义词
// @Success      200 {object} object
// @Router       /synonyms/{id} [put]
func (h *SynonymHandler) UpdateSynonymGroup(c *gin.Context) {
	ctx := c.Request.Context()
	tenantID := h.getTenantID(c)

	var req UpdateSynonymGroupRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(errors.NewBadRequestError(err.Error()))
		return
	}

	var terms types.SynonymTerms
	if req.Terms != nil {
		terms = types.SynonymTerms(req.Terms)
	}
	group, err := h.service.UpdateGroup(ctx, tenantID, c.Param("id"), terms, req.Description, req.Enabled)
	if err != nil {
		logger.Warnf(ctx, "Failed to update synonym group %s: %v", c.Param("id"), err)
		c.Error(err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": group})
}

// DeleteSynonymGroup soft-deletes a synonym group.
// @Summary      删除同义词组
// @Tags         同义词
// @Success      200 {object} object
// @Router       /synonyms/{id} [delete]
func (h *SynonymHandler) DeleteSynonymGroup(c *gin.Context) {
	ctx := c.Request.Context()
	tenantID := h.getTenantID(c)

	if err := h.service.DeleteGroup(ctx, tenantID, c.Param("id")); err != nil {
		logger.Warnf(ctx, "Failed to delete synonym group %s: %v", c.Param("id"), err)
		c.Error(err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": gin.H{"id": c.Param("id")}})
}

// MatchSynonymGroups previews which groups a query hits and how it expands.
// @Summary      同义词试匹配
// @Tags         同义词
// @Success      200 {object} object
// @Router       /synonyms/match [post]
func (h *SynonymHandler) MatchSynonymGroups(c *gin.Context) {
	ctx := c.Request.Context()

	var req MatchSynonymGroupsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(errors.NewBadRequestError(err.Error()))
		return
	}

	matched, expanded, err := h.service.MatchGroups(ctx, req.Query)
	if err != nil {
		logger.Warnf(ctx, "Failed to match synonym groups: %v", err)
		c.Error(err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"data": gin.H{
			"matched_groups": matched,
			"expanded_query": expanded,
		},
	})
}
