package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/hibiken/asynq"

	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// knowledgeApprovalGate records content-change commands as pending approval
// requests when the target KB enables content approval. It never executes
// anything and holds no reference to KnowledgeService — the executor lives in
// contentApprovalService, which depends on the service, not the other way
// around.
type knowledgeApprovalGate struct {
	repo            interfaces.KnowledgeApprovalRepository
	fileSvc         interfaces.FileService
	storageResolver interfaces.StorageBackendResolver
	tenantRepo      interfaces.TenantRepository
	audit           interfaces.AuditLogService
	notifier        *NotificationService
	settings        interfaces.SystemSettingService
	memberRepo      interfaces.TenantMemberRepository
	// task schedules the apply worker when a submission is auto-approved
	// (applicants holding review rights pass their own requests instantly).
	task interfaces.TaskEnqueuer
	// dingtalk pushes approval submissions into the configured robot group.
	dingtalk *DingTalkApprovalNotifier
	now  func() time.Time
}

// NewKnowledgeApprovalGate constructs the gate. All collaborators except the
// repository are optional; missing pieces degrade to "no staging / no
// notification" rather than blocking submissions.
func NewKnowledgeApprovalGate(
	repo interfaces.KnowledgeApprovalRepository,
	fileSvc interfaces.FileService,
	storageResolver interfaces.StorageBackendResolver,
	tenantRepo interfaces.TenantRepository,
	audit interfaces.AuditLogService,
	notifier *NotificationService,
	settings interfaces.SystemSettingService,
	memberRepo interfaces.TenantMemberRepository,
	task interfaces.TaskEnqueuer,
	dingtalk *DingTalkApprovalNotifier,
) interfaces.KnowledgeApprovalGate {
	return &knowledgeApprovalGate{
		repo:            repo,
		fileSvc:         fileSvc,
		storageResolver: storageResolver,
		tenantRepo:      tenantRepo,
		audit:           audit,
		notifier:        notifier,
		settings:        settings,
		memberRepo:      memberRepo,
		task:            task,
		dingtalk:        dingtalk,
		now:             func() time.Time { return time.Now().UTC() },
	}
}

// CheckAndSubmit implements the gate contract. When the KB does not require
// approval — or the caller is the approval executor or a trusted system
// writer — it returns Submitted=false and the caller proceeds normally.
func (g *knowledgeApprovalGate) CheckAndSubmit(ctx context.Context, cmd *types.ApprovalMutationCommand) (*types.ApprovalDecision, error) {
	if cmd == nil || cmd.KB == nil {
		return &types.ApprovalDecision{}, nil
	}
	// Trusted internal writers (chat history indexing, evaluation datasets,
	// web-search scratch KBs, wiki auto generation) bypass the gate.
	if types.SystemWriterFromContext(ctx) {
		return &types.ApprovalDecision{}, nil
	}
	// The approval executor replays approved commands through the normal
	// write paths; gating here would deadlock the apply.
	if types.ApprovalExecutionFromContext(ctx) {
		return &types.ApprovalDecision{}, nil
	}
	if !cmd.KB.ApprovalEnabled {
		return &types.ApprovalDecision{}, nil
	}
	// The review workflow itself (cancel, view) must never be gated.

	userID, _ := types.UserIDFromContext(ctx)
	callerTenantID := callerTenantForApproval(ctx, cmd.KB)

	req := &types.KBApprovalRequest{
		TenantID:            cmd.KB.TenantID,
		KnowledgeBaseID:     cmd.KB.ID,
		BatchID:             cmd.BatchID,
		Operation:           cmd.Operation,
		Status:              types.ApprovalStatusPending,
		Source:              approvalSourceFromChannel(ctx, cmd.Source),
		ApplicantUserID:     userID,
		ApplicantTenantID:   callerTenantID,
		TargetKnowledgeID:   cmd.TargetKnowledgeID,
		TargetTitleSnapshot: truncateApprovalTitle(cmd.TargetTitle),
		FolderPath:          cmd.FolderPath,
		Reason:              cmd.Reason,
		BaseUpdatedAt:       cmd.BaseUpdatedAt,
		BaseContentHash:     cmd.BaseContentHash,
		BaseChunkRevision:   cmd.BaseChunkRevision,
	}
	if cmd.IdempotencyKey != "" {
		key := cmd.IdempotencyKey
		req.IdempotencyKey = &key
	}

	if err := g.validateSubmission(ctx, cmd, req); err != nil {
		return nil, err
	}

	// Mint the request ID up-front so the decision can echo it even before
	// the row insert (the executor and attachments reference this ID).
	if req.ID == "" {
		req.ID = uuid.NewString()
	}

	// Multi-file uploads (folder / multi-select) merge into ONE request: the
	// upload handler tags every request of the batch with the same token.
	mergeToken := types.ApprovalMergeTokenFromContext(ctx)
	if mergeToken != "" && cmd.Operation == types.ApprovalOpCreateFile {
		return g.mergeOrCreateFolderRequest(ctx, cmd, req, userID, mergeToken)
	}

	// Only one open mutation per target document may exist at a time.
	if types.ApprovalMutationOperations[cmd.Operation] && cmd.TargetKnowledgeID != "" {
		open, err := g.repo.CountOpenByKnowledge(ctx, cmd.KB.ID, cmd.TargetKnowledgeID, "")
		if err != nil {
			logger.Errorf(ctx, "Approval gate open-request check failed: %v", err)
			return nil, apperrors.NewInternalServerError("审批校验失败，请稍后重试")
		}
		if open > 0 {
			return nil, apperrors.NewConflictError("该文档已有待审批的变更申请，请等待处理完成后再提交")
		}
	}

	// Serialize the deferred command.
	payloadBytes, err := json.Marshal(cmd.Payload)
	if err != nil {
		return nil, apperrors.NewBadRequestError("变更参数无法序列化: " + err.Error())
	}
	req.Payload = types.JSON(payloadBytes)
	if cmd.BeforeSnapshot != nil {
		snap, err := json.Marshal(cmd.BeforeSnapshot)
		if err == nil {
			req.BeforeSnapshot = types.JSON(snap)
		}
	}

	// Write attachment bytes to storage BEFORE the request row exists (no DB
	// dependency), then create the request, then record the attachment row —
	// its FK requires the request row to exist first. Executors resolve the
	// attachment via request_id, so the payload needs no attachment link.
	stagedKey := ""
	if cmd.Attachment != nil {
		key, err := g.stageAttachmentBytes(ctx, req.TenantID, cmd.Attachment)
		if err != nil {
			return nil, err
		}
		stagedKey = key
	}

	// Batch grouping: the first item of a bulk operation mints the batch ID.
	if req.BatchID == "" {
		req.BatchID = uuid.NewString()
	}

	// Review SLA.
	req.DueAt = g.slaDueAt(g.now())

	// Capture who should review this request (KB creator + source-tenant
	// admins, applicant excluded) so the approval center can show it.
	candidates := g.candidateReviewers(ctx, cmd.KB, req.TenantID, userID)
	if data, err := json.Marshal(candidates); err == nil {
		req.ReviewerCandidates = types.JSON(data)
	}
	// Merged folder uploads stay pending even when the applicant holds review
	// rights: the whole point is to review the batch as ONE item, and an
	// instant auto-approve would execute the first file before its siblings
	// join the request.
	autoApproved := g.applicantHasReviewRights(ctx, cmd.KB, req.TenantID, userID)

	if err := g.repo.Create(ctx, req); err != nil {
		if stagedKey != "" {
			_ = g.resolveKBFileService(ctx, req).DeleteFile(ctx, stagedKey)
		}
		logger.Errorf(ctx, "Failed to create approval request: %v", err)
		return nil, apperrors.NewInternalServerError("创建审批申请失败，请稍后重试")
	}
	// Persist the minted batch ID so sibling items can join the same batch.
	cmd.BatchID = req.BatchID

	if cmd.Attachment != nil {
		if err := g.recordAttachmentRow(ctx, req, stagedKey, cmd.Attachment, nil); err != nil {
			// Roll the whole submission back rather than leave a pending
			// request whose executor would fail on a missing attachment.
			_ = g.repo.Delete(ctx, req.ID)
			_ = g.resolveKBFileService(ctx, req).DeleteFile(ctx, stagedKey)
			return nil, err
		}
	}

	g.recordRequestedAudit(ctx, req)

	decision := &types.ApprovalDecision{Submitted: true, RequestID: req.ID, BatchID: req.BatchID, Status: types.ApprovalStatusPending}
	if autoApproved {
		// The applicant holds review rights: route the request straight to
		// execution instead of deadlocking a workspace whose only reviewers
		// are the applicant (self-review is otherwise banned).
		if err := g.autoApprove(ctx, req, userID); err != nil {
			logger.Warnf(ctx, "Auto-approve for %s failed, keeping pending: %v", req.ID, err)
		} else {
			decision.Status = types.ApprovalStatusApproved
		}
	} else {
		g.notifyReviewers(ctx, req, cmd.KB)
	}
	g.pushDingTalkAsync(ctx, decision.Status, req, req.ApplicantUserID, "", candidates...)

	logger.Infof(ctx, "Approval request created: id=%s kb=%s op=%s applicant=%s status=%s",
		req.ID, req.KnowledgeBaseID, req.Operation, req.ApplicantUserID, decision.Status)
	return decision, nil
}

// candidateReviewers lists the users eligible to review (KB creator plus
// source-tenant admins), excluding the applicant.
func (g *knowledgeApprovalGate) candidateReviewers(ctx context.Context, kb *types.KnowledgeBase, tenantID uint64, applicant string) []string {
	recipients := map[string]bool{}
	if kb != nil && kb.CreatorID != "" && kb.CreatorID != applicant {
		recipients[kb.CreatorID] = true
	}
	if g.memberRepo != nil && tenantID > 0 {
		if members, err := g.memberRepo.ListByTenant(ctx, tenantID); err == nil {
			for _, m := range members {
				if types.TenantRole(m.Role).HasPermission(types.TenantRoleAdmin) && m.UserID != applicant {
					recipients[m.UserID] = true
				}
			}
		}
	}
	ids := make([]string, 0, len(recipients))
	for id := range recipients {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// applicantHasReviewRights reports whether the submitter would have been able
// to review their own request: source-tenant admin/owner or KB creator.
func (g *knowledgeApprovalGate) applicantHasReviewRights(ctx context.Context, kb *types.KnowledgeBase, tenantID uint64, userID string) bool {
	if userID == "" {
		return false
	}
	if kb != nil && kb.CreatorID == userID {
		return true
	}
	if g.memberRepo != nil && tenantID > 0 {
		if member, err := g.memberRepo.Get(ctx, userID, tenantID); err == nil && member != nil &&
			types.TenantRole(member.Role).HasPermission(types.TenantRoleAdmin) {
			return true
		}
	}
	return false
}

// autoApprove flips a freshly created pending request to approved under the
// applicant's own name and schedules execution.
func (g *knowledgeApprovalGate) autoApprove(ctx context.Context, req *types.KBApprovalRequest, reviewer string) error {
	now := g.now()
	patch := &types.KBApprovalRequest{
		ReviewerUserID: reviewer,
		ReviewComment:  "提交人具备审批权限，系统自动通过",
		ReviewedAt:     &now,
	}
	if err := g.repo.UpdateStatus(ctx, req.ID, types.ApprovalStatusPending, types.ApprovalStatusApproved, patch); err != nil {
		return err
	}
	req.Status = types.ApprovalStatusApproved
	req.ReviewerUserID = reviewer
	req.ReviewComment = patch.ReviewComment
	req.ReviewedAt = &now

	recordKBActivity(ctx, g.audit, req.TenantID, req.KnowledgeBaseID,
		types.AuditActionApprovalApproved, "approval_request", req.ID,
		types.AuditOutcomeSuccess, map[string]any{
			"operation": req.Operation, "reviewer": reviewer, "auto": true,
		})
	g.notifyApplicantAuto(ctx, req)
	g.pushDingTalkAsync(ctx, types.ApprovalStatusApproved, req, req.ReviewerUserID, "提交人具备审批权限，系统自动通过")

	if g.task != nil {
		payload := types.ApprovalApplyPayload{
			RequestID: req.ID,
			TenantID:  req.TenantID,
			Initiator: types.TaskInitiatorFromContext(ctx),
			Language:  types.LanguageFromContextOrDefault(ctx),
		}
		if payloadBytes, err := json.Marshal(payload); err == nil {
			task := asynq.NewTask(types.TypeApprovalApply, payloadBytes,
				asynq.Queue(types.QueueMaintenance), asynq.MaxRetry(3), asynq.Timeout(2*time.Hour))
			if _, err := g.task.Enqueue(task); err != nil {
				// The sweep re-drives approved rows; the decision stands.
				logger.Warnf(ctx, "Auto-approved %s enqueue failed (sweep will recover): %v", req.ID, err)
			}
		}
	}
	return nil
}

// notifyApplicantAuto informs the submitter their request passed instantly.
func (g *knowledgeApprovalGate) notifyApplicantAuto(ctx context.Context, req *types.KBApprovalRequest) {
	if g.notifier == nil || req.ApplicantUserID == "" {
		return
	}
	g.notifier.Notify(ctx, &types.Notification{
		TenantID:   req.TenantID,
		UserID:     req.ApplicantUserID,
		Kind:       "kb_approval.approved",
		Title:      fmt.Sprintf("已自动通过：%s", req.TargetTitleSnapshot),
		Body:       "提交人具备审批权限，该变更已自动通过并开始执行。",
		Link:       "/platform/approvals?tab=mine",
		SourceType: "kb_approval",
		SourceID:   req.ID,
	})
}

// validateSubmission keeps obviously broken commands out of the queue.
func (g *knowledgeApprovalGate) validateSubmission(ctx context.Context, cmd *types.ApprovalMutationCommand, req *types.KBApprovalRequest) error {
	if req.Operation == "" {
		return apperrors.NewBadRequestError("缺少审批操作类型")
	}
	if req.ApplicantUserID == "" {
		return apperrors.NewUnauthorizedError("缺少申请人身份")
	}
	if types.ApprovalMutationOperations[req.Operation] && req.TargetKnowledgeID == "" &&
		req.Operation != types.ApprovalOpRenameFolder {
		return apperrors.NewBadRequestError("缺少变更目标文档")
	}
	if cmd.Attachment != nil && len(cmd.Attachment.Data) == 0 {
		return apperrors.NewBadRequestError("附件内容为空")
	}
	return nil
}

// stageAttachmentBytes writes the staged bytes to the KB tenant's storage
// backend (keys land in the {tenant}/exports/ namespace — the same staging
// namespace FAQ imports use). DB-free, so it may run before the request row.
func (g *knowledgeApprovalGate) stageAttachmentBytes(ctx context.Context, tenantID uint64, att *types.ApprovalPendingAttachment) (string, error) {
	svc := g.resolveKBFileService(ctx, &types.KBApprovalRequest{TenantID: tenantID})
	key, err := svc.SaveBytes(ctx, att.Data, tenantID, att.FileName, false)
	if err != nil {
		logger.Errorf(ctx, "Failed to stage approval attachment: %v", err)
		return "", apperrors.NewInternalServerError("暂存审批附件失败，请稍后重试")
	}
	return key, nil
}

// recordAttachmentRow inserts the attachment row once the request row exists
// (the FK requires it), computing the integrity digest at this point.
func (g *knowledgeApprovalGate) recordAttachmentRow(ctx context.Context, req *types.KBApprovalRequest, storageKey string, att *types.ApprovalPendingAttachment, fileMeta types.JSON) error {
	sum := sha256.Sum256(att.Data)
	if len(fileMeta) == 0 {
		fileMeta = types.JSON("{}")
	}
	record := &types.KBApprovalAttachment{
		RequestID:        req.ID,
		OriginalFilename: att.OriginalName,
		StorageKey:       storageKey,
		MimeType:         att.MimeType,
		Meta:             fileMeta,
		SizeBytes:        int64(len(att.Data)),
		SHA256:           hex.EncodeToString(sum[:]),
	}
	if err := g.repo.CreateAttachment(ctx, record); err != nil {
		logger.Errorf(ctx, "Failed to record approval attachment: %v", err)
		return apperrors.NewInternalServerError("记录审批附件失败，请稍后重试")
	}
	return nil
}

// resolveKBFileService resolves the KB-bound storage backend, falling back to
// the default service — mirroring knowledgeService.resolveFileService without
// the resource-catalog wrapper (staged files are cleaned explicitly).
func (g *knowledgeApprovalGate) resolveKBFileService(ctx context.Context, req *types.KBApprovalRequest) interfaces.FileService {
	kb := &types.KnowledgeBase{ID: req.KnowledgeBaseID, TenantID: req.TenantID}
	provider := kb.GetStorageProvider()
	tenant := g.tenantForStorage(ctx, req.TenantID)
	if g.storageResolver != nil && tenant != nil {
		baseDir := strings.TrimSpace(os.Getenv("LOCAL_STORAGE_BASE_DIR"))
		if svc, _, err := g.storageResolver.ResolveFileService(ctx, tenant, "", provider, baseDir); err == nil && svc != nil {
			return svc
		}
	}
	return g.fileSvc
}

// tenantForStorage resolves the owning tenant, preferring the in-context row.
func (g *knowledgeApprovalGate) tenantForStorage(ctx context.Context, tenantID uint64) *types.Tenant {
	if tenantID == 0 {
		return nil
	}
	if ctxTenant, ok := ctx.Value(types.TenantInfoContextKey).(*types.Tenant); ok && ctxTenant != nil && ctxTenant.ID == tenantID {
		return ctxTenant
	}
	if g.tenantRepo != nil {
		if loaded, err := g.tenantRepo.GetTenantByID(ctx, tenantID); err == nil {
			return loaded
		}
	}
	return nil
}

// slaDueAt computes the review deadline from the configured SLA.
func (g *knowledgeApprovalGate) slaDueAt(now time.Time) *time.Time {
	hours := int64(approvalDefaultSLAHours)
	if g.settings != nil {
		hours = g.settings.GetInt(context.Background(), approvalSLASettingKey, approvalSLAEnvName, approvalDefaultSLAHours)
	}
	if hours <= 0 {
		return nil
	}
	due := now.Add(time.Duration(hours) * time.Hour)
	return &due
}

// recordRequestedAudit writes the best-effort audit entry.
func (g *knowledgeApprovalGate) recordRequestedAudit(ctx context.Context, req *types.KBApprovalRequest) {
	recordKBActivity(ctx, g.audit, req.TenantID, req.KnowledgeBaseID,
		types.AuditActionApprovalRequested, "approval_request", req.ID,
		types.AuditOutcomeAccepted, map[string]any{
			"operation":     req.Operation,
			"applicant":     req.ApplicantUserID,
			"target_id":     req.TargetKnowledgeID,
			"batch_id":      req.BatchID,
			"request_title": req.TargetTitleSnapshot,
		})
}

// notifyReviewers informs the KB owner and workspace admins (minus the
// applicant) that a request awaits their review. Best-effort, never fails the
// submission.
func (g *knowledgeApprovalGate) notifyReviewers(ctx context.Context, req *types.KBApprovalRequest, kb *types.KnowledgeBase) {
	if g.notifier == nil {
		return
	}
	recipients := map[string]bool{}
	if kb.CreatorID != "" && kb.CreatorID != req.ApplicantUserID {
		recipients[kb.CreatorID] = true
	}
	if g.memberRepo != nil {
		if members, err := g.memberRepo.ListByTenant(ctx, req.TenantID); err == nil {
			for _, m := range members {
				if types.TenantRole(m.Role).HasPermission(types.TenantRoleAdmin) && m.UserID != req.ApplicantUserID {
					recipients[m.UserID] = true
				}
			}
		}
	}
	if len(recipients) == 0 {
		return
	}
	title := fmt.Sprintf("知识库有待审批变更：%s", req.TargetTitleSnapshot)
	if req.TargetTitleSnapshot == "" {
		title = fmt.Sprintf("知识库有待审批变更：%s", req.Operation)
	}
	for userID := range recipients {
		// Notifications belong to the source tenant so admins reviewing that
		// workspace see them in their bell.
		g.notifier.Notify(ctx, &types.Notification{
			TenantID:   req.TenantID,
			UserID:     userID,
			Kind:       "kb_approval.submitted",
			Title:      title,
			Body:       fmt.Sprintf("操作：%s；申请人已提交内容变更，等待审批。", req.Operation),
			Link:       "/platform/approvals?tab=pending",
			SourceType: "kb_approval",
			SourceID:   req.ID,
		})
	}
}

// ---- shared helpers --------------------------------------------------------------

// Constants for the SLA setting.
const (
	approvalSLASettingKey   = "approval.sla_hours"
	approvalSLAEnvName      = "APPROVAL_SLA_HOURS"
	approvalDefaultSLAHours = 72
)

// callerTenantForApproval resolves the applicant's own tenant. The execution
// tenant is rewritten to the source KB's workspace for shared-KB writers, so
// the authenticated caller identity — not the execution scope — is what gets
// recorded as applicant_tenant_id.
func callerTenantForApproval(ctx context.Context, kb *types.KnowledgeBase) uint64 {
	caller := types.CallerFromContext(ctx)
	if caller.TenantID != 0 {
		return caller.TenantID
	}
	if tenantID, ok := types.TenantIDFromContext(ctx); ok {
		return tenantID
	}
	if kb != nil {
		return kb.TenantID
	}
	return 0
}

// approvalSourceFromChannel maps the ingestion channel to a request source.
func approvalSourceFromChannel(ctx context.Context, explicit string) string {
	if explicit != "" {
		return explicit
	}
	return types.ApprovalSourceWeb
}

// truncateApprovalTitle keeps the title snapshot within its column.
func truncateApprovalTitle(title string) string {
	runes := []rune(title)
	if len(runes) > 200 {
		return string(runes[:200])
	}
	return title
}

// decodeApprovalPayload/encodeApprovalPayload round-trip payload JSON.
func decodeApprovalPayload[T any](raw types.JSON) (T, bool) {
	var out T
	if len(raw) == 0 {
		return out, false
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		var zero T
		return zero, false
	}
	return out, true
}

func encodeApprovalPayload(req *types.KBApprovalRequest, payload any) {
	if b, err := json.Marshal(payload); err == nil {
		req.Payload = types.JSON(b)
	}
}

// folderPayloadField extracts one shared field from the per-file create_file
// payload the handler built (all files of a batch carry the same values).
func folderPayloadField[T any](payload any, field string) T {
	if field == "" {
		if data, err := json.Marshal(payload); err == nil {
			var out T
			if err := json.Unmarshal(data, &out); err == nil {
				return out
			}
		}
		var zero T
		return zero
	}
	m, ok := payload.(map[string]any)
	if !ok {
		var zero T
		return zero
	}
	raw, ok := m[field]
	if !ok || raw == nil {
		var zero T
		return zero
	}
	if data, err := json.Marshal(raw); err == nil {
		var out T
		if err := json.Unmarshal(data, &out); err == nil {
			return out
		}
	}
	var zero T
	return zero
}

// mergeOrCreateFolderRequest folds every upload of one batch into a single
// pending create_folder request. Concurrent first-files are serialised by a
// partial unique index on (batch_id) where status='pending': the loser of the
// insert retries the lookup once and appends to the winner instead.
func (g *knowledgeApprovalGate) mergeOrCreateFolderRequest(
	ctx context.Context,
	cmd *types.ApprovalMutationCommand,
	req *types.KBApprovalRequest,
	userID, mergeToken string,
) (*types.ApprovalDecision, error) {
	perFile := folderPayloadField[types.ApprovalCreateFilePayload](cmd.Payload, "")
	fileMeta := folderFileMeta(perFile.FileName, perFile.FolderPath, perFile.CustomFileName, perFile.Metadata)

	// Fast path: a pending request for this batch already exists — append.
	existing, ferr := g.repo.FindOpenByBatch(ctx, cmd.KB.ID, mergeToken, userID)
	if ferr != nil {
		logger.Errorf(ctx, "Approval merge lookup failed: %v", ferr)
		return nil, apperrors.NewInternalServerError("审批校验失败，请稍后重试")
	}
	if existing != nil {
		return g.appendFileToRequest(ctx, existing, cmd.Attachment, fileMeta)
	}

	// Slow path: first file of the batch converts into the folder request.
	cmd.Operation = types.ApprovalOpCreateFolder
	req.Operation = types.ApprovalOpCreateFolder
	req.BatchID = mergeToken

	seed := types.ApprovalCreateFolderPayload{
		FolderPath:       perFile.FolderPath,
		EnableMultimodel: perFile.EnableMultimodel,
		TagIDs:           perFile.TagIDs,
		Channel:          perFile.Channel,
		ProcessConfig:    perFile.ProcessConfig,
	}
	if seedJSON, serr := json.Marshal(seed); serr == nil {
		req.Payload = types.JSON(seedJSON)
	}
	if req.TargetTitleSnapshot = truncateApprovalTitle(seed.FolderPath); req.TargetTitleSnapshot == "" {
		req.TargetTitleSnapshot = truncateApprovalTitle(cmd.TargetTitle)
	}

	// Capture reviewers + SLA exactly like the generic submission flow.
	candidates := g.candidateReviewers(ctx, cmd.KB, req.TenantID, userID)
	if data, err := json.Marshal(candidates); err == nil {
		req.ReviewerCandidates = types.JSON(data)
	}
	req.DueAt = g.slaDueAt(g.now())

	stagedKey, err := g.stageAttachmentBytes(ctx, req.TenantID, cmd.Attachment)
	if err != nil {
		return nil, err
	}

	if cerr := g.repo.Create(ctx, req); cerr != nil {
		if isUniqueViolation(cerr) {
			// A concurrent sibling won the insert: append to their request.
			winner, werr := g.repo.FindOpenByBatch(ctx, cmd.KB.ID, mergeToken, userID)
			if werr == nil && winner != nil {
				if _, aerr := g.appendFileToRequest(ctx, winner, cmd.Attachment, fileMeta); aerr != nil {
					_ = g.resolveKBFileService(ctx, req).DeleteFile(ctx, stagedKey)
					return nil, aerr
				}
				cmd.BatchID = winner.BatchID
				return &types.ApprovalDecision{
					Submitted: true,
					RequestID: winner.ID,
					BatchID:   winner.BatchID,
					Status:    winner.Status,
				}, nil
			}
		}
		_ = g.resolveKBFileService(ctx, req).DeleteFile(ctx, stagedKey)
		logger.Errorf(ctx, "Failed to create approval request: %v", cerr)
		return nil, apperrors.NewInternalServerError("创建审批申请失败，请稍后重试")
	}
	cmd.BatchID = req.BatchID

	if aerr := g.recordAttachmentRow(ctx, req, stagedKey, cmd.Attachment, fileMeta); aerr != nil {
		_ = g.repo.Delete(ctx, req.ID)
		_ = g.resolveKBFileService(ctx, req).DeleteFile(ctx, stagedKey)
		return nil, aerr
	}

	g.recordRequestedAudit(ctx, req)
	g.notifyReviewers(ctx, req, cmd.KB)
	g.pushDingTalkAsync(ctx, types.ApprovalStatusPending, req, req.ApplicantUserID, "", candidates...)

	logger.Infof(ctx, "Approval folder request created: id=%s kb=%s applicant=%s",
		req.ID, req.KnowledgeBaseID, req.ApplicantUserID)
	return &types.ApprovalDecision{
		Submitted: true,
		RequestID: req.ID,
		BatchID:   req.BatchID,
		Status:    types.ApprovalStatusPending,
	}, nil
}

// appendFileToRequest stages the bytes, records the attachment row with the
// per-file metadata and returns. The request row already exists, so no payload
// mutation is needed — the executor reads each file's parameters from its own
// attachment row.
func (g *knowledgeApprovalGate) appendFileToRequest(
	ctx context.Context,
	existing *types.KBApprovalRequest,
	att *types.ApprovalPendingAttachment,
	fileMeta types.JSON,
) (*types.ApprovalDecision, error) {
	if att == nil || len(att.Data) == 0 {
		return nil, apperrors.NewBadRequestError("附件内容为空")
	}
	key, err := g.stageAttachmentBytes(ctx, existing.TenantID, att)
	if err != nil {
		return nil, err
	}
	if err := g.recordAttachmentRow(ctx, existing, key, att, fileMeta); err != nil {
		_ = g.resolveKBFileService(ctx, existing).DeleteFile(ctx, key)
		return nil, err
	}
	logger.Infof(ctx, "Approval merged file appended: request=%s file=%s", existing.ID, att.FileName)
	return &types.ApprovalDecision{
		Submitted: true,
		RequestID: existing.ID,
		BatchID:   existing.BatchID,
		Status:    existing.Status,
	}, nil
}

// folderFileMeta packs the per-file replay parameters as attachment meta JSON.
func folderFileMeta(fileName, folderPath, customFileName string, metadata map[string]string) types.JSON {
	meta, err := json.Marshal(types.ApprovalFolderFile{
		FileName:       fileName,
		FolderPath:     folderPath,
		CustomFileName: customFileName,
		Metadata:       metadata,
	})
	if err != nil {
		return nil
	}
	return types.JSON(meta)
}

// pushDingTalkAsync fires the robot notification off-request. Failures are
// logged and never propagate: DingTalk is a convenience surface, the in-app
// notification is the source of truth.
func (g *knowledgeApprovalGate) pushDingTalkAsync(ctx context.Context, status string, req *types.KBApprovalRequest, operator, comment string, recipientIDs ...string) {
	if g.dingtalk == nil {
		return
	}
	bgCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	go func() {
		defer cancel()
		g.dingtalk.NotifyApprovalEvent(bgCtx, dingTalkEventForStatus(status), req, operator, comment, recipientIDs...)
	}()
}

// dingTalkEventForStatus maps a request status to the robot event kind.
func dingTalkEventForStatus(status string) string {
	switch status {
	case types.ApprovalStatusPending:
		return DingTalkKindSubmitted
	case types.ApprovalStatusApproved:
		return DingTalkKindAutoAllowed
	}
	return DingTalkKindSubmitted
}
