package service

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

// folderGrantOrgRepo models org memberships for the grant-resolution tests:
// the source tenant (10) is a permanent member, tenant 20 is an org editor,
// tenant 30 is an org viewer, tenant 40 is not a member.
type folderGrantOrgRepo struct {
	interfaces.OrganizationRepository
}

func (folderGrantOrgRepo) GetTenantMember(
	_ context.Context, _ string, tenantID uint64,
) (*types.OrganizationTenantMember, error) {
	switch tenantID {
	case 10:
		return &types.OrganizationTenantMember{TenantID: 10, Role: types.OrgRoleAdmin}, nil
	case 20:
		return &types.OrganizationTenantMember{TenantID: 20, Role: types.OrgRoleEditor}, nil
	case 30:
		return &types.OrganizationTenantMember{TenantID: 30, Role: types.OrgRoleViewer}, nil
	}
	return nil, repository.ErrOrgMemberNotFound
}

type folderGrantShareRepo struct {
	interfaces.KBShareRepository
	shares []*types.KnowledgeBaseShare
}

func (r *folderGrantShareRepo) ListByKnowledgeBase(context.Context, string) ([]*types.KnowledgeBaseShare, error) {
	return r.shares, nil
}

func TestResolveTenantKBGrantsFolderScopes(t *testing.T) {
	product := "产品资料"
	tech := "技术文档"
	tk6 := "产品资料/TK6"

	newSvc := func(shares ...*types.KnowledgeBaseShare) *kbShareService {
		return &kbShareService{
			shareRepo: &folderGrantShareRepo{shares: shares},
			orgRepo:   folderGrantOrgRepo{},
		}
	}
	share := func(folderPath *string, permission types.OrgMemberRole) *types.KnowledgeBaseShare {
		return &types.KnowledgeBaseShare{
			KnowledgeBaseID: "kb-1", OrganizationID: "org-1",
			Organization:   &types.Organization{ID: "org-1"},
			SourceTenantID: 10, Permission: permission, FolderPath: folderPath,
		}
	}

	t.Run("folder grants keep per-scope roles", func(t *testing.T) {
		svc := newSvc(share(&product, types.OrgRoleEditor), share(&tech, types.OrgRoleViewer))
		grants, err := svc.CheckTenantKBGrants(context.Background(), "kb-1", 20, types.TenantRoleOwner)
		require.NoError(t, err)
		require.True(t, grants.Shared)
		require.False(t, grants.WholeKB)
		require.Equal(t, types.OrgRoleEditor, grants.Permission, "boundary role is the max across grants")

		role, covered, err := svc.CheckTenantKBFolderPermission(context.Background(), "kb-1", 20, types.TenantRoleOwner, product)
		require.NoError(t, err)
		require.True(t, covered)
		require.Equal(t, types.OrgRoleEditor, role)

		role, covered, err = svc.CheckTenantKBFolderPermission(context.Background(), "kb-1", 20, types.TenantRoleOwner, tech)
		require.NoError(t, err)
		require.True(t, covered)
		require.Equal(t, types.OrgRoleViewer, role)

		_, covered, err = svc.CheckTenantKBFolderPermission(context.Background(), "kb-1", 20, types.TenantRoleOwner, "内部管理")
		require.NoError(t, err)
		require.False(t, covered, "ungranted folder is not covered")

		_, covered, err = svc.CheckTenantKBFolderPermission(context.Background(), "kb-1", 20, types.TenantRoleOwner, "产品资料备份")
		require.NoError(t, err)
		require.False(t, covered, "prefix boundary must not extend the grant")
	})

	t.Run("whole KB grant overrides folder restrictions", func(t *testing.T) {
		svc := newSvc(share(&tk6, types.OrgRoleViewer), share(nil, types.OrgRoleEditor))
		grants, err := svc.CheckTenantKBGrants(context.Background(), "kb-1", 20, types.TenantRoleOwner)
		require.NoError(t, err)
		require.True(t, grants.WholeKB)
		require.Equal(t, types.OrgRoleEditor, grants.WholeKBPermission)

		role, covered, err := svc.CheckTenantKBFolderPermission(context.Background(), "kb-1", 20, types.TenantRoleOwner, "任何目录")
		require.NoError(t, err)
		require.True(t, covered)
		require.Equal(t, types.OrgRoleEditor, role)
	})

	t.Run("org role caps the grant", func(t *testing.T) {
		svc := newSvc(share(&product, types.OrgRoleEditor))
		// Tenant 30 is an org viewer: editor grant collapses to viewer.
		role, covered, err := svc.CheckTenantKBFolderPermission(context.Background(), "kb-1", 30, types.TenantRoleOwner, product)
		require.NoError(t, err)
		require.True(t, covered)
		require.Equal(t, types.OrgRoleViewer, role)

		// Tenant RBAC cap: an org editor whose own tenant role is Viewer
		// cannot exceed viewer either.
		role, _, err = svc.CheckTenantKBFolderPermission(context.Background(), "kb-1", 20, types.TenantRoleViewer, product)
		require.NoError(t, err)
		require.True(t, covered)
		require.Equal(t, types.OrgRoleViewer, role)
	})

	t.Run("lapsed org membership drops the grant", func(t *testing.T) {
		svc := newSvc(share(&product, types.OrgRoleEditor))
		grants, err := svc.CheckTenantKBGrants(context.Background(), "kb-1", 40, types.TenantRoleOwner)
		require.NoError(t, err)
		require.False(t, grants.Shared)

		_, covered, err := svc.CheckTenantKBFolderPermission(context.Background(), "kb-1", 40, types.TenantRoleOwner, product)
		require.NoError(t, err)
		require.False(t, covered)
	})

	t.Run("root scope behaves like whole KB", func(t *testing.T) {
		root := ""
		svc := newSvc(share(&root, types.OrgRoleEditor))
		grants, err := svc.CheckTenantKBGrants(context.Background(), "kb-1", 20, types.TenantRoleOwner)
		require.NoError(t, err)
		require.True(t, grants.WholeKB)
	})
}

type faqKBFakeRepo struct {
	interfaces.KnowledgeBaseRepository
}

func (faqKBFakeRepo) GetKnowledgeBaseByID(context.Context, string) (*types.KnowledgeBase, error) {
	return &types.KnowledgeBase{ID: "kb-faq", TenantID: 10, Type: types.KnowledgeBaseTypeFAQ}, nil
}

func TestShareKnowledgeBaseRejectsFolderScopeOnFAQKB(t *testing.T) {
	svc := &kbShareService{kbRepo: faqKBFakeRepo{}}
	folder := "产品资料"
	_, err := svc.ShareKnowledgeBase(context.Background(), "kb-faq", "org", "user", 10,
		types.OrgRoleEditor, &folder)
	require.Error(t, err)
	require.ErrorIs(t, err, ErrFolderScopeNotSupported)
}
