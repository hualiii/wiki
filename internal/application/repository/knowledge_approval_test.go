package repository

import (
	"context"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func setupApprovalTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&types.KBApprovalRequest{}, &types.KBApprovalAttachment{}, &types.KnowledgeBase{}))
	return db
}

func makeApprovalRequest(t *testing.T, db *gorm.DB, status string) *types.KBApprovalRequest {
	t.Helper()
	req := &types.KBApprovalRequest{
		ID:                uuid.NewString(),
		TenantID:          7,
		KnowledgeBaseID:   "kb-1",
		Operation:         types.ApprovalOpUpdateInfo,
		Status:            status,
		ApplicantUserID:   "user-a",
		ApplicantTenantID: 7,
		TargetKnowledgeID: "doc-1",
		CreatedAt:         time.Now().UTC(),
		UpdatedAt:         time.Now().UTC(),
	}
	require.NoError(t, db.Create(req).Error)
	return req
}

func TestApprovalRepo_GuardedTransitions(t *testing.T) {
	db := setupApprovalTestDB(t)
	repo := NewKnowledgeApprovalRepository(db)
	ctx := context.Background()

	req := makeApprovalRequest(t, db, types.ApprovalStatusPending)

	// First approve wins.
	now := time.Now().UTC()
	require.NoError(t, repo.UpdateStatus(ctx, req.ID, types.ApprovalStatusPending, types.ApprovalStatusApproved,
		&types.KBApprovalRequest{ReviewerUserID: "reviewer", ReviewedAt: &now}))

	// The guarded transition from pending now misses: concurrent reviewers
	// converge instead of double-applying.
	require.ErrorIs(t, repo.UpdateStatus(ctx, req.ID, types.ApprovalStatusPending, types.ApprovalStatusRejected, nil),
		gorm.ErrRecordNotFound)

	// applying -> applied records the result id.
	require.NoError(t, repo.UpdateStatus(ctx, req.ID, types.ApprovalStatusApproved, types.ApprovalStatusApplying, nil))
	require.NoError(t, repo.UpdateStatus(ctx, req.ID, types.ApprovalStatusApplying, types.ApprovalStatusApplied,
		&types.KBApprovalRequest{ResultKnowledgeID: "doc-new", AppliedAt: &now}))

	loaded, err := repo.GetByID(ctx, req.ID)
	require.NoError(t, err)
	require.Equal(t, types.ApprovalStatusApplied, loaded.Status)
	require.Equal(t, "reviewer", loaded.ReviewerUserID)
	require.Equal(t, "doc-new", loaded.ResultKnowledgeID)
}

func TestApprovalRepo_ListBoxes(t *testing.T) {
	db := setupApprovalTestDB(t)
	repo := NewKnowledgeApprovalRepository(db)
	ctx := context.Background()

	pending := makeApprovalRequest(t, db, types.ApprovalStatusPending)
	_ = pending
	mine := makeApprovalRequest(t, db, types.ApprovalStatusApplied)
	mine.ApplicantUserID = "user-b"
	require.NoError(t, db.Save(mine).Error)

	// pending box: reviewer (admin of the tenant) sees others' requests only.
	res, err := repo.List(ctx, &types.ApprovalListQuery{
		Box: "pending", TenantID: 7, UserID: "reviewer", Page: 1, PageSize: 20,
	}, nil, true)
	require.NoError(t, err)
	require.EqualValues(t, 1, res.Total)

	// pending box excludes the applicant's own rows.
	res, err = repo.List(ctx, &types.ApprovalListQuery{
		Box: "pending", TenantID: 7, UserID: "user-a", Page: 1, PageSize: 20,
	}, nil, true)
	require.NoError(t, err)
	require.EqualValues(t, 0, res.Total)

	// submitted box returns the applicant's rows.
	res, err = repo.List(ctx, &types.ApprovalListQuery{
		Box: "submitted", TenantID: 7, UserID: "user-a", Page: 1, PageSize: 20,
	}, nil, true)
	require.NoError(t, err)
	require.EqualValues(t, 1, res.Total)

	// non-admin reviewer with an empty eligible set sees nothing.
	res, err = repo.List(ctx, &types.ApprovalListQuery{
		Box: "pending", TenantID: 7, UserID: "reviewer", Page: 1, PageSize: 20,
	}, []string{}, false)
	require.NoError(t, err)
	require.EqualValues(t, 0, res.Total)
}

func TestApprovalRepo_EligibleReviewerKBs(t *testing.T) {
	db := setupApprovalTestDB(t)
	repo := NewKnowledgeApprovalRepository(db)
	ctx := context.Background()

	require.NoError(t, db.Create(&types.KnowledgeBase{ID: "kb-mine", TenantID: 7, CreatorID: "user-a"}).Error)
	require.NoError(t, db.Create(&types.KnowledgeBase{ID: "kb-other", TenantID: 7, CreatorID: "user-b"}).Error)

	ids, err := repo.EligibleReviewerKBIDs(ctx, 7, "user-a")
	require.NoError(t, err)
	require.Equal(t, []string{"kb-mine"}, ids)
}

func TestApprovalRepo_CountPendingExcludesSelf(t *testing.T) {
	db := setupApprovalTestDB(t)
	repo := NewKnowledgeApprovalRepository(db)
	ctx := context.Background()
	_ = makeApprovalRequest(t, db, types.ApprovalStatusPending)

	// The applicant never counts their own request as "pending for me".
	count, err := repo.CountPendingForApproval(ctx, 7, nil, true, "user-a")
	require.NoError(t, err)
	require.EqualValues(t, 0, count)

	count, err = repo.CountPendingForApproval(ctx, 7, nil, true, "reviewer")
	require.NoError(t, err)
	require.EqualValues(t, 1, count)
}

func TestApprovalRepo_OpenRequestPerDocument(t *testing.T) {
	db := setupApprovalTestDB(t)
	repo := NewKnowledgeApprovalRepository(db)
	ctx := context.Background()
	req := makeApprovalRequest(t, db, types.ApprovalStatusPending)

	open, err := repo.CountOpenByKnowledge(ctx, "kb-1", "doc-1", "")
	require.NoError(t, err)
	require.EqualValues(t, 1, open)

	// Terminal statuses do not block new submissions.
	require.NoError(t, repo.UpdateStatus(ctx, req.ID, types.ApprovalStatusPending, types.ApprovalStatusRejected, nil))
	open, err = repo.CountOpenByKnowledge(ctx, "kb-1", "doc-1", "")
	require.NoError(t, err)
	require.EqualValues(t, 0, open)
}
