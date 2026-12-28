package types

import (
	"context"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// Context keys for the knowledge-base content approval feature. Both flags are
// set server-side only (approval worker, internal system flows); they are never
// parsed from user input, so callers cannot forge their way past the gate.
type approvalContextKey string

const (
	// ApprovalExecutionContextKey marks a context as "executing an approved
	// request". Set only by the approval apply worker, it makes the approval
	// gate a no-op so the trusted execution can reuse the normal write paths.
	ApprovalExecutionContextKey approvalContextKey = "approval_execution"
	// SystemWriterContextKey marks trusted internal flows (chat-history
	// indexing, evaluation datasets, web-search scratch KBs, wiki auto
	// generation) whose target KBs are system-owned; the approval gate skips
	// them so those pipelines keep working.
	SystemWriterContextKey approvalContextKey = "system_writer"
	// ApprovalMergeTokenContextKey carries the client-generated batch token.
	ApprovalMergeTokenContextKey approvalContextKey = "approval_merge_token"
)

// WithApprovalMergeToken tags a mutation as part of a multi-file batch that
// should be recorded as ONE approval request. The token comes from the upload
// handler form field; the gate merges only same-appender submissions into a
// still-pending request.
func WithApprovalMergeToken(ctx context.Context, token string) context.Context {
	return context.WithValue(ctx, ApprovalMergeTokenContextKey, token)
}

// ApprovalMergeTokenFromContext returns the batch token, if any.
func ApprovalMergeTokenFromContext(ctx context.Context) string {
	v, _ := ctx.Value(ApprovalMergeTokenContextKey).(string)
	return v
}

// WithApprovalExecution returns a context in which the approval gate lets every
// mutation through. Only the approval executor may use it.
func WithApprovalExecution(ctx context.Context) context.Context {
	return context.WithValue(ctx, ApprovalExecutionContextKey, true)
}

// ApprovalExecutionFromContext reports whether the current call chain is the
// approval executor applying an already-approved request.
func ApprovalExecutionFromContext(ctx context.Context) bool {
	v, _ := ctx.Value(ApprovalExecutionContextKey).(bool)
	return v
}

// WithSystemWriter returns a context that bypasses the approval gate for
// trusted internal writers.
func WithSystemWriter(ctx context.Context) context.Context {
	return context.WithValue(ctx, SystemWriterContextKey, true)
}

// SystemWriterFromContext reports whether the caller is a trusted internal flow.
func SystemWriterFromContext(ctx context.Context) bool {
	v, _ := ctx.Value(SystemWriterContextKey).(bool)
	return v
}

// Approval request lifecycle statuses.
const (
	ApprovalStatusPending    = "pending"    // awaiting review
	ApprovalStatusApproved   = "approved"   // approved, waiting for execution
	ApprovalStatusApplying   = "applying"   // execution in flight
	ApprovalStatusApplied    = "applied"    // executed successfully
	ApprovalStatusRejected   = "rejected"   // rejected by a reviewer
	ApprovalStatusCancelled  = "cancelled"  // withdrawn by the applicant
	ApprovalStatusFailed     = "failed"     // approved but execution failed, retryable
	ApprovalStatusConflicted = "conflicted" // target changed since submission
)

// IsTerminalApprovalStatus reports whether no further transition is possible.
func IsTerminalApprovalStatus(status string) bool {
	switch status {
	case ApprovalStatusApplied, ApprovalStatusRejected, ApprovalStatusCancelled, ApprovalStatusConflicted:
		return true
	}
	return false
}

// IsOpenApprovalStatus reports whether the request still blocks the target.
func IsOpenApprovalStatus(status string) bool {
	switch status {
	case ApprovalStatusPending, ApprovalStatusApproved, ApprovalStatusApplying:
		return true
	}
	return false
}

// Approval operations. The value is recorded on every request so lists,
// permissions and the executor can dispatch on it.
const (
	ApprovalOpCreateFile      = "create_file"
	ApprovalOpCreateFolder    = "create_folder"
	ApprovalOpCreateURL       = "create_url"
	ApprovalOpCreateManual    = "create_manual"
	ApprovalOpCreatePassage   = "create_passage"
	ApprovalOpUpdateInfo      = "update_info"
	ApprovalOpUpdateManual    = "update_manual"
	ApprovalOpUpdateImageInfo = "update_image_info"
	ApprovalOpReplaceSource   = "replace_source"
	ApprovalOpDelete          = "delete"
	ApprovalOpMoveFolder      = "move_folder"
	ApprovalOpRenameFolder    = "rename_folder"
	ApprovalOpMoveKB          = "move_kb"
	ApprovalOpMetadata        = "metadata"
	ApprovalOpChunkEdit       = "chunk_edit"
	ApprovalOpChunkRevert     = "chunk_revert"
	ApprovalOpFAQCreate       = "faq_create"
	ApprovalOpFAQUpdate       = "faq_update"
	ApprovalOpFAQDelete       = "faq_delete"
	ApprovalOpFAQTagBatch     = "faq_tag_batch"
	ApprovalOpFAQImport       = "faq_import"
	ApprovalOpWikiCreate      = "wiki_create"
	ApprovalOpWikiUpdate      = "wiki_update"
	ApprovalOpWikiDelete      = "wiki_delete"
)

// ApprovalMutationOperations lists operations that mutate an existing document;
// only one open request per target document may exist at a time.
var ApprovalMutationOperations = map[string]bool{
	ApprovalOpUpdateInfo:      true,
	ApprovalOpUpdateManual:    true,
	ApprovalOpUpdateImageInfo: true,
	ApprovalOpReplaceSource:   true,
	ApprovalOpDelete:          true,
	ApprovalOpMoveFolder:      true,
	ApprovalOpRenameFolder:    true,
	ApprovalOpMoveKB:          true,
	ApprovalOpMetadata:        true,
	ApprovalOpChunkEdit:       true,
	ApprovalOpChunkRevert:     true,
}

// Where the request came from.
const (
	ApprovalSourceWeb       = "web"
	ApprovalSourceAPI       = "api"
	ApprovalSourceSDK       = "sdk"
	ApprovalSourceAgent     = "agent"
	ApprovalSourceConnector = "connector"
	ApprovalSourceIM        = "im"
)

// KBApprovalRequest is one pending/executed content-change command. It never
// holds binary payloads — uploaded files live in kb_approval_attachments.
type KBApprovalRequest struct {
	// ID is the request UUID.
	ID string `json:"id" gorm:"type:varchar(36);primaryKey"`
	// TenantID is the tenant owning the target knowledge base (the source KB),
	// which can differ from the applicant's tenant for shared KBs.
	TenantID uint64 `json:"tenant_id" gorm:"not null;index"`
	// KnowledgeBaseID is the target KB.
	KnowledgeBaseID string `json:"knowledge_base_id" gorm:"type:varchar(36);not null;index:idx_approval_kb_status,priority:1"`
	// BatchID groups per-item requests created by one bulk operation; empty for single ops.
	BatchID string `json:"batch_id" gorm:"type:varchar(36);index"`
	// Operation is one of the ApprovalOp* constants.
	Operation string `json:"operation" gorm:"type:varchar(32);not null"`
	// Status is one of the ApprovalStatus* constants.
	Status string `json:"status" gorm:"type:varchar(24);not null;default:pending;index:idx_approval_kb_status,priority:2"`
	// Source records the entry point (ApprovalSource* constants).
	Source string `json:"source" gorm:"type:varchar(32)"`
	// ApplicantUserID is the requesting user; ApplicantTenantID their tenant.
	ApplicantUserID   string `json:"applicant_user_id" gorm:"type:varchar(36);not null;index:idx_approval_applicant,priority:1"`
	ApplicantTenantID uint64 `json:"applicant_tenant_id" gorm:"not null"`

	// TargetKnowledgeID points at the document being modified/deleted; empty
	// for creates and folder-level operations.
	TargetKnowledgeID string `json:"target_knowledge_id" gorm:"type:varchar(36);index:idx_approval_target,priority:1"`
	// TargetTitleSnapshot shows reviewers which document/title was seen at submit time.
	TargetTitleSnapshot string `json:"target_title_snapshot" gorm:"type:varchar(512)"`
	// FolderPath is the folder the change applies to ("" = root).
	FolderPath string `json:"folder_path" gorm:"type:varchar(1024)"`
	// Reason is the applicant's free-text justification.
	Reason string `json:"reason" gorm:"type:text"`
	// Payload carries the deferred mutation parameters as JSON.
	Payload JSON `json:"payload" gorm:"type:json"`
	// BeforeSnapshot summarises the original content for reviewer diffing.
	BeforeSnapshot JSON `json:"before_snapshot" gorm:"type:json"`
	// BaseUpdatedAt / BaseContentHash capture the submit-time version of the
	// target; the executor re-compares both before applying.
	BaseUpdatedAt     *time.Time `json:"base_updated_at"`
	BaseContentHash   string     `json:"base_content_hash" gorm:"type:varchar(128)"`
	BaseChunkRevision *int       `json:"base_chunk_revision"`

	// ReviewerUserID / ReviewComment / ReviewedAt record the review decision.
	ReviewerUserID string `json:"reviewer_user_id" gorm:"type:varchar(36)"`
	// ReviewerCandidates lists the user IDs eligible to review this request at
	// submission time (KB creator + source-tenant admins, applicant excluded).
	ReviewerCandidates JSON       `json:"reviewer_candidates" gorm:"type:json"`
	ReviewComment      string     `json:"review_comment" gorm:"type:text"`
	ReviewedAt         *time.Time `json:"reviewed_at"`

	// AppliedAt / FailedAt record execution outcomes, kept separate from the
	// review decision: approved does not imply applied.
	AppliedAt *time.Time `json:"applied_at"`
	FailedAt  *time.Time `json:"failed_at"`
	// ResultKnowledgeID links creates/replaces to the produced document so
	// retries never duplicate rows.
	ResultKnowledgeID string `json:"result_knowledge_id" gorm:"type:varchar(36)"`
	// FailureCode / FailureMessage describe execution failures with secrets stripped.
	FailureCode    string `json:"failure_code" gorm:"type:varchar(64)"`
	FailureMessage string `json:"failure_message" gorm:"type:text"`

	// DueAt is the review SLA deadline (submitted_at + configured hours);
	// RemindedAt marks the once-only overdue notification.
	DueAt      *time.Time `json:"due_at"`
	RemindedAt *time.Time `json:"reminded_at"`

	// IdempotencyKey optionally deduplicates client retries. NULL when unset —
	// the unique index only constrains non-NULL values (multiple NULLs allowed).
	IdempotencyKey *string `json:"idempotency_key" gorm:"type:varchar(128);uniqueIndex"`

	CreatedAt time.Time `json:"created_at" gorm:"index:idx_approval_kb_status,priority:3;index:idx_approval_applicant,priority:2"`
	UpdatedAt time.Time `json:"updated_at"`

	// Display-only fields resolved by the service layer (never persisted).
	ApplicantName          string   `json:"applicant_name" gorm:"-"`
	ReviewerName           string   `json:"reviewer_name" gorm:"-"`
	ReviewerCandidateNames []string `json:"reviewer_candidate_names" gorm:"-"`
}

// TableName pins the GORM table name.
func (KBApprovalRequest) TableName() string { return "kb_approval_requests" }

// BeforeCreate assigns the UUID primary key.
func (r *KBApprovalRequest) BeforeCreate(*gorm.DB) error {
	if r.ID == "" {
		r.ID = uuid.NewString()
	}
	return nil
}

// KBApprovalAttachment references one staged file for a request. Bytes live in
// the KB tenant's storage backend ({tenant}/exports/ namespace) — never inside
// the payload JSON.
type KBApprovalAttachment struct {
	ID               string    `json:"id" gorm:"type:varchar(36);primaryKey"`
	RequestID        string    `json:"request_id" gorm:"type:varchar(36);not null;index"`
	OriginalFilename string    `json:"original_filename" gorm:"type:varchar(512)"`
	StorageKey       string    `json:"storage_key" gorm:"type:varchar(1024);not null"`
	MimeType         string    `json:"mime_type" gorm:"type:varchar(128)"`
	SizeBytes        int64     `json:"size_bytes"`
	SHA256           string    `json:"sha256" gorm:"type:varchar(64)"`
	CreatedAt        time.Time `json:"created_at"`
	// Meta holds the per-file replay parameters (folder path, custom file
	// name, metadata) for merged folder uploads. Never persisted in the
	// request payload so concurrent appends cannot lose each other's entries.
	Meta JSON `json:"meta" gorm:"type:json"`
}

// TableName pins the GORM table name.
func (KBApprovalAttachment) TableName() string { return "kb_approval_attachments" }

// BeforeCreate assigns the UUID primary key.
func (a *KBApprovalAttachment) BeforeCreate(*gorm.DB) error {
	if a.ID == "" {
		a.ID = uuid.NewString()
	}
	return nil
}

// ---- Deferred mutation payloads -------------------------------------------------
//
// Each payload round-trips the exact parameters the entry point would have
// passed through, so the executor can replay the original service call.

// ApprovalCreateFilePayload defers a file upload; the bytes are in the attachment.
type ApprovalCreateFilePayload struct {
	FolderPath          string                     `json:"folder_path,omitempty"`
	FileName            string                     `json:"file_name,omitempty"`
	Metadata            map[string]string          `json:"metadata,omitempty"`
	EnableMultimodel    *bool                      `json:"enable_multimodel,omitempty"`
	CustomFileName      string                     `json:"custom_file_name,omitempty"`
	TagIDs              []string                   `json:"tag_ids,omitempty"`
	Channel             string                     `json:"channel,omitempty"`
	ProcessConfig       *KnowledgeProcessOverrides `json:"process_config,omitempty"`
	AttachmentID        string                     `json:"attachment_id,omitempty"`
	ReplacesKnowledgeID string                     `json:"replaces_knowledge_id,omitempty"` // connector replace flow
}

// ApprovalCreateFolderPayload aggregates a multi-file (folder / multi-select)
// upload into ONE review request. Each staged file appends an entry here plus
// one attachment row; the executor replays every entry.
type ApprovalCreateFolderPayload struct {
	FolderPath       string                     `json:"folder_path,omitempty"`
	Files            []ApprovalFolderFile       `json:"files,omitempty"`
	EnableMultimodel *bool                      `json:"enable_multimodel,omitempty"`
	TagIDs           []string                   `json:"tag_ids,omitempty"`
	Channel          string                     `json:"channel,omitempty"`
	ProcessConfig    *KnowledgeProcessOverrides `json:"process_config,omitempty"`
}

// ApprovalFolderFile is one staged file of a folder upload.
type ApprovalFolderFile struct {
	FileName       string            `json:"file_name"`
	FolderPath     string            `json:"folder_path,omitempty"`
	CustomFileName string            `json:"custom_file_name,omitempty"`
	Metadata       map[string]string `json:"metadata,omitempty"`
}

// ApprovalCreateURLPayload defers a URL import; fetching happens at apply time.
type ApprovalCreateURLPayload struct {
	URL              string                     `json:"url"`
	FileName         string                     `json:"file_name,omitempty"`
	FileType         string                     `json:"file_type,omitempty"`
	EnableMultimodel *bool                      `json:"enable_multimodel,omitempty"`
	Title            string                     `json:"title,omitempty"`
	TagIDs           []string                   `json:"tag_ids,omitempty"`
	Channel          string                     `json:"channel,omitempty"`
	ProcessConfig    *KnowledgeProcessOverrides `json:"process_config,omitempty"`
	FolderPath       string                     `json:"folder_path,omitempty"`
}

// ApprovalCreateManualPayload defers a manual document; content is small text.
type ApprovalCreateManualPayload struct {
	ManualKnowledgePayload
	FolderPath string `json:"folder_path,omitempty"`
}

// ApprovalUpdateInfoPayload defers a document info/metadata edit. Pointer
// fields mirror UpdateKnowledgeRequest semantics (nil = untouched).
type ApprovalUpdateInfoPayload struct {
	Title          *string `json:"title,omitempty"`
	Description    *string `json:"description,omitempty"`
	CustomMetadata JSON    `json:"custom_metadata,omitempty"`
}

// ApprovalUpdateManualPayload defers a manual document content edit.
type ApprovalUpdateManualPayload struct {
	Title   *string `json:"title,omitempty"`
	Content *string `json:"content,omitempty"`
	Status  *string `json:"status,omitempty"`
}

// ApprovalUpdateImageInfoPayload defers an image caption/OCR correction.
type ApprovalUpdateImageInfoPayload struct {
	ChunkID   string `json:"chunk_id"`
	ImageInfo string `json:"image_info"`
}

// ApprovalReplaceSourcePayload defers a connector-sourced replacement.
type ApprovalReplaceSourcePayload struct {
	FetchedItem
	Metadata     map[string]string `json:"metadata,omitempty"`
	TagIDs       []string          `json:"tag_ids,omitempty"`
	Channel      string            `json:"channel,omitempty"`
	AttachmentID string            `json:"attachment_id,omitempty"`
}

// ApprovalDeletePayload defers a document deletion.
type ApprovalDeletePayload struct {
	KnowledgeID string `json:"knowledge_id"`
}

// ApprovalMoveFolderPayload defers moving documents into a folder.
type ApprovalMoveFolderPayload struct {
	KnowledgeID string `json:"knowledge_id"`
	FolderPath  string `json:"folder_path"`
}

// ApprovalRenameFolderPayload defers a folder rename; the request is
// folder-scoped, not document-scoped.
type ApprovalRenameFolderPayload struct {
	FromPath string `json:"from_path"`
	ToPath   string `json:"to_path"`
}

// ApprovalMoveKBPayload defers a cross-KB move of one document.
type ApprovalMoveKBPayload struct {
	KnowledgeID string `json:"knowledge_id"`
	TargetKBID  string `json:"target_kb_id"`
	Mode        string `json:"mode,omitempty"`
}

// ApprovalMetadataPayload defers a batch tag update for one document.
type ApprovalMetadataPayload struct {
	KnowledgeID string   `json:"knowledge_id"`
	TagIDs      []string `json:"tag_ids"`
}

// ApprovalChunkEditPayload defers a chunk content edit or revert.
type ApprovalChunkEditPayload struct {
	ChunkID          string  `json:"chunk_id"`
	KnowledgeID      string  `json:"knowledge_id"`
	Content          *string `json:"content,omitempty"`
	IsEnabled        *bool   `json:"is_enabled,omitempty"`
	ExpectedRevision *int    `json:"expected_revision,omitempty"`
	RevertRevision   *int    `json:"revert_revision,omitempty"` // set for chunk_revert
}

// ApprovalFAQEntryPayload defers FAQ entry mutations; exactly one action field
// is set per request and the executor dispatches on it.
type ApprovalFAQEntryPayload struct {
	EntrySeqID int64                      `json:"entry_seq_id,omitempty"` // 0 for create/batch ops
	Payload    *FAQEntryPayload           `json:"payload,omitempty"`      // create/update entry
	Questions  []string                   `json:"questions,omitempty"`    // AddSimilarQuestions
	Fields     *FAQEntryFieldsBatchUpdate `json:"fields,omitempty"`       // UpdateFAQEntryFieldsBatch
	TagUpdates map[int64]*int64           `json:"tag_updates,omitempty"`  // UpdateFAQEntryTagBatch
	Delete     []int64                    `json:"delete,omitempty"`       // DeleteFAQEntries
}

// ApprovalFAQImportPayload defers an FAQ bulk import; entries spill to storage
// when large, mirroring UpsertFAQEntries.
type ApprovalFAQImportPayload struct {
	EntryCount    int    `json:"entry_count"`
	StorageKey    string `json:"storage_key,omitempty"` // staged entries JSON when large
	InlineEntries string `json:"inline_entries,omitempty"`
	AttachmentID  string `json:"attachment_id,omitempty"`
}

// ApprovalWikiPagePayload defers interactive wiki page mutations.
type ApprovalWikiPagePayload struct {
	Page    *WikiPage `json:"page,omitempty"`
	KBID    string    `json:"kb_id,omitempty"`
	Slug    string    `json:"slug,omitempty"`
	Version int       `json:"version,omitempty"` // revert target
}

// ---- Gate inputs/outputs --------------------------------------------------------

// ApprovalPendingAttachment is an in-memory staged file handed to the gate.
type ApprovalPendingAttachment struct {
	Data         []byte
	FileName     string
	MimeType     string
	OriginalName string
}

// ApprovalMutationCommand describes one deferred mutation for the gate.
type ApprovalMutationCommand struct {
	// KB is the already-resolved target knowledge base.
	KB *KnowledgeBase
	// Operation is an ApprovalOp* constant.
	Operation string
	// Source records the entry point; derived from the caller when empty.
	Source string
	// TargetKnowledgeID / TargetTitle / FolderPath annotate the request.
	TargetKnowledgeID string
	TargetTitle       string
	FolderPath        string
	// Reason is the applicant-provided justification (may be empty).
	Reason string
	// Payload is the JSON-serialisable deferred command.
	Payload any
	// BeforeSnapshot summarises the original state for diffing (optional).
	BeforeSnapshot any
	// BaseUpdatedAt / BaseContentHash / BaseChunkRevision capture the submit-time
	// version of the target document/chunk for conflict detection.
	BaseUpdatedAt     *time.Time
	BaseContentHash   string
	BaseChunkRevision *int
	// BatchID groups bulk operations; created on the first item when empty and
	// echoed back so callers can propagate it to sibling items.
	BatchID string
	// IdempotencyKey optionally deduplicates client retries.
	IdempotencyKey string
	// Attachment stages one uploaded file when the mutation carries bytes.
	Attachment *ApprovalPendingAttachment
}

// ApprovalDecision is the gate's verdict.
type ApprovalDecision struct {
	// Submitted is true when the mutation was recorded as a request (the
	// caller must return an approval_required response, never execute).
	Submitted bool
	// RequestID / BatchID identify the created request(s).
	RequestID string
	BatchID   string
	// Status is the request status after submission: "pending" normally,
	// "approved" when the applicant holds review rights and the request was
	// auto-approved (single-reviewer workspaces would otherwise deadlock).
	Status string
}

// ---- Query / API DTOs ------------------------------------------------------------

// ApprovalListQuery filters approval list endpoints.
type ApprovalListQuery struct {
	Box             string // pending | submitted | records
	TenantID        uint64 // resolved by the handler from context
	UserID          string // resolved by the handler from context
	KnowledgeBaseID string
	Status          string
	Operation       string
	BatchID         string
	Keyword         string
	ApplicantUserID string
	StartTime       *time.Time
	EndTime         *time.Time
	Page            int
	PageSize        int
}

// ApprovalListResult is a page of requests.
type ApprovalListResult struct {
	Items    []*KBApprovalRequest `json:"items"`
	Total    int64                `json:"total"`
	Page     int                  `json:"page"`
	PageSize int                  `json:"page_size"`
}

// ApprovalStats summarises request volumes for the approval center.
type ApprovalStats struct {
	PendingForMe   int64            `json:"pending_for_me"`
	SubmittedByMe  int64            `json:"submitted_by_me"`
	MyOpen         int64            `json:"my_open"`
	ByStatus       map[string]int64 `json:"by_status"`
	ApprovalRate   float64          `json:"approval_rate"`
	AvgReviewHours float64          `json:"avg_review_hours"`
	WindowDays     int              `json:"window_days"`
	PerKB          []ApprovalKBStat `json:"per_kb,omitempty"`
}

// ApprovalKBStat counts requests per knowledge base.
type ApprovalKBStat struct {
	KnowledgeBaseID   string `json:"knowledge_base_id"`
	KnowledgeBaseName string `json:"knowledge_base_name"`
	PendingCount      int64  `json:"pending_count"`
	TotalCount        int64  `json:"total_count"`
}

// BatchReviewResult reports per-request success/failure for batch operations.
type BatchReviewResult struct {
	Succeeded []string              `json:"succeeded"`
	Failed    []BatchReviewFailure  `json:"failed"`
}

// BatchReviewFailure describes one request that could not be reviewed.
type BatchReviewFailure struct {
	ID    string `json:"id"`
	Error string `json:"error"`
}

// BatchReviewRequest is the body for batch approve/reject endpoints.
type BatchReviewRequest struct {
	IDs     []string `json:"ids" binding:"required,min=1,max=100"`
	Action  string   `json:"action" binding:"required,oneof=approve reject"`
	Comment string   `json:"comment"`
}

// ApprovalReviewRequest is the approve/reject body.
type ApprovalReviewRequest struct {
	Comment string `json:"comment"`
}

// ApprovalReviewerContext bundles the identity needed to decide review rights.
type ApprovalReviewerContext struct {
	UserID         string
	TenantID       uint64
	TenantRole     TenantRole
	IsSourceTenant bool
}
