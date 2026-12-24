package access

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func folderTestGrant(ctx context.Context, t *testing.T, scopes []types.KBFolderScope) context.Context {
	t.Helper()
	kb := &types.KnowledgeBase{ID: "kb-1", TenantID: 2}
	access := &KBAccess{
		KnowledgeBase:     kb,
		Caller:            types.Caller{TenantID: 1},
		EffectiveTenantID: kb.TenantID,
		Permission:        types.OrgRoleEditor,
		operationPermission: types.OrgRoleEditor,
		FolderScopes:      scopes,
	}
	return access.WithGrant(ctx)
}

func TestRequireKBFolderPermission(t *testing.T) {
	scopes := []types.KBFolderScope{
		{Path: "产品资料", Permission: types.OrgRoleEditor, OrganizationID: "org-b"},
		{Path: "技术文档", Permission: types.OrgRoleViewer, OrganizationID: "org-c"},
	}

	t.Run("restricted grant covers granted paths at scope role", func(t *testing.T) {
		ctx := folderTestGrant(context.Background(), t, scopes)
		require.True(t, RequireKBFolderPermission(ctx, "kb-1", "产品资料", types.OrgRoleEditor))
		require.True(t, RequireKBFolderPermission(ctx, "kb-1", "产品资料/TK6", types.OrgRoleEditor))
		require.True(t, RequireKBFolderPermission(ctx, "kb-1", "技术文档", types.OrgRoleViewer))
		require.False(t, RequireKBFolderPermission(ctx, "kb-1", "技术文档", types.OrgRoleEditor))
		require.False(t, RequireKBFolderPermission(ctx, "kb-1", "内部管理", types.OrgRoleViewer))
		require.False(t, RequireKBFolderPermission(ctx, "kb-1", "产品资料备份", types.OrgRoleEditor))
	})

	t.Run("whole KB entry covers every path", func(t *testing.T) {
		wholeKB := []types.KBFolderScope{{Path: "", Permission: types.OrgRoleViewer, OrganizationID: "org-b"}}
		ctx := folderTestGrant(context.Background(), t, wholeKB)
		require.True(t, RequireKBFolderPermission(ctx, "kb-1", "任何目录", types.OrgRoleViewer))
		require.False(t, RequireKBFolderPermission(ctx, "kb-1", "任何目录", types.OrgRoleEditor))
	})

	t.Run("unrestricted grant passes like the owner", func(t *testing.T) {
		ctx := folderTestGrant(context.Background(), t, nil)
		require.True(t, RequireKBFolderPermission(ctx, "kb-1", "内部管理", types.OrgRoleAdmin))
	})

	t.Run("no grant for this KB denies folder-restricted check", func(t *testing.T) {
		ctx := folderTestGrant(context.Background(), t, scopes)
		require.True(t, RequireKBFolderPermission(ctx, "other-kb", "内部管理", types.OrgRoleViewer),
			"unrelated KB lookups behave like unrestricted callers")
	})

	t.Run("move requires both endpoints", func(t *testing.T) {
		ctx := folderTestGrant(context.Background(), t, scopes)
		require.True(t, RequireKBFolderMove(ctx, "kb-1", "产品资料", "产品资料/TK6", types.OrgRoleEditor))
		require.False(t, RequireKBFolderMove(ctx, "kb-1", "产品资料", "内部管理", types.OrgRoleEditor))
		require.False(t, RequireKBFolderMove(ctx, "kb-1", "技术文档", "技术文档", types.OrgRoleEditor),
			"viewer-scope source cannot satisfy an Editor move")
	})
}

func TestFolderScopePaths(t *testing.T) {
	scopes := []types.KBFolderScope{
		{Path: "产品资料", Permission: types.OrgRoleEditor},
		{Path: "技术文档", Permission: types.OrgRoleViewer},
	}
	ctx := folderTestGrant(context.Background(), t, scopes)
	paths := FolderScopePaths(ctx, "kb-1")
	require.Len(t, paths, 2)
	require.NotNil(t, paths[0])
	require.Equal(t, "产品资料", *paths[0])

	t.Run("whole KB entry collapses to unrestricted", func(t *testing.T) {
		wholeKB := []types.KBFolderScope{{Path: "", Permission: types.OrgRoleViewer}}
		ctx := folderTestGrant(context.Background(), t, wholeKB)
		require.Nil(t, FolderScopePaths(ctx, "kb-1"))
	})

	t.Run("nil scopes return nil", func(t *testing.T) {
		ctx := folderTestGrant(context.Background(), t, nil)
		require.Nil(t, FolderScopePaths(ctx, "kb-1"))
	})
}

func TestCoveringKBFolderScope(t *testing.T) {
	scopes := []types.KBFolderScope{
		{Path: "产品资料", Permission: types.OrgRoleViewer, OrganizationID: "org-v"},
		{Path: "产品资料/TK6", Permission: types.OrgRoleEditor, OrganizationID: "org-e"},
	}
	ctx := folderTestGrant(context.Background(), t, scopes)

	t.Run("highest covering scope wins with org attribution", func(t *testing.T) {
		covered := CoveringKBFolderScope(ctx, "kb-1", "产品资料/TK6")
		require.NotNil(t, covered)
		require.Equal(t, types.OrgRoleEditor, covered.Permission)
		require.Equal(t, "org-e", covered.OrganizationID)
	})

	t.Run("ungranted path is uncovered", func(t *testing.T) {
		require.Nil(t, CoveringKBFolderScope(ctx, "kb-1", "内部管理"))
	})

	t.Run("unrestricted callers have no covering scope", func(t *testing.T) {
		ctx := folderTestGrant(context.Background(), t, nil)
		require.Nil(t, CoveringKBFolderScope(ctx, "kb-1", "产品资料"))
	})
}
