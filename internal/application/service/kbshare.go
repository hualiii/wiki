package service

import (
	"context"
	"errors"
	"time"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/google/uuid"
)

var (
	ErrShareNotFound         = errors.New("share not found")
	ErrSharePermissionDenied = errors.New("permission denied for this share operation")
	ErrKBNotFound            = errors.New("knowledge base not found")
	ErrNotKBOwner            = errors.New("only knowledge base owner can share")
	// ErrOrgRoleCannotShare: only editors and admins (in tenant's org role) may share KBs to that org; viewers cannot
	ErrOrgRoleCannotShare = errors.New("only editors and admins can share knowledge bases to this organization")
	// ErrFolderScopeNotSupported: folder-scoped shares only apply to document
	// knowledge bases; FAQ knowledge bases have no folder dimension.
	ErrFolderScopeNotSupported = errors.New("folder-scoped shares are only supported for document knowledge bases")
)

// kbShareService implements KBShareService.
//
// Plan 3 of #1303: permission checks resolve "is the *caller's tenant*
// in this org, with what role" rather than "is this user". The 3-D cap
// inside CheckTenantKBPermission encodes:
//
//	effective = min(share.Permission, tenant_org_role, tenant_role_cap)
//
// where tenant_role_cap pins tenant Viewers to OrgRoleViewer regardless
// of what the org-level grant said. That keeps the tenant RBAC promise
// — Viewer in your own tenant cannot write — even when the access is
// routed through cross-tenant sharing.
type kbShareService struct {
	shareRepo interfaces.KBShareRepository
	orgRepo   interfaces.OrganizationRepository
	kbRepo    interfaces.KnowledgeBaseRepository
	kgRepo    interfaces.KnowledgeRepository
	chunkRepo interfaces.ChunkRepository
	audit     interfaces.AuditLogService
}

// NewKBShareService creates a new knowledge base share service
func NewKBShareService(
	shareRepo interfaces.KBShareRepository,
	orgRepo interfaces.OrganizationRepository,
	kbRepo interfaces.KnowledgeBaseRepository,
	kgRepo interfaces.KnowledgeRepository,
	chunkRepo interfaces.ChunkRepository,
	audit interfaces.AuditLogService,
) interfaces.KBShareService {
	return &kbShareService{
		shareRepo: shareRepo,
		orgRepo:   orgRepo,
		kbRepo:    kbRepo,
		kgRepo:    kgRepo,
		chunkRepo: chunkRepo,
		audit:     audit,
	}
}

// applyTenantRoleCap applies the third dimension of the cap: a caller
// whose own tenant role is Viewer cannot exceed OrgRoleViewer on any
// shared resource, regardless of what the org-level grant said. Higher
// roles (Contributor / Admin / Owner) pass through unchanged.
func applyTenantRoleCap(p types.OrgMemberRole, callerTenantRole types.TenantRole) types.OrgMemberRole {
	if callerTenantRole == types.TenantRoleViewer && p.HasPermission(types.OrgRoleEditor) {
		return types.OrgRoleViewer
	}
	return p
}

// normalizeShareFolderPath canonicalizes a client-supplied share folder
// scope: nil passes through; a root path ("", "/", ...) normalizes to nil so
// "whole KB" has a single stored spelling; anything else keeps its canonical
// relative form (see NormalizeKnowledgeFolderPath).
func normalizeShareFolderPath(folderPath *string) *string {
	if folderPath == nil {
		return nil
	}
	normalized := types.NormalizeKnowledgeFolderPath(*folderPath)
	if normalized == "" {
		return nil
	}
	return &normalized
}

// folderPathStringForLog renders a share's folder scope for audit details:
// an empty string means the whole knowledge base.
func folderPathStringForLog(folderPath *string) string {
	if folderPath == nil {
		return ""
	}
	return *folderPath
}

// shareFolderScopesPtr renders one share's folder scope for SharedKnowledgeBaseInfo:
// nil for whole-KB grants, otherwise the single normalized scope.
func shareFolderScopesPtr(share *types.KnowledgeBaseShare) []*string {
	if share == nil || share.FolderPath == nil {
		return nil
	}
	path := types.NormalizeKnowledgeFolderPath(*share.FolderPath)
	if path == "" {
		return nil
	}
	return []*string{&path}
}

// unionShareFolderScopes merges two grant-scope lists. nil on either side
// means "whole KB", which absorbs every other scope.
func unionShareFolderScopes(a, b []*string) []*string {
	if a == nil || b == nil {
		return nil
	}
	seen := make(map[string]bool, len(a)+len(b))
	merged := make([]*string, 0, len(a)+len(b))
	for _, scope := range append(append([]*string(nil), a...), b...) {
		if scope == nil {
			return nil
		}
		path := types.NormalizeKnowledgeFolderPath(*scope)
		if path == "" {
			return nil
		}
		if seen[path] {
			continue
		}
		seen[path] = true
		p := path
		merged = append(merged, &p)
	}
	return merged
}

// ShareKnowledgeBase shares a knowledge base to an organization.
// Caller must be in a tenant that owns the KB *and* be a member of the
// target org with at least editor role. folderPath scopes the share to one
// folder subtree; nil (or a root path, normalized to nil) shares the whole KB.
func (s *kbShareService) ShareKnowledgeBase(ctx context.Context, kbID string, orgID string, userID string, tenantID uint64, permission types.OrgMemberRole, folderPath *string) (*types.KnowledgeBaseShare, error) {
	logger.Infof(ctx, "Sharing knowledge base %s to organization %s", kbID, orgID)

	kb, err := s.kbRepo.GetKnowledgeBaseByID(ctx, kbID)
	if err != nil {
		return nil, ErrKBNotFound
	}
	if kb.TenantID != tenantID {
		return nil, ErrNotKBOwner
	}

	normalizedPath := normalizeShareFolderPath(folderPath)

	// FAQ knowledge bases have no folder dimension (their content lives in
	// chunks, not foldered documents), so a folder scope on them would grant
	// nothing while the KB boundary still passes. Reject it outright instead
	// of minting an unusable grant.
	if normalizedPath != nil && kb.Type != types.KnowledgeBaseTypeDocument {
		return nil, ErrFolderScopeNotSupported
	}

	_, err = s.orgRepo.GetByID(ctx, orgID)
	if err != nil {
		if errors.Is(err, repository.ErrOrganizationNotFound) {
			return nil, ErrOrgNotFound
		}
		return nil, err
	}

	// Caller's tenant must be an org member with editor+ role to share.
	tm, err := s.orgRepo.GetTenantMember(ctx, orgID, tenantID)
	if err != nil {
		if errors.Is(err, repository.ErrOrgMemberNotFound) {
			return nil, ErrTenantNotInOrg
		}
		return nil, err
	}
	if !tm.Role.HasPermission(types.OrgRoleEditor) {
		return nil, ErrOrgRoleCannotShare
	}

	if !permission.IsValid() {
		return nil, ErrInvalidRole
	}

	share := &types.KnowledgeBaseShare{
		ID:              uuid.New().String(),
		KnowledgeBaseID: kbID,
		OrganizationID:  orgID,
		SharedByUserID:  userID,
		SourceTenantID:  tenantID,
		Permission:      permission,
		FolderPath:      normalizedPath,
		CreatedAt:       time.Now(),
		UpdatedAt:       time.Now(),
	}

	if err := s.shareRepo.Create(ctx, share); err != nil {
		if errors.Is(err, repository.ErrKBShareAlreadyExists) {
			existingShare, err := s.shareRepo.GetByKBAndOrg(ctx, kbID, orgID)
			if err != nil {
				return nil, err
			}
			existingShare.Permission = permission
			existingShare.FolderPath = normalizedPath
			existingShare.UpdatedAt = time.Now()
			if err := s.shareRepo.Update(ctx, existingShare); err != nil {
				return nil, err
			}
			recordKBActivity(ctx, s.audit, kb.TenantID, kb.ID, types.AuditActionKBSharePermissionChanged,
				"knowledge_base_share", existingShare.ID, types.AuditOutcomeSuccess,
				map[string]any{"organization_id": orgID, "permission": permission, "folder_path": folderPathStringForLog(normalizedPath)})
			return existingShare, nil
		}
		return nil, err
	}

	logger.Infof(ctx, "Knowledge base %s shared successfully to organization %s", kbID, orgID)
	recordKBActivity(ctx, s.audit, kb.TenantID, kb.ID, types.AuditActionKBShareAdded,
		"knowledge_base_share", share.ID, types.AuditOutcomeSuccess,
		map[string]any{"organization_id": orgID, "permission": permission, "folder_path": folderPathStringForLog(normalizedPath)})
	return share, nil
}

// UpdateSharePermission updates a share's permission. See canManageShare for
// who may do so; an org admin outside the source tenant may only lower it.
// When folderPathSet is true the share's folder scope is also updated (nil
// then = whole KB); when false the scope is kept, so clients that omit the
// field never accidentally widen the share.
func (s *kbShareService) UpdateSharePermission(ctx context.Context, shareID string, permission types.OrgMemberRole, folderPath *string, folderPathSet bool, userID string, tenantID uint64) error {
	share, err := s.shareRepo.GetByID(ctx, shareID)
	if err != nil {
		if errors.Is(err, repository.ErrKBShareNotFound) {
			return ErrShareNotFound
		}
		return err
	}

	if !permission.IsValid() {
		return ErrInvalidRole
	}

	record := shareRecord{
		sharedByUserID: share.SharedByUserID, sourceTenantID: share.SourceTenantID,
		orgID: share.OrganizationID, permission: share.Permission,
	}
	if !canManageShare(ctx, s.orgRepo, record, permission, userID, tenantID) {
		return ErrSharePermissionDenied
	}

	share.Permission = permission
	if folderPathSet {
		share.FolderPath = normalizeShareFolderPath(folderPath)
	}
	share.UpdatedAt = time.Now()

	if err := s.shareRepo.Update(ctx, share); err != nil {
		return err
	}
	recordKBActivity(ctx, s.audit, share.SourceTenantID, share.KnowledgeBaseID, types.AuditActionKBSharePermissionChanged,
		"knowledge_base_share", share.ID, types.AuditOutcomeSuccess,
		map[string]any{"organization_id": share.OrganizationID, "permission": permission, "folder_path": folderPathStringForLog(share.FolderPath)})
	return nil
}

// RemoveShare removes a share. See canManageShare for who may do so.
func (s *kbShareService) RemoveShare(ctx context.Context, shareID string, userID string, tenantID uint64) error {
	share, err := s.shareRepo.GetByID(ctx, shareID)
	if err != nil {
		if errors.Is(err, repository.ErrKBShareNotFound) {
			return ErrShareNotFound
		}
		return err
	}

	record := shareRecord{
		sharedByUserID: share.SharedByUserID, sourceTenantID: share.SourceTenantID,
		orgID: share.OrganizationID, permission: share.Permission,
	}
	if !canManageShare(ctx, s.orgRepo, record, "", userID, tenantID) {
		return ErrSharePermissionDenied
	}
	if err := s.shareRepo.Delete(ctx, shareID); err != nil {
		return err
	}
	recordKBActivity(ctx, s.audit, share.SourceTenantID, share.KnowledgeBaseID, types.AuditActionKBShareRemoved,
		"knowledge_base_share", share.ID, types.AuditOutcomeSuccess,
		map[string]any{"organization_id": share.OrganizationID, "permission": share.Permission})
	return nil
}

// shareRecord is the part of a KB or agent share that decides who may
// mutate it.
type shareRecord struct {
	sharedByUserID string
	sourceTenantID uint64
	orgID          string
	permission     types.OrgMemberRole
}

// canManageShare is the "who can mutate this share" rule for KB and agent
// shares. requested is the new permission of an update and empty for a
// removal. The caller's tenant role comes from ctx; a missing role counts as
// Viewer (fail-closed). Allowed callers:
//
//	(1) the original sharer, acting from the source tenant as Contributor+
//	    — the user ID alone is not proof once they left or were demoted;
//	(2) a source-tenant Admin+: Plan 3 ownership is tenant-level, so any
//	    Admin can manage what the tenant shared after the sharer has gone;
//	(3) an Admin+ of a tenant that is admin in the target org, for
//	    governance (e.g. repairing shares whose sharer left). It may remove a
//	    share or lower its permission, but never grant more than the source
//	    tenant did: that would hand every editor member write access to
//	    another tenant's KB. The tenant-role floor matches the
//	    /organizations management routes.
func canManageShare(
	ctx context.Context,
	orgRepo interfaces.OrganizationRepository,
	share shareRecord,
	requested types.OrgMemberRole,
	callerUserID string,
	callerTenantID uint64,
) bool {
	if callerTenantID == 0 {
		return false
	}
	role := types.TenantRoleFromContext(ctx)
	if callerTenantID == share.sourceTenantID {
		isSharer := callerUserID != "" && share.sharedByUserID == callerUserID &&
			role.HasPermission(types.TenantRoleContributor)
		if isSharer || role.HasPermission(types.TenantRoleAdmin) {
			return true
		}
	}
	if !role.HasPermission(types.TenantRoleAdmin) {
		return false
	}
	if requested != "" && !share.permission.HasPermission(requested) {
		return false
	}
	tm, err := orgRepo.GetTenantMember(ctx, share.orgID, callerTenantID)
	return err == nil && tm.Role == types.OrgRoleAdmin
}

// ListSharesByKnowledgeBase lists shares for a knowledge base; caller's tenant must own the KB.
func (s *kbShareService) ListSharesByKnowledgeBase(ctx context.Context, kbID string, tenantID uint64) ([]*types.KnowledgeBaseShare, error) {
	kb, err := s.kbRepo.GetKnowledgeBaseByID(ctx, kbID)
	if err != nil {
		return nil, ErrKBNotFound
	}
	if kb.TenantID != tenantID {
		return nil, ErrNotKBOwner
	}
	return s.shareRepo.ListByKnowledgeBase(ctx, kbID)
}

// ListSharesByOrganization lists all shares for an organization
func (s *kbShareService) ListSharesByOrganization(ctx context.Context, orgID string) ([]*types.KnowledgeBaseShare, error) {
	return s.shareRepo.ListByOrganization(ctx, orgID)
}

// ListSharedKnowledgeBases lists all knowledge bases reachable from the
// caller's tenant via cross-tenant org shares. Permission per KB is
// computed via the 3-D cap.
func (s *kbShareService) ListSharedKnowledgeBases(ctx context.Context, tenantID uint64, callerTenantRole types.TenantRole) ([]*types.SharedKnowledgeBaseInfo, error) {
	shares, err := s.shareRepo.ListSharedKBsForTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}

	kbInfoMap := make(map[string]*types.SharedKnowledgeBaseInfo)

	for _, share := range shares {
		if share.SourceTenantID == tenantID {
			continue
		}
		if share.KnowledgeBase == nil {
			continue
		}

		kbID := share.KnowledgeBase.ID

		tm, err := s.orgRepo.GetTenantMember(ctx, share.OrganizationID, tenantID)
		if err != nil {
			continue
		}

		// 3-D cap: share × tenant_org_role × tenant_role_cap.
		effective := types.MinOrgRole(share.Permission, tm.Role)
		effective = applyTenantRoleCap(effective, callerTenantRole)

		kb := share.KnowledgeBase
		switch kb.Type {
		case types.KnowledgeBaseTypeDocument:
			knowledgeCount, err := s.kgRepo.CountKnowledgeByKnowledgeBaseID(ctx, share.SourceTenantID, kb.ID)
			if err != nil {
				logger.Warnf(ctx, "Failed to get knowledge count for shared KB %s: %v", kb.ID, err)
			} else {
				kb.KnowledgeCount = knowledgeCount
			}
		case types.KnowledgeBaseTypeFAQ:
			chunkCount, err := s.chunkRepo.CountChunksByKnowledgeBaseID(ctx, share.SourceTenantID, kb.ID)
			if err != nil {
				logger.Warnf(ctx, "Failed to get chunk count for shared KB %s: %v", kb.ID, err)
			} else {
				kb.ChunkCount = chunkCount
			}
		}

		info := &types.SharedKnowledgeBaseInfo{
			KnowledgeBase:  kb,
			ShareID:        share.ID,
			OrganizationID: share.OrganizationID,
			OrgName:        "",
			Permission:     effective,
			SourceTenantID: share.SourceTenantID,
			SharedAt:       share.CreatedAt,
			FolderScopes:   shareFolderScopesPtr(share),
		}

		if share.Organization != nil {
			info.OrgName = share.Organization.Name
		}

		existing, exists := kbInfoMap[kbID]
		if !exists {
			kbInfoMap[kbID] = info
		} else {
			if effective.HasPermission(existing.Permission) && effective != existing.Permission {
				// Keep the wider grant set: the merged entry must reflect
				// every folder the caller can reach, not just the
				// highest-permission share's scope.
				folderScopes := existing.FolderScopes
				info.FolderScopes = unionShareFolderScopes(info.FolderScopes, folderScopes)
				kbInfoMap[kbID] = info
			} else {
				existing.FolderScopes = unionShareFolderScopes(existing.FolderScopes, info.FolderScopes)
			}
		}
	}

	result := make([]*types.SharedKnowledgeBaseInfo, 0, len(kbInfoMap))
	for _, info := range kbInfoMap {
		result = append(result, info)
	}

	return result, nil
}

// ListSharedKnowledgeBasesInOrganization returns all knowledge bases shared to
// the given organization (including those shared from the caller's tenant) for
// list-page display when the user picks a space.
func (s *kbShareService) ListSharedKnowledgeBasesInOrganization(ctx context.Context, orgID string, tenantID uint64, callerTenantRole types.TenantRole) ([]*types.OrganizationSharedKnowledgeBaseItem, error) {
	tm, err := s.orgRepo.GetTenantMember(ctx, orgID, tenantID)
	if err != nil {
		if errors.Is(err, repository.ErrOrgMemberNotFound) {
			return nil, ErrTenantNotInOrg
		}
		return nil, err
	}

	shares, err := s.shareRepo.ListByOrganization(ctx, orgID)
	if err != nil {
		return nil, err
	}

	result := make([]*types.OrganizationSharedKnowledgeBaseItem, 0, len(shares))
	for _, share := range shares {
		if share.KnowledgeBase == nil {
			continue
		}

		effective := types.MinOrgRole(share.Permission, tm.Role)
		effective = applyTenantRoleCap(effective, callerTenantRole)

		kb := share.KnowledgeBase
		switch kb.Type {
		case types.KnowledgeBaseTypeDocument:
			if count, err := s.kgRepo.CountKnowledgeByKnowledgeBaseID(ctx, share.SourceTenantID, kb.ID); err == nil {
				kb.KnowledgeCount = count
			}
		case types.KnowledgeBaseTypeFAQ:
			if count, err := s.chunkRepo.CountChunksByKnowledgeBaseID(ctx, share.SourceTenantID, kb.ID); err == nil {
				kb.ChunkCount = count
			}
		}

		orgName := ""
		if share.Organization != nil {
			orgName = share.Organization.Name
		}
		item := &types.OrganizationSharedKnowledgeBaseItem{
			SharedKnowledgeBaseInfo: types.SharedKnowledgeBaseInfo{
				KnowledgeBase:  kb,
				ShareID:        share.ID,
				OrganizationID: share.OrganizationID,
				OrgName:        orgName,
				Permission:     effective,
				SourceTenantID: share.SourceTenantID,
				SharedAt:       share.CreatedAt,
			},
			IsMine: share.SourceTenantID == tenantID,
		}
		result = append(result, item)
	}
	return result, nil
}

// ListSharedKnowledgeBaseIDsByOrganizations returns per-org direct shared KB
// IDs (batch); only orgs where the caller's tenant is a member.
func (s *kbShareService) ListSharedKnowledgeBaseIDsByOrganizations(ctx context.Context, orgIDs []string, tenantID uint64) (map[string][]string, error) {
	if len(orgIDs) == 0 {
		return make(map[string][]string), nil
	}
	members, err := s.orgRepo.ListTenantMembersByTenantForOrgs(ctx, tenantID, orgIDs)
	if err != nil {
		return nil, err
	}
	shares, err := s.shareRepo.ListByOrganizations(ctx, orgIDs)
	if err != nil {
		return nil, err
	}
	byOrg := make(map[string][]string)
	for _, share := range shares {
		if share == nil || members[share.OrganizationID] == nil {
			continue
		}
		kbID := share.KnowledgeBaseID
		if kbID == "" && share.KnowledgeBase != nil {
			kbID = share.KnowledgeBase.ID
		}
		if kbID != "" {
			byOrg[share.OrganizationID] = append(byOrg[share.OrganizationID], kbID)
		}
	}
	return byOrg, nil
}

// GetShare gets a share by ID
func (s *kbShareService) GetShare(ctx context.Context, shareID string) (*types.KnowledgeBaseShare, error) {
	share, err := s.shareRepo.GetByID(ctx, shareID)
	if err != nil {
		if errors.Is(err, repository.ErrKBShareNotFound) {
			return nil, ErrShareNotFound
		}
		return nil, err
	}
	return share, nil
}

// GetShareByKBAndOrg gets a share by knowledge base and organization
func (s *kbShareService) GetShareByKBAndOrg(ctx context.Context, kbID string, orgID string) (*types.KnowledgeBaseShare, error) {
	share, err := s.shareRepo.GetByKBAndOrg(ctx, kbID, orgID)
	if err != nil {
		if errors.Is(err, repository.ErrKBShareNotFound) {
			return nil, ErrShareNotFound
		}
		return nil, err
	}
	return share, nil
}

// resolveTenantKBGrants resolves the caller's full grant set on a KB reached
// via org sharing. Every active share contributes one grant after the 3-D
// cap; folder-scoped grants keep their path so resource entry points can
// compute per-path permissions. Shares lapse with their organization and
// with the source tenant's membership (see kbShareSourceMemberJoin).
func (s *kbShareService) resolveTenantKBGrants(ctx context.Context, kbID string, callerTenantID uint64, callerTenantRole types.TenantRole) (types.KBShareGrants, error) {
	grants := types.KBShareGrants{}
	if callerTenantID == 0 {
		return grants, nil
	}
	shares, err := s.shareRepo.ListByKnowledgeBase(ctx, kbID)
	if err != nil {
		return grants, err
	}

	for _, share := range shares {
		if share.Organization == nil {
			continue
		}
		if _, err := s.orgRepo.GetTenantMember(ctx, share.OrganizationID, share.SourceTenantID); err != nil {
			continue
		}
		tm, err := s.orgRepo.GetTenantMember(ctx, share.OrganizationID, callerTenantID)
		if err != nil {
			continue
		}

		effective := types.MinOrgRole(share.Permission, tm.Role)
		effective = applyTenantRoleCap(effective, callerTenantRole)
		if !effective.IsValid() {
			continue
		}

		grants.Shared = true
		if grants.Permission == "" || effective.HasPermission(grants.Permission) {
			grants.Permission = effective
		}

		if share.FolderPath == nil {
			grants.WholeKB = true
			if grants.WholeKBPermission == "" || effective.HasPermission(grants.WholeKBPermission) {
				grants.WholeKBPermission = effective
			}
			// The empty-path entry keeps the whole-KB grant's organization
			// attribution available for cross-org audit trails.
			grants.FolderScopes = append(grants.FolderScopes, types.KBFolderScope{
				Path: "", Permission: effective, OrganizationID: share.OrganizationID,
			})
			continue
		}
		path := types.NormalizeKnowledgeFolderPath(*share.FolderPath)
		if path == "" {
			// A stored root scope behaves like a whole-KB grant.
			grants.WholeKB = true
			if grants.WholeKBPermission == "" || effective.HasPermission(grants.WholeKBPermission) {
				grants.WholeKBPermission = effective
			}
			grants.FolderScopes = append(grants.FolderScopes, types.KBFolderScope{
				Path: "", Permission: effective, OrganizationID: share.OrganizationID,
			})
			continue
		}
		grants.FolderScopes = append(grants.FolderScopes, types.KBFolderScope{
			Path: path, Permission: effective, OrganizationID: share.OrganizationID,
		})
	}
	return grants, nil
}

// CheckTenantKBGrants implements interfaces.KBShareService.
func (s *kbShareService) CheckTenantKBGrants(ctx context.Context, kbID string, callerTenantID uint64, callerTenantRole types.TenantRole) (types.KBShareGrants, error) {
	return s.resolveTenantKBGrants(ctx, kbID, callerTenantID, callerTenantRole)
}

// CheckTenantKBFolderPermission implements interfaces.KBShareService.
func (s *kbShareService) CheckTenantKBFolderPermission(ctx context.Context, kbID string, callerTenantID uint64, callerTenantRole types.TenantRole, folderPath string) (types.OrgMemberRole, bool, error) {
	grants, err := s.resolveTenantKBGrants(ctx, kbID, callerTenantID, callerTenantRole)
	if err != nil {
		return "", false, err
	}
	permission, covered := grants.FolderPermission(folderPath)
	return permission, covered, nil
}

// CheckTenantKBPermission resolves the caller's effective permission on a KB
// reached via org sharing. Returns (effectiveRole, isShared, err).
//
// effectiveRole is the maximum role across all grants of this KB into orgs
// where the caller's tenant is a member, capped by the 3-D rule. Folder-scoped
// grants contribute to this KB-boundary role; the per-folder restriction is
// enforced by CheckTenantKBFolderPermission at each resource entry point.
// Empty when isShared is false.
func (s *kbShareService) CheckTenantKBPermission(ctx context.Context, kbID string, callerTenantID uint64, callerTenantRole types.TenantRole) (types.OrgMemberRole, bool, error) {
	grants, err := s.resolveTenantKBGrants(ctx, kbID, callerTenantID, callerTenantRole)
	if err != nil {
		return "", false, err
	}
	return grants.Permission, grants.Shared, nil
}

// HasTenantKBPermission is a thin "do I have at least N" wrapper over
// CheckTenantKBPermission for callers that don't need the granular role.
func (s *kbShareService) HasTenantKBPermission(ctx context.Context, kbID string, callerTenantID uint64, callerTenantRole types.TenantRole, requiredRole types.OrgMemberRole) (bool, error) {
	return access.NewKBSharePermissions(ctx, s, callerTenantID, callerTenantRole).Check(kbID, requiredRole)
}

// GetKBSourceTenant gets the source tenant ID for a shared knowledge base
func (s *kbShareService) GetKBSourceTenant(ctx context.Context, kbID string) (uint64, error) {
	shares, err := s.shareRepo.ListByKnowledgeBase(ctx, kbID)
	if err != nil {
		return 0, err
	}

	if len(shares) > 0 {
		return shares[0].SourceTenantID, nil
	}

	kb, err := s.kbRepo.GetKnowledgeBaseByID(ctx, kbID)
	if err != nil {
		return 0, ErrKBNotFound
	}

	return kb.TenantID, nil
}

// CountSharesByKnowledgeBaseIDs counts the number of shares for multiple knowledge bases
func (s *kbShareService) CountSharesByKnowledgeBaseIDs(ctx context.Context, kbIDs []string) (map[string]int64, error) {
	return s.shareRepo.CountSharesByKnowledgeBaseIDs(ctx, kbIDs)
}

// CountByOrganizations returns share counts per organization (for list sidebar); excludes deleted KBs
func (s *kbShareService) CountByOrganizations(ctx context.Context, orgIDs []string) (map[string]int64, error) {
	return s.shareRepo.CountByOrganizations(ctx, orgIDs)
}
