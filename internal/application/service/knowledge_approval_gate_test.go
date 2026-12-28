package service

import (
	"context"
	"encoding/json"
	"io"
	stderrors "errors"
	"mime/multipart"
	"testing"

	apprepo "github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/hibiken/asynq"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// gateTestFileService is a fakeFileService that satisfies the FileService
// surface the approval gate touches (SaveBytes / GetFile / DeleteFile).
type gateTestFileService struct {
	saved map[string][]byte
	seq   int
}

func (f *gateTestFileService) CheckConnectivity(context.Context) error { return nil }

func (f *gateTestFileService) SaveFile(context.Context, *multipart.FileHeader, uint64, string) (string, error) {
	return "", stderrors.New("not implemented")
}

func (f *gateTestFileService) SaveBytes(_ context.Context, data []byte, _ uint64, fileName string, _ bool) (string, error) {
	if f.saved == nil {
		f.saved = map[string][]byte{}
	}
	f.seq++
	key := "fake://approval/" + fileName
	f.saved[key] = append([]byte(nil), data...)
	return key, nil
}

func (f *gateTestFileService) GetFile(_ context.Context, filePath string) (io.ReadCloser, error) {
	if data, ok := f.saved[filePath]; ok {
		return io.NopCloser(newBytesReader(data)), nil
	}
	return nil, stderrors.New("not found: " + filePath)
}

func (f *gateTestFileService) GetFileURL(context.Context, string) (string, error) {
	return "", nil
}

func (f *gateTestFileService) DeleteFile(_ context.Context, filePath string) error {
	delete(f.saved, filePath)
	return nil
}

func (f *gateTestFileService) CopyFile(context.Context, string, uint64, string) (string, error) {
	return "", stderrors.New("not implemented")
}

func newBytesReader(b []byte) *byteReader { return &byteReader{data: b} }

type byteReader struct{ data []byte }

func (r *byteReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, io.EOF
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, nil
}

// fakeEnqueuer records enqueued apply tasks so auto-approval tests can
// verify execution was scheduled.
type fakeEnqueuer struct{ tasks []*asynq.Task }

func (f *fakeEnqueuer) Enqueue(task *asynq.Task, _ ...asynq.Option) (*asynq.TaskInfo, error) {
	f.tasks = append(f.tasks, task)
	return &asynq.TaskInfo{ID: "task"}, nil
}

// newApprovalGateForTest builds the gate over an in-memory database holding
// the two approval tables (with their FK constraints, matching production).
func newApprovalGateForTest(t *testing.T) (interfaces.KnowledgeApprovalGate, *gateTestFileService) {
	return newApprovalGateForTestWithEnqueuer(t, nil)
}

func approvalGateTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	// SQLite ignores FK constraints unless the pragma is on; force it so the
	// attachment→request FK is enforced exactly as in PostgreSQL.
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	require.NoError(t, db.Exec("PRAGMA foreign_keys = ON").Error)
	// Mirror the production migrations (incl. the attachment→request FK) so
	// FK violations reproduce here exactly as they do against PostgreSQL.
	require.NoError(t, db.Exec(`CREATE TABLE kb_approval_requests (
		id VARCHAR(36) PRIMARY KEY,
		tenant_id INTEGER NOT NULL,
		knowledge_base_id VARCHAR(36) NOT NULL,
		batch_id VARCHAR(36),
		operation VARCHAR(32) NOT NULL,
		status VARCHAR(24) NOT NULL DEFAULT 'pending',
		source VARCHAR(32) NOT NULL DEFAULT '',
		applicant_user_id VARCHAR(36) NOT NULL,
		applicant_tenant_id INTEGER NOT NULL,
		target_knowledge_id VARCHAR(36),
		target_title_snapshot VARCHAR(512) NOT NULL DEFAULT '',
		folder_path VARCHAR(1024) NOT NULL DEFAULT '',
		reason TEXT NOT NULL DEFAULT '',
		payload TEXT NOT NULL DEFAULT '{}',
		before_snapshot TEXT,
		base_updated_at DATETIME,
		base_content_hash VARCHAR(128) NOT NULL DEFAULT '',
		base_chunk_revision INTEGER,
		reviewer_user_id VARCHAR(36) NOT NULL DEFAULT '',
		review_comment TEXT NOT NULL DEFAULT '',
		reviewed_at DATETIME,
		applied_at DATETIME,
		failed_at DATETIME,
		result_knowledge_id VARCHAR(36) NOT NULL DEFAULT '',
		failure_code VARCHAR(64) NOT NULL DEFAULT '',
		failure_message TEXT NOT NULL DEFAULT '',
		due_at DATETIME,
		reminded_at DATETIME,
		idempotency_key VARCHAR(128),
		reviewer_candidates TEXT NOT NULL DEFAULT '[]',
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	)`).Error)
	require.NoError(t, db.Exec(`CREATE TABLE kb_approval_attachments (
		id VARCHAR(36) PRIMARY KEY,
		request_id VARCHAR(36) NOT NULL REFERENCES kb_approval_requests(id) ON DELETE CASCADE,
		original_filename VARCHAR(512) NOT NULL DEFAULT '',
		storage_key VARCHAR(1024) NOT NULL,
		mime_type VARCHAR(128) NOT NULL DEFAULT '',
		size_bytes INTEGER NOT NULL DEFAULT 0,
		sha256 VARCHAR(64) NOT NULL DEFAULT '',
		meta TEXT NOT NULL DEFAULT '{}',
		created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
	)`).Error)
	return db
}

func newApprovalGateForTestWithEnqueuer(t *testing.T, enq interfaces.TaskEnqueuer) (interfaces.KnowledgeApprovalGate, *gateTestFileService) {
	t.Helper()
	db := approvalGateTestDB(t)
	repo := apprepo.NewKnowledgeApprovalRepositoryForTest(db)
	files := &gateTestFileService{}
	return NewKnowledgeApprovalGate(repo, files, nil, nil, nil, nil, nil, nil, enq, nil), files
}

// Regression: staging an attachment must not violate the attachment→request
// FK. The gate used to insert the attachment before the request row existed,
// with request_id='' — surfacing as "记录审批附件失败" on every gated upload.
func TestApprovalGateStagesAttachmentWithRequestFK(t *testing.T) {
	gate, files := newApprovalGateForTest(t)
	ctx := types.WithCaller(
		types.WithExecutionTenant(context.Background(), 7),
		types.Caller{TenantID: 7, UserID: "uploader", Role: types.TenantRoleContributor},
	)
	// Auth middleware stamps both the caller and the bare user-ID key.
	ctx = context.WithValue(ctx, types.UserIDContextKey, "uploader")

	kb := &types.KnowledgeBase{ID: "kb-1", TenantID: 7, Type: "document", ApprovalEnabled: true}
	decision, err := gate.CheckAndSubmit(ctx, &types.ApprovalMutationCommand{
		KB:        kb,
		Operation: types.ApprovalOpCreateFile,
		Payload: types.ApprovalCreateFilePayload{
			FileName: "doc.pdf",
		},
		Attachment: &types.ApprovalPendingAttachment{
			Data:         []byte("pdf-bytes"),
			FileName:     "doc.pdf",
			OriginalName: "doc.pdf",
		},
	})
	require.NoError(t, err)
	require.True(t, decision.Submitted)
	require.NotEmpty(t, decision.RequestID)
	require.Len(t, files.saved, 1, "staged file should exist")
}

// A plain contributor submission stays pending, records the candidate
// reviewers (KB creator, admins) and schedules nothing.
func TestApprovalGateContributorSubmissionStaysPendingWithCandidates(t *testing.T) {
	db := approvalGateTestDB(t)
	repo := apprepo.NewKnowledgeApprovalRepositoryForTest(db)
	enq := &fakeEnqueuer{}
	files := &gateTestFileService{}
	gate := NewKnowledgeApprovalGate(repo, files, nil, nil, nil, nil, nil, nil, enq, nil)
	require.NoError(t, db.Exec("INSERT INTO kb_approval_requests (id, tenant_id, knowledge_base_id, operation, status, applicant_user_id, applicant_tenant_id) VALUES ('seed', 7, 'kb-1', 'delete', 'applied', 'someone', 7)").Error)

	ctx := types.WithCaller(
		types.WithExecutionTenant(context.Background(), 7),
		types.Caller{TenantID: 7, UserID: "editor-1", Role: types.TenantRoleContributor},
	)
	ctx = context.WithValue(ctx, types.UserIDContextKey, "editor-1")

	kb := &types.KnowledgeBase{ID: "kb-1", TenantID: 7, Type: "document", ApprovalEnabled: true, CreatorID: "creator-1"}
	decision, err := gate.CheckAndSubmit(ctx, &types.ApprovalMutationCommand{
		KB:                kb,
		Operation:         types.ApprovalOpUpdateInfo,
		TargetKnowledgeID: "doc-1",
		Payload:           types.ApprovalUpdateInfoPayload{},
	})
	require.NoError(t, err)
	require.True(t, decision.Submitted)
	require.Equal(t, types.ApprovalStatusPending, decision.Status)
	require.Empty(t, enq.tasks, "plain editors must not self-execute")

	stored, err := repo.GetByID(context.Background(), decision.RequestID)
	require.NoError(t, err)
	require.Contains(t, string(stored.ReviewerCandidates), "creator-1")
	require.Equal(t, types.ApprovalStatusPending, stored.Status)
}

// Applicants holding review rights (here: the KB creator) are auto-approved
// and their change is scheduled for execution immediately.
func TestApprovalGateCreatorSubmissionAutoApproved(t *testing.T) {
	db := approvalGateTestDB(t)
	repo := apprepo.NewKnowledgeApprovalRepositoryForTest(db)
	enq := &fakeEnqueuer{}
	files := &gateTestFileService{}
	gate := NewKnowledgeApprovalGate(repo, files, nil, nil, nil, nil, nil, nil, enq, nil)

	ctx := types.WithCaller(
		types.WithExecutionTenant(context.Background(), 7),
		types.Caller{TenantID: 7, UserID: "creator-1", Role: types.TenantRoleAdmin},
	)
	ctx = context.WithValue(ctx, types.UserIDContextKey, "creator-1")

	kb := &types.KnowledgeBase{ID: "kb-1", TenantID: 7, Type: "document", ApprovalEnabled: true, CreatorID: "creator-1"}
	decision, err := gate.CheckAndSubmit(ctx, &types.ApprovalMutationCommand{
		KB:                kb,
		Operation:         types.ApprovalOpUpdateInfo,
		TargetKnowledgeID: "doc-1",
		Payload:           types.ApprovalUpdateInfoPayload{},
	})
	require.NoError(t, err)
	require.True(t, decision.Submitted)
	require.Equal(t, types.ApprovalStatusApproved, decision.Status)
	require.Len(t, enq.tasks, 1, "auto-approved requests must be scheduled for execution")

	stored, err := repo.GetByID(context.Background(), decision.RequestID)
	require.NoError(t, err)
	require.Equal(t, types.ApprovalStatusApproved, stored.Status)
	require.Equal(t, "creator-1", stored.ReviewerUserID)
}

// Two uploads sharing a merge token collapse into ONE create_folder request
// with two staged attachments and two payload entries.
func TestApprovalGateMergesFolderUploadsIntoOneRequest(t *testing.T) {
	db := approvalGateTestDB(t)
	repo := apprepo.NewKnowledgeApprovalRepositoryForTest(db)
	files := &gateTestFileService{}
	gate := NewKnowledgeApprovalGate(repo, files, nil, nil, nil, nil, nil, nil, &fakeEnqueuer{}, nil)

	ctx := types.WithCaller(
		types.WithExecutionTenant(context.Background(), 7),
		types.Caller{TenantID: 7, UserID: "creator-1", Role: types.TenantRoleAdmin},
	)
	ctx = context.WithValue(ctx, types.UserIDContextKey, "creator-1")
	kb := &types.KnowledgeBase{ID: "kb-1", TenantID: 7, Type: "document", ApprovalEnabled: true, CreatorID: "creator-1"}

	mk := func(name string) *types.ApprovalMutationCommand {
		return &types.ApprovalMutationCommand{
			KB:        kb,
			Operation: types.ApprovalOpCreateFile,
			Payload: types.ApprovalCreateFilePayload{
				FileName:       name,
				FolderPath:     "docs",
				CustomFileName: "docs/" + name,
			},
			Attachment: &types.ApprovalPendingAttachment{
				Data: []byte("data-" + name), FileName: name, OriginalName: name,
			},
		}
	}

	first, err := gate.CheckAndSubmit(ctx2(ctx, "folder-token"), mk("a.txt"))
	require.NoError(t, err)
	require.True(t, first.Submitted)
	require.Equal(t, types.ApprovalStatusPending, first.Status, "merged batch stays pending for unified review")

	second, err := gate.CheckAndSubmit(ctx2(ctx, "folder-token"), mk("b.txt"))
	require.NoError(t, err)
	require.True(t, second.Submitted)
	require.Equal(t, first.RequestID, second.RequestID, "same batch must merge into one request")
	require.Equal(t, types.ApprovalStatusPending, second.Status)

	stored, err := repo.GetByID(context.Background(), first.RequestID)
	require.NoError(t, err)
	require.Equal(t, types.ApprovalOpCreateFolder, stored.Operation)
	require.Equal(t, "docs", stored.TargetTitleSnapshot)

	atts, err := repo.ListAttachments(context.Background(), first.RequestID)
	require.NoError(t, err)
	require.Len(t, atts, 2)

	var payload types.ApprovalCreateFolderPayload
	require.NoError(t, json.Unmarshal(stored.Payload, &payload))
	require.Empty(t, stored.ReviewerUserID, "merged batch must not auto-approve")

	// Each attachment carries its own replay parameters.
	for _, att := range atts {
		var meta types.ApprovalFolderFile
		require.NoError(t, json.Unmarshal(att.Meta, &meta))
		require.NotEmpty(t, meta.FileName)
		require.Equal(t, "docs", meta.FolderPath)
	}
}

func ctx2(base context.Context, token string) context.Context {
	return types.WithApprovalMergeToken(base, token)
}
