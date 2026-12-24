package repository

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestSearchKnowledgeInScopesFolderRestriction pins the keyword-search side of
// folder-scoped shares: each scope's folder condition applies in SQL, scoped
// conditions stay isolated per scope, and path boundaries are respected.
func TestSearchKnowledgeInScopesFolderRestriction(t *testing.T) {
	db := setupKnowledgeTestDB(t)
	// SearchKnowledgeInScopes joins knowledge_bases for the KB display name.
	require.NoError(t, db.Exec(`
		CREATE TABLE IF NOT EXISTS knowledge_bases (
		    id VARCHAR(36) PRIMARY KEY,
		    tenant_id INTEGER NOT NULL,
		    name VARCHAR(255) NOT NULL DEFAULT '',
		    type VARCHAR(32) NOT NULL DEFAULT 'document',
		    deleted_at DATETIME
		);
		INSERT INTO knowledge_bases (id, tenant_id, name, type) VALUES
		    ('kb-a', 2, 'KB A', 'document'),
		    ('kb-own', 1, 'KB Own', 'document');
	`).Error)
	repo := NewKnowledgeRepository(db)
	require.NoError(t, db.Exec(`
		INSERT INTO knowledges (id, tenant_id, knowledge_base_id, type, title, parse_status, folder_path)
		VALUES ('tk6', 2, 'kb-a', 'file', 'TK6 manual', 'completed', '产品资料'),
		       ('tk5', 2, 'kb-a', 'file', 'TK5 guide', 'completed', '产品资料/TK6'),
		       ('backup', 2, 'kb-a', 'file', '产品资料备份 doc', 'completed', '产品资料备份'),
		       ('salary', 2, 'kb-a', 'file', 'salary policy', 'completed', '内部管理'),
		       ('own-doc', 1, 'kb-own', 'file', 'own doc', 'completed', '')
	`).Error)

	scopes := func(ss ...types.KnowledgeSearchScope) []types.KnowledgeSearchScope { return ss }
	folder := func(tenantID uint64, kbID, folder string) types.KnowledgeSearchScope {
		p := folder
		return types.KnowledgeSearchScope{TenantID: tenantID, KBID: kbID, FolderPath: &p}
	}

	for _, tc := range []struct {
		name   string
		scopes []types.KnowledgeSearchScope
		want   []string
	}{
		{
			name:   "whole-KB scope sees everything",
			scopes: scopes(types.KnowledgeSearchScope{TenantID: 2, KBID: "kb-a"}),
			want:   []string{"tk6", "tk5", "backup", "salary"},
		},
		{
			name:   "folder scope hides sibling folders and respects boundaries",
			scopes: scopes(folder(2, "kb-a", "产品资料")),
			want:   []string{"tk6", "tk5"},
		},
		{
			name:   "deep folder scope hides the parent's own docs",
			scopes: scopes(folder(2, "kb-a", "产品资料/TK6")),
			want:   []string{"tk5"},
		},
		{
			name:   "mixed scopes union their subtrees",
			scopes: scopes(folder(2, "kb-a", "产品资料"), folder(2, "kb-a", "内部管理")),
			want:   []string{"tk6", "tk5", "salary"},
		},
		{
			name:   "own KB and granted folder coexist",
			scopes: scopes(types.KnowledgeSearchScope{TenantID: 1, KBID: "kb-own"}, folder(2, "kb-a", "产品资料")),
			want:   []string{"own-doc", "tk6", "tk5"},
		},
		{
			name:   "scope isolation keeps one scope's folder from widening another",
			scopes: scopes(types.KnowledgeSearchScope{TenantID: 1, KBID: "kb-own"}, folder(2, "kb-a", "产品资料/TK6")),
			want:   []string{"own-doc", "tk5"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows, _, total, err := repo.SearchKnowledgeInScopes(
				context.Background(), tc.scopes, "", 0, 50, nil,
			)
			require.NoError(t, err)
			var ids []string
			for _, row := range rows {
				ids = append(ids, row.ID)
			}
			assert.ElementsMatch(t, tc.want, ids)
			assert.Equal(t, int64(len(tc.want)), total, "total must match the restricted row count")
		})
	}
}

// TestListPaged_GrantedFolderScopes pins the repository-side clipping of the
// document list: rows outside granted subtrees never enter the page or total.
func TestListPaged_GrantedFolderScopes(t *testing.T) {
	db := setupKnowledgeTestDB(t)
	repo := NewKnowledgeRepository(db)
	require.NoError(t, db.Exec(`
		INSERT INTO knowledges (id, tenant_id, knowledge_base_id, type, title, parse_status, folder_path)
		VALUES ('tk6', 2, 'kb-a', 'file', 'TK6 manual', 'completed', '产品资料'),
		       ('tk5', 2, 'kb-a', 'file', 'TK5 guide', 'completed', '产品资料/TK6'),
		       ('salary', 2, 'kb-a', 'file', 'salary policy', 'completed', '内部管理'),
		       ('rootdoc', 2, 'kb-a', 'file', 'root doc', 'completed', '')
	`).Error)

	product := "产品资料"
	both := []*string{&product}
	ctx := context.Background()

	rows, total, err := repo.ListPagedKnowledgeByKnowledgeBaseID(ctx, 2, "kb-a",
		&types.Pagination{Page: 1, PageSize: 10},
		types.KnowledgeListFilter{GrantedFolderScopes: both})
	require.NoError(t, err)
	var ids []string
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	assert.ElementsMatch(t, []string{"tk6", "tk5"}, ids)
	assert.Equal(t, int64(2), total)

	// A whole-KB grant (nil entry) removes the restriction entirely.
	whole := []*string{nil}
	_, total, err = repo.ListPagedKnowledgeByKnowledgeBaseID(ctx, 2, "kb-a",
		&types.Pagination{Page: 1, PageSize: 10},
		types.KnowledgeListFilter{GrantedFolderScopes: whole})
	require.NoError(t, err)
	assert.Equal(t, int64(4), total)

	// User-requested folder filters intersect with the grant.
	_, total, err = repo.ListPagedKnowledgeByKnowledgeBaseID(ctx, 2, "kb-a",
		&types.Pagination{Page: 1, PageSize: 10},
		types.KnowledgeListFilter{
			FolderPath:          "内部管理",
			FolderScope:         types.FolderScopeSubtree,
			GrantedFolderScopes: both,
		})
	require.NoError(t, err)
	assert.Equal(t, int64(0), total, "requested folder outside the grant yields nothing")
}

// TestListKnowledgeIDsInFolderScopes pins the retrieval allowlist resolution
// used by hybrid search and Agent search targets.
func TestListKnowledgeIDsInFolderScopes(t *testing.T) {
	db := setupKnowledgeTestDB(t)
	repo := NewKnowledgeRepository(db)
	require.NoError(t, db.Exec(`
		INSERT INTO knowledges (id, tenant_id, knowledge_base_id, type, title, parse_status, folder_path)
		VALUES ('tk6', 2, 'kb-a', 'file', 'TK6 manual', 'completed', '产品资料'),
		       ('tk5', 2, 'kb-a', 'file', 'TK5 guide', 'completed', '产品资料/TK6'),
		       ('salary', 2, 'kb-a', 'file', 'salary policy', 'completed', '内部管理')
	`).Error)

	product := "产品资料"
	ctx := context.Background()

	ids, err := repo.ListKnowledgeIDsInFolderScopes(ctx, 2, "kb-a", []*string{&product})
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"tk6", "tk5"}, ids)

	ids, err = repo.ListKnowledgeIDsInFolderScopes(ctx, 2, "kb-a", nil)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"tk6", "tk5", "salary"}, ids)

	// An explicit empty-path scope follows IsWithinFolderScope semantics: it
	// covers everything, i.e. the whole knowledge base.
	empty := ""
	ids, err = repo.ListKnowledgeIDsInFolderScopes(ctx, 2, "kb-a", []*string{&empty})
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"tk6", "tk5", "salary"}, ids)
}
