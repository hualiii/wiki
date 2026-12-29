package service

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/repository"
	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

var synonymTenants7 = []uint64{7}

func synonymTestContext(t *testing.T, tenantID uint64) context.Context {
	t.Helper()
	return context.WithValue(t.Context(), types.TenantIDContextKey, tenantID)
}

func newSynonymTestService(t *testing.T) (*SynonymService, *gorm.DB) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "synonyms.db")), &gorm.Config{Logger: logger.Discard})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	require.NoError(t, db.AutoMigrate(&types.SynonymGroup{}))
	return NewSynonymService(repository.NewSynonymGroupRepository(db)), db
}

func TestSynonymGroupValidate(t *testing.T) {
	group := &types.SynonymGroup{Terms: types.SynonymTerms{" 赵工 ", "赵纪民", "vbt", "VBT", "", "  "}}
	require.NoError(t, group.Validate())
	// Trimming drops empties; case-insensitive dedup keeps the first spelling.
	require.Equal(t, types.SynonymTerms{"赵工", "赵纪民", "vbt"}, group.Terms)

	require.Error(t, (&types.SynonymGroup{Terms: types.SynonymTerms{"只一个词"}}).Validate())
	require.Error(t, (&types.SynonymGroup{Terms: types.SynonymTerms{"", "  "}}).Validate())
	require.Error(t, (&types.SynonymGroup{
		Terms: types.SynonymTerms{strings.Repeat("长", 129), "第二个"},
	}).Validate())
	tooMany := make(types.SynonymTerms, types.MaxSynonymTermsPerGroup+1)
	for i := range tooMany {
		tooMany[i] = "词" + string(rune('a'+i%26)) + string(rune('0'+i/26))
	}
	require.Error(t, (&types.SynonymGroup{Terms: tooMany}).Validate())
}

func TestSynonymServiceCRUDAndTenantIsolation(t *testing.T) {
	svc, _ := newSynonymTestService(t)
	ctx := synonymTestContext(t, 7)

	created, err := svc.CreateGroup(ctx, &types.SynonymGroup{
		Terms:       types.SynonymTerms{"轴承座圈", "内圈套"},
		Description: "轴承部件",
	})
	require.NoError(t, err)
	require.NotEmpty(t, created.ID)
	require.Equal(t, uint64(7), created.TenantID)

	groups, err := svc.ListGroups(ctx)
	require.NoError(t, err)
	require.Len(t, groups, 1)

	// A second tenant must not see (or update) the first tenant's groups.
	otherCtx := synonymTestContext(t, 99)
	otherGroups, err := svc.ListGroups(otherCtx)
	require.NoError(t, err)
	require.Empty(t, otherGroups)
	_, err = svc.UpdateGroup(otherCtx, 99, created.ID, nil, nil, nil)
	require.Error(t, err)
	require.Error(t, svc.DeleteGroup(otherCtx, 99, created.ID))

	updated, err := svc.UpdateGroup(ctx, 7, created.ID,
		types.SynonymTerms{"轴承座圈", "内圈套", "座圈"},
		strPtr("轴承部件（更新）"), boolPtr(false))
	require.NoError(t, err)
	require.Equal(t, "轴承部件（更新）", updated.Description)
	require.False(t, updated.Enabled)

	require.NoError(t, svc.DeleteGroup(ctx, 7, created.ID))
	groups, err = svc.ListGroups(ctx)
	require.NoError(t, err)
	require.Empty(t, groups)

	// Unknown ids surface the typed not-found error.
	err = svc.DeleteGroup(ctx, 7, "missing-id")
	var appErr *apperrors.AppError
	require.ErrorAs(t, err, &appErr)
	require.Equal(t, apperrors.ErrNotFound, appErr.Code)
}

// Expansion must reflect CRUD immediately: the shared singleton cache is
// invalidated on every write.
func TestSynonymExpansionFollowsCRUD(t *testing.T) {
	svc, _ := newSynonymTestService(t)
	ctx := synonymTestContext(t, 7)

	require.Equal(t, "赵工的职责", svc.ExpandQuery(ctx, synonymTenants7, "赵工的职责"))

	created, err := svc.CreateGroup(ctx, &types.SynonymGroup{
		Terms: types.SynonymTerms{"赵工", "赵纪民", "老板"},
	})
	require.NoError(t, err)

	expanded := svc.ExpandQuery(ctx, synonymTenants7, "赵工的职责")
	require.Contains(t, expanded, "赵纪民")
	require.Contains(t, expanded, "老板")

	// Disabling the group stops the expansion right away.
	_, err = svc.UpdateGroup(ctx, 7, created.ID, nil, nil, boolPtr(false))
	require.NoError(t, err)
	require.Equal(t, "赵工的职责", svc.ExpandQuery(ctx, synonymTenants7, "赵工的职责"))

	// Re-enabling and deleting behave symmetrically.
	_, err = svc.UpdateGroup(ctx, 7, created.ID, nil, nil, boolPtr(true))
	require.NoError(t, err)
	require.Contains(t, svc.ExpandQuery(ctx, synonymTenants7, "赵工的职责"), "赵纪民")
	require.NoError(t, svc.DeleteGroup(ctx, 7, created.ID))
	require.Equal(t, "赵工的职责", svc.ExpandQuery(ctx, synonymTenants7, "赵工的职责"))
}

func TestExpandQueryMatchingSemantics(t *testing.T) {
	svc, _ := newSynonymTestService(t)
	ctx := synonymTestContext(t, 7)
	expand := func(query string) string { return svc.ExpandQuery(ctx, synonymTenants7, query) }

	_, err := svc.CreateGroup(ctx, &types.SynonymGroup{
		Terms: types.SynonymTerms{"赵工", "赵纪民", "老板"},
	})
	require.NoError(t, err)
	_, err = svc.CreateGroup(ctx, &types.SynonymGroup{
		Terms:   types.SynonymTerms{"VBT测试", "振动带宽测试"},
		Enabled: true,
	})
	require.NoError(t, err)

	// Exact token match and expansion of the remaining group terms.
	expanded := expand("赵工的岗位职责")
	require.Contains(t, expanded, "赵纪民")
	require.NotContains(t, expanded, "振动带宽测试")

	// Substring containment matches multi-character terms even if the
	// tokenizer splits them (works under both the cgo jieba and the
	// whitespace-cutting nocgo stub).
	expanded = expand("请解释振动带宽测试的标准")
	require.Contains(t, expanded, "VBT测试")

	// English terms match case-insensitively and never duplicate terms the
	// query already contains.
	expanded = expand("vbt测试要跑多久")
	require.Contains(t, expanded, "振动带宽测试")
	require.NotContains(t, strings.ToLower(expanded), " vbt测试")

	// Unrelated queries are returned unchanged.
	require.Equal(t, "今天天气怎么样", expand("今天天气怎么样"))

	// Disabled groups must not expand.
	personGroups, _ := svc.ListGroups(ctx)
	var personGroupID string
	for _, group := range personGroups {
		if group.Terms[0] == "赵工" {
			personGroupID = group.ID
			break
		}
	}
	require.NotEmpty(t, personGroupID)
	_, err = svc.UpdateGroup(ctx, 7, personGroupID, nil, nil, boolPtr(false))
	require.NoError(t, err)
	require.Equal(t, "赵工的岗位职责", expand("赵工的岗位职责"))
}

// The match preview shares the same matching semantics as the expansion.
func TestMatchGroupsPreview(t *testing.T) {
	svc, _ := newSynonymTestService(t)
	ctx := synonymTestContext(t, 7)
	_, err := svc.CreateGroup(ctx, &types.SynonymGroup{Terms: types.SynonymTerms{"赵工", "赵纪民", "老板"}})
	require.NoError(t, err)

	matched, expanded, err := svc.MatchGroups(ctx, "老板今天在吗")
	require.NoError(t, err)
	require.Len(t, matched, 1)
	require.Equal(t, "赵纪民", matched[0].Terms[1])
	require.Contains(t, expanded, "赵工")

	matched, expanded, err = svc.MatchGroups(ctx, "无关查询")
	require.NoError(t, err)
	require.Empty(t, matched)
	require.Equal(t, "无关查询", expanded)
}

func strPtr(s string) *string { return &s }
