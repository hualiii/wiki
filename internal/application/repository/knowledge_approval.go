package repository

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Tencent/WeKnora/internal/database/dialect"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"gorm.io/gorm"
)

// knowledgeApprovalRepository stores content-approval requests and staged
// attachments. Guarded status transitions keep concurrent reviewers and
// retried workers from double-applying.
type knowledgeApprovalRepository struct {
	db *gorm.DB
}

// NewKnowledgeApprovalRepository constructs the repository backed by the
// shared GORM connection.
func NewKnowledgeApprovalRepository(db *gorm.DB) interfaces.KnowledgeApprovalRepository {
	return &knowledgeApprovalRepository{db: db}
}

// listLimitMax caps page sizes regardless of caller input.
const listLimitMax = 200

// Create inserts one approval request. An idempotency-key collision is
// reported as gorm.ErrDuplicatedKey (callers map it to a 409).
func (r *knowledgeApprovalRepository) Create(ctx context.Context, req *types.KBApprovalRequest) error {
	return r.db.WithContext(ctx).Create(req).Error
}

// Delete removes one request row (used to roll back a failed submission so
// no pending request lingers without its staged attachment).
func (r *knowledgeApprovalRepository) Delete(ctx context.Context, id string) error {
	return r.db.WithContext(ctx).Where("id = ?", id).Delete(&types.KBApprovalRequest{}).Error
}

// GetByID loads one request; caller is responsible for authorisation.
func (r *knowledgeApprovalRepository) GetByID(ctx context.Context, id string) (*types.KBApprovalRequest, error) {
	var req types.KBApprovalRequest
	if err := r.db.WithContext(ctx).Where("id = ?", id).First(&req).Error; err != nil {
		return nil, err
	}
	return &req, nil
}

// listFilter applies the shared filter set for list/count queries. The
// eligibility scope is explicit: tenantAdmin bypasses the KB allow-list,
// otherwise eligibleKBIDs constrains the KB set (empty = nothing visible).
func (r *knowledgeApprovalRepository) listFilter(ctx context.Context, q *types.ApprovalListQuery, eligibleKBIDs []string, tenantAdmin bool) *gorm.DB {
	tx := r.db.WithContext(ctx).Model(&types.KBApprovalRequest{})
	switch q.Box {
	case "submitted":
		tx = tx.Where("applicant_user_id = ?", q.UserID)
		// Applicants see requests they filed from any tenant, but records
		// still stay scoped to the workspace the caller is browsing.
		if q.TenantID > 0 {
			tx = tx.Where("(tenant_id = ? OR applicant_tenant_id = ?)", q.TenantID, q.TenantID)
		}
	case "pending":
		tx = tx.Where("status = ?", types.ApprovalStatusPending).
			Where("applicant_user_id <> ?", q.UserID)
		if !tenantAdmin {
			if len(eligibleKBIDs) == 0 {
				return tx.Where("1 = 0")
			}
			tx = tx.Where("knowledge_base_id IN ?", eligibleKBIDs)
		}
		if q.TenantID > 0 {
			tx = tx.Where("tenant_id = ?", q.TenantID)
		}
	default: // records: workspace-wide history for reviewers
		if !tenantAdmin {
			if len(eligibleKBIDs) == 0 {
				return tx.Where("1 = 0")
			}
			tx = tx.Where("knowledge_base_id IN ?", eligibleKBIDs)
		}
		if q.TenantID > 0 {
			tx = tx.Where("tenant_id = ?", q.TenantID)
		}
	}
	if q.KnowledgeBaseID != "" {
		tx = tx.Where("knowledge_base_id = ?", q.KnowledgeBaseID)
	}
	if q.Status != "" {
		tx = tx.Where("status = ?", q.Status)
	}
	if q.Operation != "" {
		tx = tx.Where("operation = ?", q.Operation)
	}
	if q.BatchID != "" {
		tx = tx.Where("batch_id = ?", q.BatchID)
	}
	if q.ApplicantUserID != "" {
		tx = tx.Where("applicant_user_id = ?", q.ApplicantUserID)
	}
	if q.Keyword != "" {
		like := "%" + escapeLikeKeyword(q.Keyword) + "%"
		op := "ILIKE"
		if dialect.IsSQLite(r.db) {
			op = "LIKE"
		}
		tx = tx.Where(
			fmt.Sprintf("(target_title_snapshot %s ? ESCAPE '%s' OR reason %s ? OR folder_path %s ?)", op, likeEscapeChar, op, op),
			like, like, like)
	}
	if q.StartTime != nil {
		tx = tx.Where("created_at >= ?", *q.StartTime)
	}
	if q.EndTime != nil {
		tx = tx.Where("created_at <= ?", *q.EndTime)
	}
	return tx
}

// List returns one page of requests, newest first.
func (r *knowledgeApprovalRepository) List(ctx context.Context, q *types.ApprovalListQuery, eligibleKBIDs []string, tenantAdmin bool) (*types.ApprovalListResult, error) {
	if q.Page < 1 {
		q.Page = 1
	}
	if q.PageSize < 1 {
		q.PageSize = 20
	}
	if q.PageSize > listLimitMax {
		q.PageSize = listLimitMax
	}
	result := &types.ApprovalListResult{Page: q.Page, PageSize: q.PageSize}

	base := r.listFilter(ctx, q, eligibleKBIDs, tenantAdmin)
	if err := base.Count(&result.Total).Error; err != nil {
		return nil, err
	}
	if result.Total == 0 {
		return result, nil
	}
	if err := base.Order("created_at DESC").Limit(q.PageSize).Offset((q.Page - 1) * q.PageSize).
		Find(&result.Items).Error; err != nil {
		return nil, err
	}
	return result, nil
}

// FindOpenByBatch returns the still-pending merged request for a batch token
// (folder / multi-select uploads append their files into one request).
func (r *knowledgeApprovalRepository) FindOpenByBatch(ctx context.Context, kbID, batchID, applicantUserID string) (*types.KBApprovalRequest, error) {
	var req types.KBApprovalRequest
	err := r.db.WithContext(ctx).
		Where("knowledge_base_id = ? AND batch_id = ? AND applicant_user_id = ? AND status = ?",
			kbID, batchID, applicantUserID, types.ApprovalStatusPending).
		Order("created_at ASC").First(&req).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &req, nil
}

// UpdatePayload replaces the payload JSON of one request (merge-append path).
func (r *knowledgeApprovalRepository) UpdatePayload(ctx context.Context, id string, payload types.JSON) error {
	return r.db.WithContext(ctx).Model(&types.KBApprovalRequest{}).
		Where("id = ?", id).
		Updates(map[string]any{"payload": payload, "updated_at": time.Now().UTC()}).Error
}

// CountOpenByKnowledge counts open requests targeting one document, optionally
// excluding one request (e.g. the one being retried).
func (r *knowledgeApprovalRepository) CountOpenByKnowledge(ctx context.Context, kbID, knowledgeID, excludeID string) (int64, error) {
	tx := r.db.WithContext(ctx).Model(&types.KBApprovalRequest{}).
		Where("knowledge_base_id = ? AND target_knowledge_id = ?", kbID, knowledgeID).
		Where("status IN ?", []string{types.ApprovalStatusPending, types.ApprovalStatusApproved, types.ApprovalStatusApplying})
	if excludeID != "" {
		tx = tx.Where("id <> ?", excludeID)
	}
	var count int64
	err := tx.Count(&count).Error
	return count, err
}

// CountPendingForApproval counts pending requests the user could review.
func (r *knowledgeApprovalRepository) CountPendingForApproval(ctx context.Context, tenantID uint64, eligibleKBIDs []string, tenantAdmin bool, userID string) (int64, error) {
	tx := r.db.WithContext(ctx).Model(&types.KBApprovalRequest{}).
		Where("status = ?", types.ApprovalStatusPending).
		Where("applicant_user_id <> ?", userID)
	if !tenantAdmin {
		if len(eligibleKBIDs) == 0 {
			return 0, nil
		}
		tx = tx.Where("knowledge_base_id IN ?", eligibleKBIDs)
	}
	if tenantID > 0 {
		tx = tx.Where("tenant_id = ?", tenantID)
	}
	var count int64
	err := tx.Count(&count).Error
	return count, err
}

// UpdateStatus performs the guarded transition patching extra columns. The
// guard (id, fromStatus) makes concurrent decisions idempotent: only the first
// wins, the second gets gorm.ErrRecordNotFound.
func (r *knowledgeApprovalRepository) UpdateStatus(ctx context.Context, id, fromStatus, toStatus string, patch *types.KBApprovalRequest) error {
	updates := map[string]any{"status": toStatus, "updated_at": time.Now().UTC()}
	if patch != nil {
		if patch.ReviewerUserID != "" {
			updates["reviewer_user_id"] = patch.ReviewerUserID
		}
		if patch.ReviewComment != "" {
			updates["review_comment"] = patch.ReviewComment
		}
		if patch.ReviewedAt != nil {
			updates["reviewed_at"] = *patch.ReviewedAt
		}
		if patch.AppliedAt != nil {
			updates["applied_at"] = *patch.AppliedAt
		}
		if patch.FailedAt != nil {
			updates["failed_at"] = *patch.FailedAt
		}
		if patch.ResultKnowledgeID != "" {
			updates["result_knowledge_id"] = patch.ResultKnowledgeID
		}
		if patch.FailureCode != "" {
			updates["failure_code"] = patch.FailureCode
		}
		if patch.FailureMessage != "" {
			updates["failure_message"] = patch.FailureMessage
		}
		if patch.DueAt != nil {
			updates["due_at"] = *patch.DueAt
		}
	}
	tx := r.db.WithContext(ctx).Model(&types.KBApprovalRequest{}).
		Where("id = ? AND status = ?", id, fromStatus)
	res := tx.Updates(updates)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return gorm.ErrRecordNotFound
	}
	return nil
}

// ListApprovedUnqueued returns approved requests older than staleAfter —
// candidates whose apply enqueue may have been lost.
func (r *knowledgeApprovalRepository) ListApprovedUnqueued(ctx context.Context, olderThan time.Time, limit int) ([]*types.KBApprovalRequest, error) {
	var rows []*types.KBApprovalRequest
	err := r.db.WithContext(ctx).
		Where("status = ? AND updated_at < ?", types.ApprovalStatusApproved, olderThan).
		Order("created_at ASC").Limit(limit).Find(&rows).Error
	return rows, err
}

// ListStuckApplying returns applying rows whose worker exceeded the lease.
func (r *knowledgeApprovalRepository) ListStuckApplying(ctx context.Context, olderThan time.Time, limit int) ([]*types.KBApprovalRequest, error) {
	var rows []*types.KBApprovalRequest
	err := r.db.WithContext(ctx).
		Where("status = ? AND updated_at < ?", types.ApprovalStatusApplying, olderThan).
		Order("created_at ASC").Limit(limit).Find(&rows).Error
	return rows, err
}

// ListDueUnreminded returns pending requests past SLA without a reminder.
func (r *knowledgeApprovalRepository) ListDueUnreminded(ctx context.Context, now time.Time, limit int) ([]*types.KBApprovalRequest, error) {
	var rows []*types.KBApprovalRequest
	err := r.db.WithContext(ctx).
		Where("status = ? AND due_at IS NOT NULL AND due_at < ? AND reminded_at IS NULL", types.ApprovalStatusPending, now).
		Order("due_at ASC").Limit(limit).Find(&rows).Error
	return rows, err
}

// MarkReminded stamps the SLA notification time.
func (r *knowledgeApprovalRepository) MarkReminded(ctx context.Context, id string, at time.Time) error {
	return r.db.WithContext(ctx).Model(&types.KBApprovalRequest{}).
		Where("id = ?", id).Updates(map[string]any{"reminded_at": at, "updated_at": at}).Error
}

// EligibleReviewerKBIDs lists KBs the non-admin user may review: the ones
// they created in this workspace. Deleted KBs are excluded.
func (r *knowledgeApprovalRepository) EligibleReviewerKBIDs(ctx context.Context, tenantID uint64, userID string) ([]string, error) {
	var ids []string
	err := r.db.WithContext(ctx).Model(&types.KnowledgeBase{}).
		Where("tenant_id = ? AND creator_id = ? AND deleted_at IS NULL", tenantID, userID).
		Pluck("id", &ids).Error
	return ids, err
}

// Stats aggregates counters for the approval center.
func (r *knowledgeApprovalRepository) Stats(ctx context.Context, tenantID uint64, eligibleKBIDs []string, tenantAdmin bool, since time.Time) (*types.ApprovalStats, error) {
	stats := &types.ApprovalStats{ByStatus: map[string]int64{}}

	scope := func() *gorm.DB {
		tx := r.db.WithContext(ctx).Model(&types.KBApprovalRequest{})
		if !tenantAdmin {
			if len(eligibleKBIDs) == 0 {
				return tx.Where("1 = 0")
			}
			tx = tx.Where("knowledge_base_id IN ?", eligibleKBIDs)
		}
		if tenantID > 0 {
			tx = tx.Where("tenant_id = ?", tenantID)
		}
		return tx
	}

	type statusRow struct {
		Status string
		Count  int64
	}
	var rows []statusRow
	if err := scope().Where("created_at >= ?", since).Select("status, COUNT(*) as count").Group("status").Scan(&rows).Error; err != nil {
		return nil, err
	}
	var reviewed struct {
		Total    int64
		Approved int64
		AvgHours float64
	}
	_ = scope().Where("created_at >= ? AND reviewed_at IS NOT NULL", since).
		Select("COUNT(*) as total, " +
			"SUM(CASE WHEN status IN ('applied','approved','applying') THEN 1 ELSE 0 END) as approved, " +
			"AVG(EXTRACT(EPOCH FROM (reviewed_at - created_at))/3600.0) as avg_hours").
		Scan(&reviewed).Error
	for _, row := range rows {
		stats.ByStatus[row.Status] = row.Count
		if row.Status == types.ApprovalStatusPending {
			stats.PendingForMe = row.Count
		}
	}
	if reviewed.Total > 0 {
		stats.ApprovalRate = float64(reviewed.Approved) / float64(reviewed.Total)
		stats.AvgReviewHours = reviewed.AvgHours
	}
	stats.WindowDays = int(time.Since(since).Hours() / 24)
	return stats, nil
}

// CreateAttachment stores one staged-file record.
func (r *knowledgeApprovalRepository) CreateAttachment(ctx context.Context, att *types.KBApprovalAttachment) error {
	return r.db.WithContext(ctx).Create(att).Error
}

// GetAttachment loads one attachment within a request scope.
func (r *knowledgeApprovalRepository) GetAttachment(ctx context.Context, requestID, attachmentID string) (*types.KBApprovalAttachment, error) {
	var att types.KBApprovalAttachment
	if err := r.db.WithContext(ctx).
		Where("request_id = ? AND id = ?", requestID, attachmentID).First(&att).Error; err != nil {
		return nil, err
	}
	return &att, nil
}

// ListAttachments returns all attachments of a request.
func (r *knowledgeApprovalRepository) ListAttachments(ctx context.Context, requestID string) ([]*types.KBApprovalAttachment, error) {
	var rows []*types.KBApprovalAttachment
	err := r.db.WithContext(ctx).Where("request_id = ?", requestID).Find(&rows).Error
	return rows, err
}

// DeleteAttachments removes attachment rows for a request.
func (r *knowledgeApprovalRepository) DeleteAttachments(ctx context.Context, requestID string) error {
	return r.db.WithContext(ctx).Where("request_id = ?", requestID).Delete(&types.KBApprovalAttachment{}).Error
}

// ListAttachmentKeysOlderThan returns staged files belonging to requests in
// the given (terminal) statuses created before cutoff.
func (r *knowledgeApprovalRepository) ListAttachmentKeysOlderThan(ctx context.Context, cutoff time.Time, statuses []string, limit int) ([]*types.KBApprovalAttachment, error) {
	var rows []*types.KBApprovalAttachment
	err := r.db.WithContext(ctx).
		Joins("JOIN kb_approval_requests r ON r.id = kb_approval_attachments.request_id").
		Where("kb_approval_attachments.created_at < ? AND r.status IN ?", cutoff, statuses).
		Limit(limit).Find(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("list stale approval attachments: %w", err)
	}
	return rows, nil
}
