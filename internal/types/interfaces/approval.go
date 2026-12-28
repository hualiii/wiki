package interfaces

import (
	"context"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/hibiken/asynq"
)

// KnowledgeApprovalRepository stores approval requests and their staged
// attachments. Status transitions are guard-guarded updates: each mutator only
// moves a row from the expected source status, so concurrent reviews and
// retried workers converge instead of double-applying.
type KnowledgeApprovalRepository interface {
	// Create inserts one request. IdempotencyKey conflicts surface as
	// types.ErrApprovalIdempotencyConflict.
	Create(ctx context.Context, req *types.KBApprovalRequest) error
	// Delete removes one request row (submission rollback).
	Delete(ctx context.Context, id string) error
	// FindOpenByBatch returns the still-pending merged request for a batch
	// token, or (nil, nil) when none exists yet.
	FindOpenByBatch(ctx context.Context, kbID, batchID, applicantUserID string) (*types.KBApprovalRequest, error)
	// UpdatePayload replaces the payload JSON of one request.
	UpdatePayload(ctx context.Context, id string, payload types.JSON) error
	// GetByID loads a request by ID (no tenant filter; callers must
	// authorise).
	GetByID(ctx context.Context, id string) (*types.KBApprovalRequest, error)
	// List applies the filters of types.ApprovalListQuery (box semantics are
	// resolved by the service into concrete predicates).
	List(ctx context.Context, q *types.ApprovalListQuery, eligibleKBIDs []string, tenantAdmin bool) (*types.ApprovalListResult, error)
	// CountOpenByKnowledge returns how many open requests target each of the
	// given documents — used by the one-open-request-per-document rule.
	CountOpenByKnowledge(ctx context.Context, kbID, knowledgeID string, excludeID string) (int64, error)
	// CountPendingForApproval counts pending requests across the eligible KB
	// set, excluding ones filed by userID (self-review ban).
	CountPendingForApproval(ctx context.Context, tenantID uint64, eligibleKBIDs []string, tenantAdmin bool, userID string) (int64, error)
	// UpdateStatus performs a guarded transition and records the extra fields.
	// It returns sql.ErrNoRows-equivalent (gorm ErrRecordNotFound) when no row
	// matched the (id, fromStatus) guard.
	UpdateStatus(ctx context.Context, id, fromStatus, toStatus string, patch *types.KBApprovalRequest) error
	// ListApprovedUnqueued returns approved rows older than staleAfter whose
	// apply task may have been lost (enqueue-failure window).
	ListApprovedUnqueued(ctx context.Context, olderThan time.Time, limit int) ([]*types.KBApprovalRequest, error)
	// ListStuckApplying returns applying rows whose worker died.
	ListStuckApplying(ctx context.Context, olderThan time.Time, limit int) ([]*types.KBApprovalRequest, error)
	// ListDueUnreminded returns pending requests past their SLA with no
	// reminder sent yet.
	ListDueUnreminded(ctx context.Context, now time.Time, limit int) ([]*types.KBApprovalRequest, error)
	// MarkReminded stamps the SLA notification.
	MarkReminded(ctx context.Context, id string, at time.Time) error
	// EligibleReviewerKBIDs lists the KBs a non-admin user may review in the
	// workspace (currently: KBs they created).
	EligibleReviewerKBIDs(ctx context.Context, tenantID uint64, userID string) ([]string, error)
	// Stats aggregates request counters for the approval center.
	Stats(ctx context.Context, tenantID uint64, eligibleKBIDs []string, tenantAdmin bool, since time.Time) (*types.ApprovalStats, error)

	// CreateAttachment stores one staged-file record.
	CreateAttachment(ctx context.Context, att *types.KBApprovalAttachment) error
	// GetAttachment loads one attachment (caller authorises via its request).
	GetAttachment(ctx context.Context, requestID, attachmentID string) (*types.KBApprovalAttachment, error)
	// ListAttachments returns all attachments of a request.
	ListAttachments(ctx context.Context, requestID string) ([]*types.KBApprovalAttachment, error)
	// DeleteAttachments removes attachment rows (storage cleanup is the
	// service's job).
	DeleteAttachments(ctx context.Context, requestID string) error
	// ListAttachmentKeysOlderThan returns (requestID, storageKey, createdAt)
	// for attachments of terminal-status requests created before cutoff —
	// the sweeper's cleanup input.
	ListAttachmentKeysOlderThan(ctx context.Context, cutoff time.Time, statuses []string, limit int) ([]*types.KBApprovalAttachment, error)
}

// KnowledgeApprovalGate turns content mutations into approval requests when
// the target KB has content approval enabled. Implemented in the service
// package; injected into the knowledge/chunk/wiki services.
type KnowledgeApprovalGate interface {
	// CheckAndSubmit inspects the command; when the KB requires approval it
	// records a pending request (plus staged attachment) and returns
	// Submitted=true together with a *errors.AppError coded
	// ErrApprovalRequired. Otherwise it returns Submitted=false and the
	// caller proceeds with the normal write path.
	CheckAndSubmit(ctx context.Context, cmd *types.ApprovalMutationCommand) (*types.ApprovalDecision, error)
}

// ContentApprovalService implements the review workflow: listing, deciding,
// executing approved requests (asynq worker) and periodic sweeping.
type ContentApprovalService interface {
	// Review workflow
	List(ctx context.Context, q *types.ApprovalListQuery) (*types.ApprovalListResult, error)
	GetRequest(ctx context.Context, id string) (*types.KBApprovalRequest, error)
	CanReview(ctx context.Context, req *types.KBApprovalRequest) (bool, error)
	Approve(ctx context.Context, id, comment string) (*types.KBApprovalRequest, error)
	Reject(ctx context.Context, id, comment string) (*types.KBApprovalRequest, error)
	Cancel(ctx context.Context, id string) (*types.KBApprovalRequest, error)
	Retry(ctx context.Context, id string) (*types.KBApprovalRequest, error)
	PendingCount(ctx context.Context) (int64, error)
	Stats(ctx context.Context, windowDays int) (*types.ApprovalStats, error)
	GetAttachmentFile(ctx context.Context, requestID, attachmentID string) (*types.KBApprovalAttachment, error)
	// BatchReview approves or rejects multiple pending requests in one call.
	// Each item is independently permission-checked; failures don't block the rest.
	BatchReview(ctx context.Context, ids []string, action string, comment string) (*types.BatchReviewResult, error)
	ListAttachments(ctx context.Context, requestID string) ([]*types.KBApprovalAttachment, error)

	// TaskHandler implementation for the asynq mux ("approval:apply").
	Handle(ctx context.Context, task *asynq.Task) error
	// SweepOnce runs one recovery/reminder/cleanup pass: re-drives approved
	// requests whose enqueue was lost, resets stuck applying rows, sends SLA
	// overdue reminders and deletes expired staged attachments. Invoked by a
	// container-owned ticker, so it works in both asynq and Lite modes.
	SweepOnce(ctx context.Context) error
}
