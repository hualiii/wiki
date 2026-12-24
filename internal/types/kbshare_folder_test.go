package types

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func shareScopePtr(s string) *string { return &s }

func TestIsWithinFolderScope(t *testing.T) {
	cases := []struct {
		name    string
		target  string
		allowed *string
		want    bool
	}{
		{"nil grant covers everything", "内部管理", nil, true},
		{"nil grant covers root", "", nil, true},
		{"same path", "产品资料", shareScopePtr("产品资料"), true},
		{"descendant", "产品资料/TK6", shareScopePtr("产品资料"), true},
		{"deep descendant", "产品资料/TK6/sub/leaf", shareScopePtr("产品资料"), true},
		{"prefix without boundary", "产品资料备份", shareScopePtr("产品资料"), false},
		{"prefix without boundary nested", "产品资料备份/内层", shareScopePtr("产品资料"), false},
		{"sibling", "技术文档", shareScopePtr("产品资料"), false},
		{"parent", "", shareScopePtr("产品资料"), false},
		{"root grant covers all", "任何目录", shareScopePtr(""), true},
		{"root grant covers deep", "a/b/c", shareScopePtr(""), true},
		{"backslash normalized", `产品资料\TK6`, shareScopePtr("产品资料"), true},
		{"dot segments normalized away", "产品资料/./TK6", shareScopePtr("产品资料"), true},
		{"dotdot segments normalized away", "产品资料/../产品资料/TK6", shareScopePtr("产品资料"), true},
		{"trailing slash normalized", "产品资料/", shareScopePtr("产品资料"), true},
		{"leading slash normalized", "/产品资料", shareScopePtr("产品资料"), true},
		{"traversal normalized to sibling", "../内部管理", shareScopePtr("产品资料"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsWithinFolderScope(tc.target, tc.allowed); got != tc.want {
				t.Fatalf("IsWithinFolderScope(%q, %v) = %v, want %v", tc.target, tc.allowed, got, tc.want)
			}
		})
	}
}

func TestFolderScopesOverlap(t *testing.T) {
	cases := []struct {
		name string
		a, b *string
		want bool
	}{
		{"whole KB overlaps anything", nil, shareScopePtr("产品资料"), true},
		{"anything overlaps whole KB", shareScopePtr("技术文档"), nil, true},
		{"identical", shareScopePtr("产品资料"), shareScopePtr("产品资料"), true},
		{"nested", shareScopePtr("产品资料/TK6"), shareScopePtr("产品资料"), true},
		{"reversed nested", shareScopePtr("产品资料"), shareScopePtr("产品资料/TK6"), true},
		{"disjoint siblings", shareScopePtr("产品资料"), shareScopePtr("技术文档"), false},
		{"prefix without boundary", shareScopePtr("产品资料备份"), shareScopePtr("产品资料"), false},
		{"root scope overlaps all", shareScopePtr(""), shareScopePtr("产品资料"), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := FolderScopesOverlap(tc.a, tc.b); got != tc.want {
				t.Fatalf("FolderScopesOverlap(%v, %v) = %v, want %v", tc.a, tc.b, got, tc.want)
			}
		})
	}
}

func TestEffectiveSharePermission(t *testing.T) {
	grants := func(ps ...*KnowledgeBaseShare) []*KnowledgeBaseShare { return ps }
	editorOnProduct := &KnowledgeBaseShare{Permission: OrgRoleEditor, FolderPath: shareScopePtr("产品资料")}
	viewerOnProduct := &KnowledgeBaseShare{Permission: OrgRoleViewer, FolderPath: shareScopePtr("产品资料")}
	viewerOnTK6 := &KnowledgeBaseShare{Permission: OrgRoleViewer, FolderPath: shareScopePtr("产品资料/TK6")}
	wholeKBViewer := &KnowledgeBaseShare{Permission: OrgRoleViewer}

	cases := []struct {
		name       string
		grants     []*KnowledgeBaseShare
		folderPath string
		want       OrgMemberRole
	}{
		{"no grants", nil, "产品资料", ""},
		{"exact scope editor", grants(editorOnProduct), "产品资料", OrgRoleEditor},
		{"descendant inherits", grants(editorOnProduct), "产品资料/TK6", OrgRoleEditor},
		{"outside scope denied", grants(editorOnProduct), "内部管理", ""},
		{"prefix boundary denied", grants(editorOnProduct), "产品资料备份", ""},
		{"max of overlapping grants", grants(viewerOnProduct, viewerOnTK6), "产品资料/TK6", OrgRoleViewer},
		{"editor beats viewer on same scope", grants(viewerOnProduct, editorOnProduct), "产品资料", OrgRoleEditor},
		{"whole KB grant covers other folders", grants(wholeKBViewer), "内部管理", OrgRoleViewer},
		{"whole KB grant beats folder restriction", grants(editorOnProduct, wholeKBViewer), "内部管理", OrgRoleViewer},
		{"invalid role ignored", grants(&KnowledgeBaseShare{Permission: "bogus", FolderPath: shareScopePtr("产品资料")}), "产品资料", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := EffectiveSharePermission(tc.grants, tc.folderPath); got != tc.want {
				t.Fatalf("EffectiveSharePermission(%v) = %q, want %q", tc.folderPath, got, tc.want)
			}
		})
	}
}

func TestGrantFolderScopes(t *testing.T) {
	t.Run("nil grant short-circuits to whole KB", func(t *testing.T) {
		scopes := GrantFolderScopes([]*KnowledgeBaseShare{
			{FolderPath: shareScopePtr("产品资料")},
			{FolderPath: nil},
		})
		if len(scopes) != 1 || scopes[0] != nil {
			t.Fatalf("want single nil scope, got %v", scopes)
		}
	})
	t.Run("root scope collapses to whole KB", func(t *testing.T) {
		scopes := GrantFolderScopes([]*KnowledgeBaseShare{
			{FolderPath: shareScopePtr("产品资料")},
			{FolderPath: shareScopePtr("")},
		})
		if len(scopes) != 1 || scopes[0] != nil {
			t.Fatalf("want single nil scope, got %v", scopes)
		}
	})
	t.Run("distinct scopes deduplicated and normalized", func(t *testing.T) {
		scopes := GrantFolderScopes([]*KnowledgeBaseShare{
			{FolderPath: shareScopePtr("产品资料")},
			{FolderPath: shareScopePtr("产品资料/")},
			{FolderPath: shareScopePtr("技术文档")},
		})
		if len(scopes) != 2 {
			t.Fatalf("want 2 scopes, got %v", scopes)
		}
		if *scopes[0] != "产品资料" || *scopes[1] != "技术文档" {
			t.Fatalf("unexpected scopes %v %v", *scopes[0], *scopes[1])
		}
	})
	t.Run("empty input", func(t *testing.T) {
		if scopes := GrantFolderScopes(nil); len(scopes) != 0 {
			t.Fatalf("want empty, got %v", scopes)
		}
	})
}

func TestUpdateSharePermissionRequestUnmarshal(t *testing.T) {
	t.Run("omitted key keeps scope", func(t *testing.T) {
		var req UpdateSharePermissionRequest
		require.NoError(t, unmarshalHelper(t, `{"permission":"editor"}`, &req))
		require.False(t, req.FolderPathSet)
		require.Nil(t, req.FolderPath)
	})
	t.Run("explicit null clears scope", func(t *testing.T) {
		var req UpdateSharePermissionRequest
		require.NoError(t, unmarshalHelper(t, `{"permission":"editor","folder_path":null}`, &req))
		require.True(t, req.FolderPathSet)
		require.Nil(t, req.FolderPath)
	})
	t.Run("explicit path sets scope", func(t *testing.T) {
		var req UpdateSharePermissionRequest
		require.NoError(t, unmarshalHelper(t, `{"permission":"viewer","folder_path":"产品资料"}`, &req))
		require.True(t, req.FolderPathSet)
		require.NotNil(t, req.FolderPath)
		require.Equal(t, "产品资料", *req.FolderPath)
	})
}

// unmarshalHelper decodes JSON through encoding/json exactly as Gin does,
// exercising UpdateSharePermissionRequest's custom UnmarshalJSON.
func unmarshalHelper(t *testing.T, payload string, target *UpdateSharePermissionRequest) error {
	t.Helper()
	return json.Unmarshal([]byte(payload), target)
}
