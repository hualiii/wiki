package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"mime/multipart"
	"path/filepath"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/application/access"
	filesvc "github.com/Tencent/WeKnora/internal/application/service/file"
	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/tracing/langfuse"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/Tencent/WeKnora/internal/utils"
	"github.com/google/uuid"
	"github.com/hibiken/asynq"
	"gorm.io/gorm"
)

// errApprovalConflict marks "the target changed since submission" so the
// executor can map it to the conflicted status instead of a retryable failure.
var errApprovalConflict = errors.New("approval target changed since submission")

// Sweep cadence and recovery thresholds.
const (
	// ApprovalSweepInterval is how often the container ticker runs SweepOnce.
	ApprovalSweepInterval      = 10 * time.Minute
	approvalApprovedStaleAfter = 2 * time.Minute
	approvalApplyingStuckAfter = 30 * time.Minute
	approvalTerminalRetention  = 30 * 24 * time.Hour
	approvalAppliedRetention   = time.Hour
	approvalApplyMaxRetry      = 3
)

// contentApprovalService implements the review workflow and executes approved
// requests by replaying the recorded command through the normal Knowledge
// service entry points (never by touching repositories directly).
type contentApprovalService struct {
	repo        interfaces.KnowledgeApprovalRepository
	kbService   interfaces.KnowledgeBaseService
	kgService   interfaces.KnowledgeService
	chunkSvc    interfaces.ChunkService
	wikiService interfaces.WikiPageService
	task        interfaces.TaskEnqueuer
	audit       interfaces.AuditLogService
	notifier    *NotificationService
	fileSvc     interfaces.FileService
	tenantRepo  interfaces.TenantRepository
	memberRepo  interfaces.TenantMemberRepository
	userSvc     interfaces.UserService
	dingtalk    *DingTalkApprovalNotifier
	settings    interfaces.SystemSettingService
	now         func() time.Time
}

// NewContentApprovalService constructs the review/execution service.
func NewContentApprovalService(
	repo interfaces.KnowledgeApprovalRepository,
	kbService interfaces.KnowledgeBaseService,
	kgService interfaces.KnowledgeService,
	chunkSvc interfaces.ChunkService,
	wikiService interfaces.WikiPageService,
	task interfaces.TaskEnqueuer,
	audit interfaces.AuditLogService,
	notifier *NotificationService,
	fileSvc interfaces.FileService,
	tenantRepo interfaces.TenantRepository,
	memberRepo interfaces.TenantMemberRepository,
	userSvc interfaces.UserService,
	dingtalk *DingTalkApprovalNotifier,
	settings interfaces.SystemSettingService,
) interfaces.ContentApprovalService {
	return &contentApprovalService{
		repo:        repo,
		kbService:   kbService,
		kgService:   kgService,
		chunkSvc:    chunkSvc,
		wikiService: wikiService,
		task:        task,
		audit:       audit,
		notifier:    notifier,
		fileSvc:     fileSvc,
		tenantRepo:  tenantRepo,
		memberRepo:  memberRepo,
		userSvc:     userSvc,
		dingtalk:    dingtalk,
		settings:    settings,
		now:         func() time.Time { return time.Now().UTC() },
	}
}

// ---- caller scope ----------------------------------------------------------------

// callerScope snapshots the reviewing caller and computes the visibility scope:
// source-tenant admins see the whole workspace; other users only the KBs they
// created there.
func (s *contentApprovalService) callerScope(ctx context.Context) (tenantID uint64, userID string, eligibleKBIDs []string, tenantAdmin bool, err error) {
	userID, _ = types.UserIDFromContext(ctx)
	tenantID, _ = types.TenantIDFromContext(ctx)
	if tenantID == 0 || userID == "" {
		return 0, "", nil, false, apperrors.NewUnauthorizedError("Unauthorized")
	}
	role := types.TenantRoleFromContext(ctx)
	if role.HasPermission(types.TenantRoleAdmin) {
		return tenantID, userID, nil, true, nil
	}
	// Fall back to the persisted membership: the context role reflects the
	// browsed workspace, which is what we want, but keep the explicit check
	// available to future callers.
	eligibleKBIDs, err = s.repo.EligibleReviewerKBIDs(ctx, tenantID, userID)
	if err != nil {
		return 0, "", nil, false, err
	}
	return tenantID, userID, eligibleKBIDs, false, nil
}

// ---- review workflow ---------------------------------------------------------------

// List returns one page for the requested box (pending/submitted/records).
func (s *contentApprovalService) List(ctx context.Context, q *types.ApprovalListQuery) (*types.ApprovalListResult, error) {
	tenantID, userID, eligibleKBIDs, tenantAdmin, err := s.callerScope(ctx)
	if err != nil {
		return nil, err
	}
	if q == nil {
		q = &types.ApprovalListQuery{}
	}
	q.TenantID = tenantID
	q.UserID = userID
	result, err := s.repo.List(ctx, q, eligibleKBIDs, tenantAdmin)
	if err != nil {
		return nil, err
	}
	s.enrichUserNames(ctx, result.Items)
	return result, nil
}

// GetRequest loads one request after verifying the caller may see it.
func (s *contentApprovalService) GetRequest(ctx context.Context, id string) (*types.KBApprovalRequest, error) {
	req, err := s.repo.GetByID(ctx, id)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, apperrors.NewNotFoundError("审批申请不存在")
		}
		return nil, err
	}
	userID, _ := types.UserIDFromContext(ctx)
	tenantID, _, eligibleKBIDs, tenantAdmin, scopeErr := s.callerScope(ctx)
	if scopeErr != nil {
		return nil, scopeErr
	}
	_ = tenantID
	canSee := req.ApplicantUserID == userID ||
		(tenantAdmin && req.TenantID == tenantID) ||
		(!tenantAdmin && containsID(eligibleKBIDs, req.KnowledgeBaseID))
	if !canSee {
		return nil, apperrors.NewNotFoundError("审批申请不存在")
	}
	s.enrichUserNames(ctx, []*types.KBApprovalRequest{req})
	return req, nil
}

// enrichUserNames resolves display names for applicant/reviewer/candidates in
// place. Best-effort: unknown users keep their raw IDs.
func (s *contentApprovalService) enrichUserNames(ctx context.Context, rows []*types.KBApprovalRequest) {
	if s.userSvc == nil || len(rows) == 0 {
		return
	}
	ids := map[string]bool{}
	for _, row := range rows {
		if row.ApplicantUserID != "" {
			ids[row.ApplicantUserID] = true
		}
		if row.ReviewerUserID != "" {
			ids[row.ReviewerUserID] = true
		}
		for _, c := range decodeApprovalCandidateIDs(row.ReviewerCandidates) {
			ids[c] = true
		}
	}
	if len(ids) == 0 {
		return
	}
	idList := make([]string, 0, len(ids))
	for id := range ids {
		idList = append(idList, id)
	}
	users, err := s.userSvc.GetUsersByIDs(ctx, idList)
	if err != nil || users == nil {
		return
	}
	userName := func(id string) string {
		if u, ok := users[id]; ok && u != nil && u.Username != "" {
			return u.Username
		}
		return id
	}
	for _, row := range rows {
		row.ApplicantName = userName(row.ApplicantUserID)
		row.ReviewerName = userName(row.ReviewerUserID)
		row.ReviewerCandidateNames = mapApprovalCandidateNames(row.ReviewerCandidates, userName)
	}
}

// ListAttachments returns the staged attachments of a request the caller may
// see (applicant or reviewer).
func (s *contentApprovalService) ListAttachments(ctx context.Context, requestID string) ([]*types.KBApprovalAttachment, error) {
	if _, err := s.GetRequest(ctx, requestID); err != nil {
		return nil, err
	}
	return s.repo.ListAttachments(ctx, requestID)
}

// CanReview reports whether the caller may decide this request; the
// self-review ban is part of the answer.
func (s *contentApprovalService) CanReview(ctx context.Context, req *types.KBApprovalRequest) (bool, error) {
	if req == nil {
		return false, nil
	}
	userID, _ := types.UserIDFromContext(ctx)
	if userID == "" {
		return false, nil
	}
	if userID == req.ApplicantUserID {
		// Sole-reviewer workspace: the applicant may finalise their own merged
		// submission when NO other candidate reviewer exists — otherwise the
		// request would deadlock. Workspaces with other admins keep the ban.
		if len(decodeApprovalCandidateIDs(req.ReviewerCandidates)) == 0 {
			if s.applicantHoldsReviewRights(ctx, req, userID) {
				return true, nil
			}
		}
		return false, nil
	}
	if types.TenantRoleFromContext(ctx).HasPermission(types.TenantRoleAdmin) {
		if tenantID, ok := types.TenantIDFromContext(ctx); ok && tenantID == req.TenantID {
			return true, nil
		}
	}
	if req.TenantID > 0 {
		if s.memberRepo != nil {
			member, err := s.memberRepo.Get(ctx, userID, req.TenantID)
			if err == nil && member != nil && types.TenantRole(member.Role).HasPermission(types.TenantRoleAdmin) {
				return true, nil
			}
		}
	}
	kb, err := s.kbService.GetKnowledgeBaseByID(ctx, req.KnowledgeBaseID)
	if err == nil && kb != nil && kb.CreatorID == userID {
		return true, nil
	}
	return false, nil
}

// Approve marks a pending request approved and hands it to the executor.
func (s *contentApprovalService) Approve(ctx context.Context, id, comment string) (*types.KBApprovalRequest, error) {
	return s.decide(ctx, id, comment, types.ApprovalStatusApproved)
}

// Reject marks a pending request rejected; a comment is mandatory.
func (s *contentApprovalService) Reject(ctx context.Context, id, comment string) (*types.KBApprovalRequest, error) {
	if len([]rune(comment)) == 0 {
		return nil, apperrors.NewValidationError("驳回必须填写审批意见")
	}
	return s.decide(ctx, id, comment, types.ApprovalStatusRejected)
}

// decide performs the guarded review transition and follow-ups.
func (s *contentApprovalService) decide(ctx context.Context, id, comment, target string) (*types.KBApprovalRequest, error) {
	req, err := s.repo.GetByID(ctx, id)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, apperrors.NewNotFoundError("审批申请不存在")
		}
		return nil, err
	}
	if req.Status != types.ApprovalStatusPending {
		return nil, apperrors.NewConflictError("该申请已被处理，请刷新后查看最新状态")
	}
	canReview, err := s.CanReview(ctx, req)
	if err != nil {
		return nil, err
	}
	if !canReview {
		return nil, apperrors.NewForbiddenError("无权审批该申请")
	}

	userID, _ := types.UserIDFromContext(ctx)
	now := s.now()
	reviewedAt := now
	patch := &types.KBApprovalRequest{
		ReviewerUserID: userID,
		ReviewComment:  comment,
		ReviewedAt:     &reviewedAt,
	}
	if err := s.repo.UpdateStatus(ctx, id, types.ApprovalStatusPending, target, patch); err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, apperrors.NewConflictError("该申请已被处理，请刷新后查看最新状态")
		}
		return nil, err
	}
	req.Status = target
	req.ReviewerUserID = userID
	req.ReviewComment = comment
	req.ReviewedAt = &reviewedAt

	action := types.AuditActionApprovalApproved
	if target == types.ApprovalStatusRejected {
		action = types.AuditActionApprovalRejected
	}
	recordKBActivity(ctx, s.audit, req.TenantID, req.KnowledgeBaseID, action,
		"approval_request", req.ID, types.AuditOutcomeSuccess, map[string]any{
			"operation": req.Operation, "reviewer": userID,
		})

	if target == types.ApprovalStatusApproved {
		if err := s.enqueueApply(ctx, req, 0); err != nil {
			// The sweep will pick this row up; the decision itself stands.
			logger.Errorf(ctx, "Approval %s approved but enqueue failed (sweep will recover): %v", req.ID, err)
		}
		s.notifyApplicant(ctx, req, "kb_approval.approved", "你的提交已通过审批，正在执行", "")
		s.pushDingTalkAsync(ctx, DingTalkKindApproved, req, userID, comment)
	} else {
		s.notifyApplicant(ctx, req, "kb_approval.rejected", "你的提交已被驳回", comment)
		s.pushDingTalkAsync(ctx, DingTalkKindRejected, req, userID, comment)
	}
	return req, nil
}

// Cancel lets the applicant withdraw a pending request.
func (s *contentApprovalService) Cancel(ctx context.Context, id string) (*types.KBApprovalRequest, error) {
	req, err := s.repo.GetByID(ctx, id)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, apperrors.NewNotFoundError("审批申请不存在")
		}
		return nil, err
	}
	userID, _ := types.UserIDFromContext(ctx)
	if req.ApplicantUserID != userID {
		return nil, apperrors.NewForbiddenError("只能撤回自己的申请")
	}
	if req.Status != types.ApprovalStatusPending {
		return nil, apperrors.NewConflictError("仅待审批的申请可以撤回")
	}
	if err := s.repo.UpdateStatus(ctx, id, types.ApprovalStatusPending, types.ApprovalStatusCancelled, nil); err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, apperrors.NewConflictError("该申请已被处理，请刷新后查看最新状态")
		}
		return nil, err
	}
	req.Status = types.ApprovalStatusCancelled
	recordKBActivity(ctx, s.audit, req.TenantID, req.KnowledgeBaseID,
		types.AuditActionApprovalCancelled, "approval_request", req.ID,
		types.AuditOutcomeSuccess, map[string]any{"operation": req.Operation})
	return req, nil
}

// Retry re-drives a failed execution after the reviewer confirms.
func (s *contentApprovalService) Retry(ctx context.Context, id string) (*types.KBApprovalRequest, error) {
	req, err := s.repo.GetByID(ctx, id)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, apperrors.NewNotFoundError("审批申请不存在")
		}
		return nil, err
	}
	if req.Status != types.ApprovalStatusFailed {
		return nil, apperrors.NewConflictError("仅执行失败的申请可以重试")
	}
	canReview, err := s.CanReview(ctx, req)
	if err != nil {
		return nil, err
	}
	if !canReview {
		return nil, apperrors.NewForbiddenError("无权重试该申请")
	}
	if err := s.repo.UpdateStatus(ctx, id, types.ApprovalStatusFailed, types.ApprovalStatusApproved, nil); err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, apperrors.NewConflictError("该申请已被处理，请刷新后查看最新状态")
		}
		return nil, err
	}
	req.Status = types.ApprovalStatusApproved
	if err := s.enqueueApply(ctx, req, 1); err != nil {
		logger.Errorf(ctx, "Approval %s retry enqueue failed (sweep will recover): %v", req.ID, err)
	}
	return req, nil
}

// BatchReview approves or rejects multiple pending requests. Each item is
// independently permission-checked; a failure on one doesn't block the rest.
func (s *contentApprovalService) BatchReview(ctx context.Context, ids []string, action string, comment string) (*types.BatchReviewResult, error) {
	if action != "approve" && action != "reject" {
		return nil, apperrors.NewBadRequestError("action must be approve or reject")
	}
	if action == "reject" && len([]rune(comment)) == 0 {
		return nil, apperrors.NewValidationError("批量驳回必须填写审批意见")
	}
	result := &types.BatchReviewResult{Succeeded: []string{}, Failed: []types.BatchReviewFailure{}}
	for _, id := range ids {
		var err error
		if action == "approve" {
			_, err = s.Approve(ctx, id, comment)
		} else {
			_, err = s.Reject(ctx, id, comment)
		}
		if err != nil {
			result.Failed = append(result.Failed, types.BatchReviewFailure{ID: id, Error: err.Error()})
		} else {
			result.Succeeded = append(result.Succeeded, id)
		}
	}
	if len(result.Failed) > 0 && len(result.Succeeded) == 0 {
		return result, apperrors.NewBadRequestError("全部操作失败")
	}
	// Update badge after batch
	return result, nil
}

// PendingCount powers the menu badge.
func (s *contentApprovalService) PendingCount(ctx context.Context) (int64, error) {
	tenantID, userID, eligibleKBIDs, tenantAdmin, err := s.callerScope(ctx)
	if err != nil {
		return 0, err
	}
	return s.repo.CountPendingForApproval(ctx, tenantID, eligibleKBIDs, tenantAdmin, userID)
}

// Stats aggregates the approval center cards.
func (s *contentApprovalService) Stats(ctx context.Context, windowDays int) (*types.ApprovalStats, error) {
	tenantID, _, eligibleKBIDs, tenantAdmin, err := s.callerScope(ctx)
	if err != nil {
		return nil, err
	}
	if windowDays <= 0 {
		windowDays = 30
	}
	since := s.now().AddDate(0, 0, -windowDays)
	stats, err := s.repo.Stats(ctx, tenantID, eligibleKBIDs, tenantAdmin, since)
	if err != nil {
		return nil, err
	}
	stats.PendingForMe, err = s.repo.CountPendingForApproval(ctx, tenantID, eligibleKBIDs, tenantAdmin, userIDOf(ctx))
	if err != nil {
		return nil, err
	}
	stats.WindowDays = windowDays
	return stats, nil
}

// GetAttachmentFile verifies visibility and returns the staged attachment.
func (s *contentApprovalService) GetAttachmentFile(ctx context.Context, requestID, attachmentID string) (*types.KBApprovalAttachment, error) {
	req, err := s.GetRequest(ctx, requestID)
	if err != nil {
		return nil, err
	}
	att, err := s.repo.GetAttachment(ctx, requestID, attachmentID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, apperrors.NewNotFoundError("附件不存在")
		}
		return nil, err
	}
	_ = req
	return att, nil
}

// resolveAttachmentFileService picks the storage backend able to read the key.
func (s *contentApprovalService) resolveAttachmentFileService(ctx context.Context, tenantID uint64) interfaces.FileService {
	if s.tenantRepo != nil {
		if tenant, err := s.tenantRepo.GetTenantByID(ctx, tenantID); err == nil && tenant != nil {
			if tenant.StorageEngineConfig != nil {
				if svc, _, err := filesvc.NewFileServiceFromStorageConfig(
					tenant.StorageEngineConfig.DefaultProvider, tenant.StorageEngineConfig, ""); err == nil && svc != nil {
					return svc
				}
			}
		}
	}
	return s.fileSvc
}

// ---- apply worker ------------------------------------------------------------------

// ApprovalApplyTaskName mirrors types.TypeApprovalApply for handler wiring.
const ApprovalApplyTaskName = types.TypeApprovalApply

// enqueueApply schedules the executor task for one approved request.
func (s *contentApprovalService) enqueueApply(ctx context.Context, req *types.KBApprovalRequest, attempt int) error {
	payload := types.ApprovalApplyPayload{
		RequestID: req.ID,
		TenantID:  req.TenantID,
		Attempt:   attempt,
		Initiator: types.TaskInitiatorFromContext(ctx),
		Language:  types.LanguageFromContextOrDefault(ctx),
	}
	langfuse.InjectTracing(ctx, &payload)
	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal approval payload: %w", err)
	}
	task := asynq.NewTask(types.TypeApprovalApply, payloadBytes,
		asynq.Queue(types.QueueMaintenance), asynq.MaxRetry(approvalApplyMaxRetry), asynq.Timeout(2*time.Hour))
	_, err = s.task.Enqueue(task)
	return err
}

// Handle implements the asynq task handler contract.
func (s *contentApprovalService) Handle(ctx context.Context, t *asynq.Task) error {
	var payload types.ApprovalApplyPayload
	if err := json.Unmarshal(t.Payload(), &payload); err != nil {
		return fmt.Errorf("unmarshal approval apply payload: %w", err)
	}
	ctx = payload.Initiator.Apply(ctx)
	ctx = types.WithExecutionTenant(ctx, payload.TenantID)
	// Worker contexts carry the tenant ID but not the tenant object; several
	// write paths (e.g. the storage-quota check in createKnowledgeFromFile)
	// read types.TenantInfoContextKey directly and nil-assert it. Load the
	// owning tenant so the replayed call sees the same context shape as an
	// HTTP request.
	if s.tenantRepo != nil {
		if tenant, terr := s.tenantRepo.GetTenantByID(ctx, payload.TenantID); terr == nil && tenant != nil {
			ctx = context.WithValue(ctx, types.TenantInfoContextKey, tenant)
		}
	}
	return s.applyRequest(ctx, payload.RequestID, payload.Attempt)
}

// applyRequest claims the approved request and replays the recorded command.
func (s *contentApprovalService) applyRequest(ctx context.Context, requestID string, attempt int) error {
	req, err := s.repo.GetByID(ctx, requestID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil // row gone; nothing to do
		}
		return err
	}
	// Idempotency: already applied or reviewed otherwise — skip silently.
	if req.Status == types.ApprovalStatusApplied || types.IsTerminalApprovalStatus(req.Status) {
		return nil
	}
	if req.ResultKnowledgeID != "" && isOpenForApply(req.Status) {
		// A previous run produced the document but crashed before the status
		// write; never create it twice.
		return s.finishApply(ctx, req, req.ResultKnowledgeID)
	}
	if err := s.repo.UpdateStatus(ctx, req.ID, types.ApprovalStatusApproved, types.ApprovalStatusApplying, nil); err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil // another worker owns it
		}
		return err
	}
	req.Status = types.ApprovalStatusApplying

	// The executor is trusted: bypass the gate on every nested call.
	execCtx := types.WithApprovalExecution(ctx)

	// Worker contexts carry no HTTP-derived KB grants, but the replayed write
	// paths authorize through loadKnowledgeWrite → requireKBWrite. Stamp the
	// trusted task-write grant for the target KB (the official continuation
	// mechanism for admitted operations); a moved binding fails the apply.
	if kb, kerr := s.kbService.GetKnowledgeBaseByID(execCtx, req.KnowledgeBaseID); kerr == nil && kb != nil {
		granted, gerr := access.WithKBTaskWrite(execCtx, kb, req.TenantID)
		if gerr != nil {
			now := s.now()
			_ = s.repo.UpdateStatus(ctx, req.ID, types.ApprovalStatusApplying, types.ApprovalStatusFailed, &types.KBApprovalRequest{
				FailedAt:       &now,
				FailureCode:    "kb_binding_changed",
				FailureMessage: "知识库归属已变化，无法执行该申请",
			})
			return nil
		}
		execCtx = granted
	}

	resultID, applyErr := s.executeRequest(execCtx, req)
	if applyErr == nil {
		return s.finishApply(ctx, req, resultID)
	}
	if errors.Is(applyErr, errApprovalConflict) {
		if err := s.repo.UpdateStatus(ctx, req.ID, types.ApprovalStatusApplying, types.ApprovalStatusConflicted, &types.KBApprovalRequest{
			FailureCode:    "version_conflict",
			FailureMessage: sanitizeApprovalError(applyErr),
		}); err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		s.notifyApplicant(ctx, req, "kb_approval.conflicted", "文档在审批期间已发生变化，申请已标记为冲突", "")
		s.pushDingTalkAsync(ctx, DingTalkKindConflicted, req, "", "")
		recordKBActivity(ctx, s.audit, req.TenantID, req.KnowledgeBaseID,
			types.AuditActionApprovalFailed, "approval_request", req.ID,
			types.AuditOutcomeFailed, map[string]any{"operation": req.Operation, "failure": "version_conflict"})
		return nil
	}
	now := s.now()
	if err := s.repo.UpdateStatus(ctx, req.ID, types.ApprovalStatusApplying, types.ApprovalStatusFailed, &types.KBApprovalRequest{
		FailedAt:       &now,
		FailureCode:    approvalFailureCode(applyErr),
		FailureMessage: sanitizeApprovalError(applyErr),
	}); err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return err
	}
	logger.Errorf(ctx, "Approval %s apply failed (attempt %d): %v", req.ID, attempt, applyErr)
	s.notifyApplicant(ctx, req, "kb_approval.failed", "审批已通过但执行失败，可在审批中心重试", sanitizeApprovalError(applyErr))
	s.pushDingTalkAsync(ctx, DingTalkKindFailed, req, "", sanitizeApprovalError(applyErr))
	recordKBActivity(ctx, s.audit, req.TenantID, req.KnowledgeBaseID,
		types.AuditActionApprovalFailed, "approval_request", req.ID,
		types.AuditOutcomeFailed, map[string]any{"operation": req.Operation, "failure": approvalFailureCode(applyErr)})
	// Return nil: the failure is recorded on the request; asynq retries would
	// double-apply since the status moved to failed.
	return nil
}

// finishApply records success, cleans staging and notifies the applicant.
func (s *contentApprovalService) finishApply(ctx context.Context, req *types.KBApprovalRequest, resultKnowledgeID string) error {
	now := s.now()
	patch := &types.KBApprovalRequest{AppliedAt: &now}
	if resultKnowledgeID != "" && req.ResultKnowledgeID == "" {
		patch.ResultKnowledgeID = resultKnowledgeID
	}
	if err := s.repo.UpdateStatus(ctx, req.ID, req.Status, types.ApprovalStatusApplied, patch); err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		return err
	}
	s.cleanupAttachments(ctx, req)
	// 执行完成不推钉钉：站内通知即可，避免每批文件解析完成都打扰群/私聊。
	s.notifyApplicant(ctx, req, "kb_approval.applied", "你的提交已执行完成", "")
	recordKBActivity(ctx, s.audit, req.TenantID, req.KnowledgeBaseID,
		types.AuditActionApprovalApplied, "approval_request", req.ID,
		types.AuditOutcomeSuccess, map[string]any{"operation": req.Operation, "result_knowledge_id": resultKnowledgeID})
	return nil
}

// cleanupAttachments deletes staged files and their rows after success.
func (s *contentApprovalService) cleanupAttachments(ctx context.Context, req *types.KBApprovalRequest) {
	atts, err := s.repo.ListAttachments(ctx, req.ID)
	if err != nil {
		return
	}
	svc := s.resolveAttachmentFileService(ctx, req.TenantID)
	for _, att := range atts {
		if att.StorageKey != "" {
			_ = svc.DeleteFile(ctx, att.StorageKey)
		}
	}
	_ = s.repo.DeleteAttachments(ctx, req.ID)
}

// isOpenForApply reports whether a row should still be executed.
func isOpenForApply(status string) bool {
	return status == types.ApprovalStatusApproved || status == types.ApprovalStatusApplying
}

// executeRequest dispatches by operation to the original write path.
func (s *contentApprovalService) executeRequest(ctx context.Context, req *types.KBApprovalRequest) (string, error) {
	switch req.Operation {
	case types.ApprovalOpCreateFile:
		return s.execCreateFile(ctx, req)
	case types.ApprovalOpCreateFolder:
		return s.execCreateFolder(ctx, req)
	case types.ApprovalOpCreateURL:
		return s.execCreateURL(ctx, req)
	case types.ApprovalOpCreateManual:
		return s.execCreateManual(ctx, req)
	case types.ApprovalOpCreatePassage:
		return s.execCreatePassage(ctx, req)
	case types.ApprovalOpUpdateInfo, types.ApprovalOpMetadata:
		return "", s.execUpdateInfo(ctx, req)
	case types.ApprovalOpUpdateManual:
		return "", s.execUpdateManual(ctx, req)
	case types.ApprovalOpUpdateImageInfo:
		return "", s.execUpdateImageInfo(ctx, req)
	case types.ApprovalOpReplaceSource:
		return s.execReplaceSource(ctx, req)
	case types.ApprovalOpDelete:
		return "", s.execDelete(ctx, req)
	case types.ApprovalOpMoveFolder:
		return "", s.execMoveFolder(ctx, req)
	case types.ApprovalOpRenameFolder:
		return "", s.execRenameFolder(ctx, req)
	case types.ApprovalOpMoveKB:
		return "", s.execMoveKB(ctx, req)
	case types.ApprovalOpChunkEdit, types.ApprovalOpChunkRevert:
		return "", s.execChunkEdit(ctx, req)
	case types.ApprovalOpFAQCreate:
		return "", s.execFAQCreate(ctx, req)
	case types.ApprovalOpFAQUpdate:
		return "", s.execFAQUpdate(ctx, req)
	case types.ApprovalOpFAQDelete:
		return "", s.execFAQDelete(ctx, req)
	case types.ApprovalOpFAQTagBatch:
		return "", s.execFAQTagBatch(ctx, req)
	case types.ApprovalOpFAQImport:
		return "", s.execFAQImport(ctx, req)
	case types.ApprovalOpWikiCreate:
		return "", s.execWikiCreate(ctx, req)
	case types.ApprovalOpWikiUpdate:
		return "", s.execWikiUpdate(ctx, req)
	case types.ApprovalOpWikiDelete:
		return "", s.execWikiDelete(ctx, req)
	default:
		return "", fmt.Errorf("unknown approval operation %q", req.Operation)
	}
}

// ---- conflict helpers ---------------------------------------------------------------

// verifyKnowledgeUnchanged reloads the target and compares the submit-time
// version. It returns the reloaded row, or errApprovalConflict.
func (s *contentApprovalService) verifyKnowledgeUnchanged(ctx context.Context, req *types.KBApprovalRequest) (*types.Knowledge, error) {
	knowledge, err := s.kgService.GetKnowledgeByID(ctx, req.TargetKnowledgeID)
	if err != nil {
		return nil, err
	}
	if knowledge == nil {
		return nil, errApprovalConflict
	}
	if knowledge.KnowledgeBaseID != req.KnowledgeBaseID {
		return nil, errApprovalConflict
	}
	if req.BaseUpdatedAt != nil && !knowledge.UpdatedAt.Equal(*req.BaseUpdatedAt) {
		return nil, fmt.Errorf("%w: document %s was modified after submission", errApprovalConflict, knowledge.ID)
	}
	return knowledge, nil
}

// ---- operation executors --------------------------------------------------------------

// stageAttachmentForRequest reads back one staged attachment, verifying SHA256.
// attachmentID may be empty: the gate no longer embeds the id into the payload
// (the attachment row is created after the request row), so callers fall back
// to the request's single staged attachment.
func (s *contentApprovalService) stageAttachmentForRequest(ctx context.Context, req *types.KBApprovalRequest, attachmentID string) ([]byte, *types.KBApprovalAttachment, error) {
	if attachmentID == "" {
		atts, err := s.repo.ListAttachments(ctx, req.ID)
		if err != nil {
			return nil, nil, fmt.Errorf("list staged attachments: %w", err)
		}
		if len(atts) == 0 {
			return nil, nil, fmt.Errorf("request %s has no staged attachment", req.ID)
		}
		attachmentID = atts[0].ID
	}
	att, err := s.repo.GetAttachment(ctx, req.ID, attachmentID)
	if err != nil {
		return nil, nil, fmt.Errorf("load staged attachment: %w", err)
	}
	svc := s.resolveAttachmentFileService(ctx, req.TenantID)
	rc, err := svc.GetFile(ctx, att.StorageKey)
	if err != nil {
		return nil, nil, fmt.Errorf("read staged attachment %s: %w", att.StorageKey, err)
	}
	defer rc.Close()
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(rc); err != nil {
		return nil, nil, fmt.Errorf("read staged attachment: %w", err)
	}
	// Verify integrity before executing anything.
	if sha256Hex(buf.Bytes()) != att.SHA256 {
		return nil, nil, fmt.Errorf("staged attachment %s failed checksum", att.ID)
	}
	return buf.Bytes(), att, nil
}

// execCreateFile replays a file upload from the staged attachment.
func (s *contentApprovalService) execCreateFile(ctx context.Context, req *types.KBApprovalRequest) (string, error) {
	var payload types.ApprovalCreateFilePayload
	if err := json.Unmarshal(req.Payload, &payload); err != nil {
		return "", fmt.Errorf("decode create_file payload: %w", err)
	}
	data, att, err := s.stageAttachmentForRequest(ctx, req, payload.AttachmentID)
	if err != nil {
		return "", err
	}
	header, err := buildMultipartFileHeader(att.OriginalFilename, data)
	if err != nil {
		return "", fmt.Errorf("rebuild upload: %w", err)
	}
	knowledge, err := s.kgService.CreateKnowledgeFromFile(ctx, req.KnowledgeBaseID, header,
		payload.Metadata, payload.EnableMultimodel, payload.CustomFileName, payload.TagIDs,
		payload.Channel, payload.ProcessConfig)
	if err != nil {
		return "", err
	}
	if knowledge != nil {
		return knowledge.ID, nil
	}
	return "", nil
}

// execCreatePassage replays a passage ingestion.
func (s *contentApprovalService) execCreatePassage(ctx context.Context, req *types.KBApprovalRequest) (string, error) {
	var payload struct {
		Passages []string `json:"passages"`
		Channel  string   `json:"channel"`
		Sync     bool     `json:"sync"`
	}
	if err := json.Unmarshal(req.Payload, &payload); err != nil {
		return "", fmt.Errorf("decode create_passage payload: %w", err)
	}
	var knowledge *types.Knowledge
	var err error
	if payload.Sync {
		knowledge, err = s.kgService.CreateKnowledgeFromPassageSync(ctx, req.KnowledgeBaseID, payload.Passages, payload.Channel)
	} else {
		knowledge, err = s.kgService.CreateKnowledgeFromPassage(ctx, req.KnowledgeBaseID, payload.Passages, payload.Channel)
	}
	if err != nil {
		return "", err
	}
	if knowledge != nil {
		return knowledge.ID, nil
	}
	return "", nil
}

// execCreateFolder replays every staged file of a merged folder upload.
// Files already present in the KB (hash match) count as success so retries
// stay safe; genuine failures are collected into one error message.
func (s *contentApprovalService) execCreateFolder(ctx context.Context, req *types.KBApprovalRequest) (string, error) {
	var payload types.ApprovalCreateFolderPayload
	if err := json.Unmarshal(req.Payload, &payload); err != nil {
		return "", fmt.Errorf("decode create_folder payload: %w", err)
	}
	atts, err := s.repo.ListAttachments(ctx, req.ID)
	if err != nil {
		return "", fmt.Errorf("list staged attachments: %w", err)
	}
	if len(atts) == 0 {
		return "", fmt.Errorf("request %s has no staged attachments", req.ID)
	}
	var failed []string
	for _, att := range atts {
		// Per-file parameters live on the attachment row (merged uploads
		// append concurrently, so the payload carries none of them).
		entry, _ := decodeApprovalPayload[types.ApprovalFolderFile](att.Meta)
		data, _, err := s.stageAttachmentForRequest(ctx, req, att.ID)
		if err != nil {
			failed = append(failed, att.OriginalFilename)
			continue
		}
		header, err := buildMultipartFileHeader(att.OriginalFilename, data)
		if err != nil {
			failed = append(failed, att.OriginalFilename)
			continue
		}
		if _, err := s.kgService.CreateKnowledgeFromFile(ctx, req.KnowledgeBaseID, header,
			entry.Metadata, payload.EnableMultimodel, entry.CustomFileName,
			payload.TagIDs, payload.Channel, payload.ProcessConfig); err != nil {
			var dup *types.DuplicateKnowledgeError
			if errors.As(err, &dup) {
				continue // hash-duplicate from a previous partial attempt: success
			}
			logger.Errorf(ctx, "Folder entry %s failed: %v", att.OriginalFilename, err)
			failed = append(failed, att.OriginalFilename)
		}
	}
	if len(failed) > 0 {
		return "", fmt.Errorf("%d 个文件创建失败: %s", len(failed), strings.Join(failed, "、"))
	}
	return "", nil
}

// execCreateURL replays a URL import with a fresh SSRF check.
func (s *contentApprovalService) execCreateURL(ctx context.Context, req *types.KBApprovalRequest) (string, error) {
	var payload types.ApprovalCreateURLPayload
	if err := json.Unmarshal(req.Payload, &payload); err != nil {
		return "", fmt.Errorf("decode create_url payload: %w", err)
	}
	// Re-validate SSRF at execution time: the allowlist may have changed while
	// the request waited for review.
	if err := utils.ValidateURLForSSRF(payload.URL); err != nil {
		return "", fmt.Errorf("%w: url rejected at execution: %v", errApprovalConflict, err)
	}
	knowledge, err := s.kgService.CreateKnowledgeFromURL(ctx, req.KnowledgeBaseID, payload.URL,
		payload.FileName, payload.FileType, payload.EnableMultimodel, payload.Title,
		payload.TagIDs, payload.Channel, payload.ProcessConfig)
	if err != nil {
		return "", err
	}
	if knowledge != nil {
		return knowledge.ID, nil
	}
	return "", nil
}

// execCreateManual replays a manual document creation.
func (s *contentApprovalService) execCreateManual(ctx context.Context, req *types.KBApprovalRequest) (string, error) {
	var payload types.ApprovalCreateManualPayload
	if err := json.Unmarshal(req.Payload, &payload); err != nil {
		return "", fmt.Errorf("decode create_manual payload: %w", err)
	}
	knowledge, err := s.kgService.CreateKnowledgeFromManual(ctx, req.KnowledgeBaseID, &payload.ManualKnowledgePayload, payload.ManualKnowledgePayload.Channel)
	if err != nil {
		return "", err
	}
	if knowledge != nil {
		return knowledge.ID, nil
	}
	return "", nil
}

// execUpdateInfo replays a document info/metadata edit.
func (s *contentApprovalService) execUpdateInfo(ctx context.Context, req *types.KBApprovalRequest) error {
	var payload types.ApprovalUpdateInfoPayload
	if err := json.Unmarshal(req.Payload, &payload); err != nil {
		return fmt.Errorf("decode update payload: %w", err)
	}
	if _, err := s.verifyKnowledgeUnchanged(ctx, req); err != nil {
		return err
	}
	knowledge := &types.Knowledge{ID: req.TargetKnowledgeID}
	if payload.Title != nil {
		knowledge.Title = *payload.Title
	}
	if payload.Description != nil {
		knowledge.Description = *payload.Description
		knowledge.DescriptionSpecified = true
	}
	if len(payload.CustomMetadata) > 0 {
		knowledge.CustomMetadata = payload.CustomMetadata
	}
	return s.kgService.UpdateKnowledge(ctx, knowledge)
}

// execUpdateManual replays a manual content edit.
func (s *contentApprovalService) execUpdateManual(ctx context.Context, req *types.KBApprovalRequest) error {
	var payload types.ApprovalUpdateManualPayload
	if err := json.Unmarshal(req.Payload, &payload); err != nil {
		return fmt.Errorf("decode update_manual payload: %w", err)
	}
	if _, err := s.verifyKnowledgeUnchanged(ctx, req); err != nil {
		return err
	}
	manual := &types.ManualKnowledgePayload{}
	if payload.Title != nil {
		manual.Title = *payload.Title
	}
	if payload.Content != nil {
		manual.Content = *payload.Content
	}
	if payload.Status != nil {
		manual.Status = *payload.Status
	}
	_, err := s.kgService.UpdateManualKnowledge(ctx, req.TargetKnowledgeID, manual)
	return err
}

// execUpdateImageInfo replays an image caption/OCR correction.
func (s *contentApprovalService) execUpdateImageInfo(ctx context.Context, req *types.KBApprovalRequest) error {
	var payload types.ApprovalUpdateImageInfoPayload
	if err := json.Unmarshal(req.Payload, &payload); err != nil {
		return fmt.Errorf("decode image payload: %w", err)
	}
	if _, err := s.verifyKnowledgeUnchanged(ctx, req); err != nil {
		return err
	}
	return s.kgService.UpdateImageInfo(ctx, req.TargetKnowledgeID, payload.ChunkID, payload.ImageInfo)
}

// execReplaceSource replays a connector-sourced document replacement.
func (s *contentApprovalService) execReplaceSource(ctx context.Context, req *types.KBApprovalRequest) (string, error) {
	var payload types.ApprovalReplaceSourcePayload
	if err := json.Unmarshal(req.Payload, &payload); err != nil {
		return "", fmt.Errorf("decode replace payload: %w", err)
	}
	if payload.AttachmentID != "" {
		data, att, err := s.stageAttachmentForRequest(ctx, req, payload.AttachmentID)
		if err != nil {
			return "", err
		}
		payload.FetchedItem.Content = data
		payload.FetchedItem.FileName = att.OriginalFilename
	}
	if _, err := s.verifyKnowledgeUnchanged(ctx, req); err != nil {
		return "", err
	}
	knowledge, err := s.kgService.ReplaceKnowledgeFromDataSource(ctx, req.TargetKnowledgeID,
		&payload.FetchedItem, payload.Metadata, payload.TagIDs, payload.Channel)
	if err != nil {
		return "", err
	}
	if knowledge != nil {
		return knowledge.ID, nil
	}
	return req.TargetKnowledgeID, nil
}

// execDelete replays a document deletion; a vanished target is idempotent success.
func (s *contentApprovalService) execDelete(ctx context.Context, req *types.KBApprovalRequest) error {
	knowledge, err := s.kgService.GetKnowledgeByID(ctx, req.TargetKnowledgeID)
	if err != nil || knowledge == nil {
		// Already gone — the requested end state holds.
		return nil
	}
	if _, err := s.verifyKnowledgeUnchanged(ctx, req); err != nil {
		return err
	}
	return s.kgService.DeleteKnowledgeList(ctx, []string{req.TargetKnowledgeID})
}

// execMoveFolder replays a folder move for one document.
func (s *contentApprovalService) execMoveFolder(ctx context.Context, req *types.KBApprovalRequest) error {
	var payload types.ApprovalMoveFolderPayload
	if err := json.Unmarshal(req.Payload, &payload); err != nil {
		return fmt.Errorf("decode move payload: %w", err)
	}
	if _, err := s.verifyKnowledgeUnchanged(ctx, req); err != nil {
		return err
	}
	_, err := s.kgService.MoveKnowledgeToFolder(ctx, req.KnowledgeBaseID, []string{payload.KnowledgeID}, payload.FolderPath)
	return err
}

// execRenameFolder replays a folder rename; zero moved rows means conflict.
func (s *contentApprovalService) execRenameFolder(ctx context.Context, req *types.KBApprovalRequest) error {
	var payload types.ApprovalRenameFolderPayload
	if err := json.Unmarshal(req.Payload, &payload); err != nil {
		return fmt.Errorf("decode rename payload: %w", err)
	}
	moved, err := s.kgService.RenameKnowledgeFolder(ctx, req.KnowledgeBaseID, payload.FromPath, payload.ToPath)
	if err != nil {
		return err
	}
	if moved == 0 {
		return fmt.Errorf("%w: folder %s no longer contains documents", errApprovalConflict, payload.FromPath)
	}
	return nil
}

// execMoveKB re-admits and re-enqueues a cross-KB move.
func (s *contentApprovalService) execMoveKB(ctx context.Context, req *types.KBApprovalRequest) error {
	var payload types.ApprovalMoveKBPayload
	if err := json.Unmarshal(req.Payload, &payload); err != nil {
		return fmt.Errorf("decode move_kb payload: %w", err)
	}
	source, err := s.kbService.GetKnowledgeBaseByID(ctx, req.KnowledgeBaseID)
	if err != nil {
		return err
	}
	target, err := s.kbService.GetKnowledgeBaseByID(ctx, payload.TargetKBID)
	if err != nil {
		return err
	}
	mode := payload.Mode
	if mode == "" {
		mode = "reuse_vectors"
	}
	if err := s.validateMoveCompatibility(ctx, source, target, mode); err != nil {
		return fmt.Errorf("move no longer compatible: %w", err)
	}
	if _, err := s.verifyKnowledgeUnchanged(ctx, req); err != nil {
		return err
	}
	movePayload := types.KnowledgeMovePayload{
		TenantID:     req.TenantID,
		TaskID:       uuid.NewString(),
		KnowledgeIDs: []string{payload.KnowledgeID},
		SourceKBID:   req.KnowledgeBaseID,
		TargetKBID:   payload.TargetKBID,
		Mode:         mode,
		Initiator:    types.TaskInitiatorFromContext(ctx),
		Language:     types.LanguageFromContextOrDefault(ctx),
	}
	langfuse.InjectTracing(ctx, &movePayload)
	payloadBytes, err := json.Marshal(movePayload)
	if err != nil {
		return fmt.Errorf("marshal move payload: %w", err)
	}
	_, err = s.task.Enqueue(asynq.NewTask(types.TypeKnowledgeMove, payloadBytes,
		asynq.Queue(types.QueueMaintenance), asynq.MaxRetry(3), asynq.Timeout(2*time.Hour)))
	return err
}

// execChunkEdit replays a chunk edit/revert with revision conflict detection.
func (s *contentApprovalService) execChunkEdit(ctx context.Context, req *types.KBApprovalRequest) error {
	var payload types.ApprovalChunkEditPayload
	if err := json.Unmarshal(req.Payload, &payload); err != nil {
		return fmt.Errorf("decode chunk payload: %w", err)
	}
	chunk, err := s.chunkSvc.GetChunkByID(ctx, payload.ChunkID)
	if err != nil || chunk == nil {
		return fmt.Errorf("%w: chunk %s missing", errApprovalConflict, payload.ChunkID)
	}
	if req.BaseChunkRevision != nil && chunk.ContentRevision != *req.BaseChunkRevision {
		return fmt.Errorf("%w: chunk %s has new revisions", errApprovalConflict, payload.ChunkID)
	}
	if req.Operation == types.ApprovalOpChunkRevert {
		if payload.RevertRevision == nil {
			return fmt.Errorf("chunk_revert payload missing revision")
		}
		_, err = s.chunkSvc.RevertDocumentChunk(ctx, payload.ChunkID, *payload.RevertRevision, &chunk.ContentRevision)
		return err
	}
	expected := chunk.ContentRevision
	_, err = s.chunkSvc.UpdateDocumentChunk(ctx, payload.ChunkID, payload.Content, payload.IsEnabled, &expected)
	return err
}

// ---- FAQ / wiki executors ---------------------------------------------------------------

// execFAQCreate replays a FAQ entry creation.
func (s *contentApprovalService) execFAQCreate(ctx context.Context, req *types.KBApprovalRequest) error {
	var payload types.ApprovalFAQEntryPayload
	if err := json.Unmarshal(req.Payload, &payload); err != nil {
		return fmt.Errorf("decode faq payload: %w", err)
	}
	if payload.Payload == nil {
		return fmt.Errorf("faq_create payload missing entry")
	}
	_, err := s.kgService.CreateFAQEntry(ctx, req.KnowledgeBaseID, payload.Payload)
	return err
}

// execFAQUpdate replays FAQ entry mutations (update/questions/fields/tag).
func (s *contentApprovalService) execFAQUpdate(ctx context.Context, req *types.KBApprovalRequest) error {
	var payload types.ApprovalFAQEntryPayload
	if err := json.Unmarshal(req.Payload, &payload); err != nil {
		return fmt.Errorf("decode faq payload: %w", err)
	}
	switch {
	case payload.Payload != nil:
		_, err := s.kgService.UpdateFAQEntry(ctx, req.KnowledgeBaseID, payload.EntrySeqID, payload.Payload)
		return err
	case payload.Questions != nil:
		_, err := s.kgService.AddSimilarQuestions(ctx, req.KnowledgeBaseID, payload.EntrySeqID, payload.Questions)
		return err
	case payload.Fields != nil:
		return s.kgService.UpdateFAQEntryFieldsBatch(ctx, req.KnowledgeBaseID, payload.Fields)
	case payload.TagUpdates != nil:
		return s.kgService.UpdateFAQEntryTagBatch(ctx, req.KnowledgeBaseID, payload.TagUpdates)
	case payload.Delete != nil:
		return s.kgService.DeleteFAQEntries(ctx, req.KnowledgeBaseID, payload.Delete)
	default:
		return fmt.Errorf("faq_update payload missing operation")
	}
}

// execFAQDelete replays FAQ entry deletion.
func (s *contentApprovalService) execFAQDelete(ctx context.Context, req *types.KBApprovalRequest) error {
	var payload types.ApprovalFAQEntryPayload
	if err := json.Unmarshal(req.Payload, &payload); err != nil {
		return fmt.Errorf("decode faq payload: %w", err)
	}
	if len(payload.Delete) == 0 {
		return fmt.Errorf("faq_delete payload missing entries")
	}
	return s.kgService.DeleteFAQEntries(ctx, req.KnowledgeBaseID, payload.Delete)
}

// execFAQTagBatch replays a FAQ tag batch update.
func (s *contentApprovalService) execFAQTagBatch(ctx context.Context, req *types.KBApprovalRequest) error {
	var payload types.ApprovalFAQEntryPayload
	if err := json.Unmarshal(req.Payload, &payload); err != nil {
		return fmt.Errorf("decode faq payload: %w", err)
	}
	if payload.TagUpdates == nil {
		return fmt.Errorf("faq tag payload missing updates")
	}
	return s.kgService.UpdateFAQEntryTagBatch(ctx, req.KnowledgeBaseID, payload.TagUpdates)
}

// execFAQImport re-enqueues the original FAQ import task.
func (s *contentApprovalService) execFAQImport(ctx context.Context, req *types.KBApprovalRequest) error {
	var payload types.ApprovalFAQImportPayload
	if err := json.Unmarshal(req.Payload, &payload); err != nil {
		return fmt.Errorf("decode faq import payload: %w", err)
	}
	batch := &types.FAQBatchUpsertPayload{
		Mode:        "append",
		KnowledgeID: req.TargetKnowledgeID,
		TaskID:      uuid.NewString(),
	}
	if payload.InlineEntries != "" {
		if err := json.Unmarshal([]byte(payload.InlineEntries), &batch.Entries); err != nil {
			return fmt.Errorf("decode staged faq entries: %w", err)
		}
	} else if payload.StorageKey != "" {
		svc := s.resolveAttachmentFileService(ctx, req.TenantID)
		rc, err := svc.GetFile(ctx, payload.StorageKey)
		if err != nil {
			return fmt.Errorf("read staged faq entries: %w", err)
		}
		defer rc.Close()
		var buf bytes.Buffer
		if _, err := buf.ReadFrom(rc); err != nil {
			return err
		}
		if err := json.Unmarshal(buf.Bytes(), &batch.Entries); err != nil {
			return fmt.Errorf("decode staged faq entries: %w", err)
		}
	} else {
		return fmt.Errorf("faq_import payload missing entries")
	}
	_, err := s.kgService.UpsertFAQEntries(ctx, req.KnowledgeBaseID, batch)
	return err
}

// ---- wiki executors ---------------------------------------------------------------

// execWikiCreate replays a wiki page creation.
func (s *contentApprovalService) execWikiCreate(ctx context.Context, req *types.KBApprovalRequest) error {
	var payload types.ApprovalWikiPagePayload
	if err := json.Unmarshal(req.Payload, &payload); err != nil {
		return fmt.Errorf("decode wiki payload: %w", err)
	}
	if payload.Page == nil {
		return fmt.Errorf("wiki_create payload missing page")
	}
	_, err := s.wikiService.CreatePage(ctx, payload.Page)
	return err
}

// execWikiUpdate replays a wiki page update.
func (s *contentApprovalService) execWikiUpdate(ctx context.Context, req *types.KBApprovalRequest) error {
	var payload types.ApprovalWikiPagePayload
	if err := json.Unmarshal(req.Payload, &payload); err != nil {
		return fmt.Errorf("decode wiki payload: %w", err)
	}
	if payload.Page == nil {
		return fmt.Errorf("wiki_update payload missing page")
	}
	_, err := s.wikiService.UpdatePage(ctx, payload.Page)
	return err
}

// execWikiDelete replays a wiki page deletion.
func (s *contentApprovalService) execWikiDelete(ctx context.Context, req *types.KBApprovalRequest) error {
	var payload types.ApprovalWikiPagePayload
	if err := json.Unmarshal(req.Payload, &payload); err != nil {
		return fmt.Errorf("decode wiki payload: %w", err)
	}
	if payload.KBID == "" || payload.Slug == "" {
		return fmt.Errorf("wiki_delete payload missing page identity")
	}
	return s.wikiService.DeletePage(ctx, payload.KBID, payload.Slug)
}

// ---- sweep --------------------------------------------------------------------------

// SweepOnce runs one recovery pass. Invoked by the container ticker.
func (s *contentApprovalService) SweepOnce(ctx context.Context) error {
	now := s.now()

	// 1) Re-drive approved requests whose enqueue was lost.
	stale := now.Add(-approvalApprovedStaleAfter)
	if rows, err := s.repo.ListApprovedUnqueued(ctx, stale, 50); err == nil {
		for _, req := range rows {
			if err := s.enqueueApply(ctx, req, 1); err != nil {
				logger.Warnf(ctx, "Sweep re-enqueue approval %s failed: %v", req.ID, err)
			}
		}
	} else {
		logger.Warnf(ctx, "Sweep list approved approvals failed: %v", err)
	}

	// 2) Recover workers that died mid-apply.
	stuck := now.Add(-approvalApplyingStuckAfter)
	if rows, err := s.repo.ListStuckApplying(ctx, stuck, 50); err == nil {
		for _, req := range rows {
			if req.ResultKnowledgeID != "" {
				if err := s.finishApply(ctx, req, req.ResultKnowledgeID); err != nil {
					logger.Warnf(ctx, "Sweep finish stuck approval %s failed: %v", req.ID, err)
				}
				continue
			}
			if err := s.repo.UpdateStatus(ctx, req.ID, types.ApprovalStatusApplying, types.ApprovalStatusApproved, nil); err == nil {
				_ = s.enqueueApply(ctx, req, 1)
			}
		}
	}

	// 3) SLA overdue reminders (once per request).
	if rows, err := s.repo.ListDueUnreminded(ctx, now, 100); err == nil {
		for _, req := range rows {
			s.notifyOverdue(ctx, req)
			_ = s.repo.MarkReminded(ctx, req.ID, now)
		}
	}

	// 4) Attachment cleanup for terminal requests.
	cutoff := now.Add(-approvalTerminalRetention)
	if rows, err := s.repo.ListAttachmentKeysOlderThan(ctx, cutoff, []string{
		types.ApprovalStatusRejected, types.ApprovalStatusCancelled, types.ApprovalStatusConflicted,
	}, 200); err == nil {
		s.deleteAttachmentRows(ctx, rows)
	}
	appliedCutoff := now.Add(-approvalAppliedRetention)
	if rows, err := s.repo.ListAttachmentKeysOlderThan(ctx, appliedCutoff, []string{
		types.ApprovalStatusApplied,
	}, 200); err == nil {
		s.deleteAttachmentRows(ctx, rows)
	}
	return nil
}

// deleteAttachmentRows removes staged files then their rows.
func (s *contentApprovalService) deleteAttachmentRows(ctx context.Context, rows []*types.KBApprovalAttachment) {
	byRequest := map[string][]*types.KBApprovalAttachment{}
	for _, att := range rows {
		byRequest[att.RequestID] = append(byRequest[att.RequestID], att)
	}
	for requestID, atts := range byRequest {
		if req, err := s.repo.GetByID(ctx, requestID); err == nil && req != nil {
			svc := s.resolveAttachmentFileService(ctx, req.TenantID)
			for _, att := range atts {
				if att.StorageKey != "" {
					_ = svc.DeleteFile(ctx, att.StorageKey)
				}
			}
		}
		for _, att := range atts {
			_ = s.repo.DeleteAttachments(ctx, att.RequestID)
		}
	}
}

// ---- notifications -----------------------------------------------------------------

// pushDingTalkAsync fires the robot notification off-request.
func (s *contentApprovalService) pushDingTalkAsync(ctx context.Context, kind string, req *types.KBApprovalRequest, operator, comment string, recipientIDs ...string) {
	if s.dingtalk == nil {
		return
	}
	bgCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	go func() {
		defer cancel()
		s.dingtalk.NotifyApprovalEvent(bgCtx, kind, req, operator, comment, recipientIDs...)
	}()
}

// notifyApplicant sends a decision/outcome notification to the applicant.
func (s *contentApprovalService) notifyApplicant(ctx context.Context, req *types.KBApprovalRequest, kind, message, detail string) {
	if s.notifier == nil || req.ApplicantUserID == "" {
		return
	}
	title := fmt.Sprintf("审批结果：%s", req.TargetTitleSnapshot)
	body := message
	if detail != "" {
		body = message + "：" + detail
	}
	s.notifier.Notify(ctx, &types.Notification{
		TenantID:   req.TenantID,
		UserID:     req.ApplicantUserID,
		Kind:       kind,
		Title:      title,
		Body:       body,
		Link:       "/platform/approvals?tab=mine",
		SourceType: "kb_approval",
		SourceID:   req.ID,
	})
}

// notifyOverdue reminds reviewers of an overdue request.
func (s *contentApprovalService) notifyOverdue(ctx context.Context, req *types.KBApprovalRequest) {
	if s.notifier == nil {
		return
	}
	recipients := map[string]bool{}
	if s.memberRepo != nil {
		if members, err := s.memberRepo.ListByTenant(ctx, req.TenantID); err == nil {
			for _, m := range members {
				if types.TenantRole(m.Role).HasPermission(types.TenantRoleAdmin) && m.UserID != req.ApplicantUserID {
					recipients[m.UserID] = true
				}
			}
		}
	}
	if req.KnowledgeBaseID != "" {
		if kb, err := s.kbService.GetKnowledgeBaseByID(ctx, req.KnowledgeBaseID); err == nil && kb != nil &&
			kb.CreatorID != "" && kb.CreatorID != req.ApplicantUserID {
			recipients[kb.CreatorID] = true
		}
	}
	overdueRecipients := make([]string, 0, len(recipients))
	for userID := range recipients {
		overdueRecipients = append(overdueRecipients, userID)
	}
	s.pushDingTalkAsync(ctx, DingTalkKindOverdue, req, "", "", overdueRecipients...)
	for userID := range recipients {
		s.notifier.Notify(ctx, &types.Notification{
			TenantID:   req.TenantID,
			UserID:     userID,
			Kind:       "kb_approval.sla_due",
			Title:      fmt.Sprintf("审批超时提醒：%s", req.TargetTitleSnapshot),
			Body:       "该申请已超过审批时限，请尽快处理。",
			Link:       "/platform/approvals?tab=pending",
			SourceType: "kb_approval",
			SourceID:   req.ID,
		})
	}
}

// ---- small helpers -----------------------------------------------------------------

func containsID(ids []string, id string) bool {
	for _, candidate := range ids {
		if candidate == id {
			return true
		}
	}
	return false
}

func userIDOf(ctx context.Context) string {
	id, _ := types.UserIDFromContext(ctx)
	return id
}

// sha256Hex returns the lowercase hex digest of data.
func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// sanitizeApprovalError strips volatile internals from error messages before
// they are persisted for end users.
func sanitizeApprovalError(err error) string {
	msg := err.Error()
	runes := []rune(msg)
	if len(runes) > 500 {
		return string(runes[:500])
	}
	return msg
}

// approvalFailureCode maps an execution error to a stable failure code.
func approvalFailureCode(err error) string {
	var appErr *apperrors.AppError
	if errors.As(err, &appErr) {
		return fmt.Sprintf("app_%d", appErr.Code)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	return "execution_error"
}

// buildMultipartFileHeader rebuilds a genuine *multipart.FileHeader from
// staged bytes so the executor can call the original upload path unchanged.
func buildMultipartFileHeader(fileName string, data []byte) (*multipart.FileHeader, error) {
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormFile("file", filepath.Base(fileName))
	if err != nil {
		return nil, err
	}
	if _, err := part.Write(data); err != nil {
		return nil, err
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	reader := multipart.NewReader(&body, writer.Boundary())
	form, err := reader.ReadForm(int64(body.Len()) + 1<<20)
	if err != nil {
		return nil, err
	}
	headers := form.File["file"]
	if len(headers) == 0 {
		return nil, fmt.Errorf("rebuilt multipart form has no file part")
	}
	return headers[0], nil
}

// mediaTypeByExtension picks a conservative MIME type for staged files.
func mediaTypeByExtension(fileName string) string {
	if mt := mime.TypeByExtension(filepath.Ext(fileName)); mt != "" {
		return mt
	}
	return "application/octet-stream"
}

// validateMoveCompatibility wraps the shared transfer check so the executor
// fails with a user-actionable message when the target changed underneath.
func (s *contentApprovalService) validateMoveCompatibility(ctx context.Context, source, target *types.KnowledgeBase, mode string) error {
	if source == nil || target == nil {
		return fmt.Errorf("knowledge base missing")
	}
	var tenant *types.Tenant
	if s.tenantRepo != nil && source.TenantID > 0 {
		tenant, _ = s.tenantRepo.GetTenantByID(ctx, source.TenantID)
	}
	return access.ValidateKBTransferCompatibility(source, target, access.KBTransferMove, mode, tenant)
}

// decodeApprovalCandidateIDs parses the reviewer_candidates JSON column.
func decodeApprovalCandidateIDs(raw types.JSON) []string {
	if len(raw) == 0 {
		return nil
	}
	var ids []string
	if err := json.Unmarshal(raw, &ids); err != nil {
		return nil
	}
	return ids
}

// mapApprovalCandidateNames maps candidate IDs to display names, keeping order.
func mapApprovalCandidateNames(raw types.JSON, userName func(string) string) []string {
	ids := decodeApprovalCandidateIDs(raw)
	if len(ids) == 0 {
		return nil
	}
	names := make([]string, 0, len(ids))
	for _, id := range ids {
		names = append(names, userName(id))
	}
	return names
}

// applicantHoldsReviewRights reports whether userID could have reviewed this
// request on their own: KB creator or source-tenant admin/owner.
func (s *contentApprovalService) applicantHoldsReviewRights(ctx context.Context, req *types.KBApprovalRequest, userID string) bool {
	if req.KnowledgeBaseID != "" {
		if kb, err := s.kbService.GetKnowledgeBaseByID(ctx, req.KnowledgeBaseID); err == nil && kb != nil && kb.CreatorID == userID {
			return true
		}
	}
	if s.memberRepo != nil && req.TenantID > 0 {
		if member, err := s.memberRepo.Get(ctx, userID, req.TenantID); err == nil && member != nil &&
			types.TenantRole(member.Role).HasPermission(types.TenantRoleAdmin) {
			return true
		}
	}
	return false
}
