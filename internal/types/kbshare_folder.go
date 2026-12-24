package types

import "strings"

// Folder-scope semantics for knowledge base shares.
//
// A share grant optionally carries a folder scope (KnowledgeBaseShare.
// FolderPath): nil means the whole knowledge base is shared, a non-nil
// value grants that folder plus every descendant folder. Paths follow the
// canonical form produced by NormalizeKnowledgeFolderPath: forward-slash
// separated, no leading/trailing separator, no "." / ".." segments, "" is
// the knowledge base root. A root-level scope ("") is equivalent to a
// whole-KB grant, and the API layer normalizes it back to nil so at most
// one spelling of "everything" is ever stored.

// KBFolderScope is one folder-scoped grant: a granted subtree plus the
// effective (post-3-D-cap) role inside it. A whole-KB grant is represented by
// the empty path, which covers every directory. OrganizationID records which
// organization share produced this grant, for cross-org audit attribution.
type KBFolderScope struct {
	Path           string
	Permission     OrgMemberRole
	OrganizationID string
}

// KBShareGrants is the resolved grant set of one caller (tenant) on one
// knowledge base. It preserves every directory grant so per-path effective
// permissions can be computed instead of collapsing to one KB-level role.
type KBShareGrants struct {
	// WholeKB is true when at least one whole-KB grant (FolderPath nil) is
	// active; such a grant overrides all folder-scoped restrictions.
	WholeKB bool
	// WholeKBPermission is the highest effective role among whole-KB grants.
	WholeKBPermission OrgMemberRole
	// FolderScopes lists the granted folder subtrees with their effective
	// roles. A whole-KB grant appears as an entry with the empty path; when
	// WholeKB is true this list also carries the folder-scoped grants, but
	// coverage is decided by the WholeKB branch of Covers / FolderPermission.
	FolderScopes []KBFolderScope
	// Permission is the highest effective role across all grants — the
	// KB-boundary role used by KB-level gates. Shared KBs with only folder
	// grants still expose this role at the boundary; the folder checks at
	// each resource entry point provide the actual restriction.
	Permission OrgMemberRole
	// Shared is true when at least one active grant exists.
	Shared bool
}

// Covers reports whether the grant set covers folderPath with at least the
// required role. Unshared grants never cover; a whole-KB grant covers
// everything at its role; otherwise the highest role among the scopes that
// cover the path must satisfy required.
func (g KBShareGrants) Covers(folderPath string, required OrgMemberRole) bool {
	if !g.Shared || !required.IsValid() {
		return false
	}
	if g.WholeKB {
		return g.WholeKBPermission.IsValid() && g.WholeKBPermission.HasPermission(required)
	}
	for _, scope := range g.FolderScopes {
		if scope.Permission.IsValid() && scope.Permission.HasPermission(required) &&
			IsWithinFolderScope(folderPath, &scope.Path) {
			return true
		}
	}
	return false
}

// FolderPermission returns the effective role on folderPath and whether any
// grant covers it. A whole-KB grant covers every path at its role; otherwise
// the highest role among covering folder scopes wins.
func (g KBShareGrants) FolderPermission(folderPath string) (OrgMemberRole, bool) {
	if !g.Shared {
		return "", false
	}
	if g.WholeKB {
		return g.WholeKBPermission, true
	}
	var best OrgMemberRole
	covered := false
	for _, scope := range g.FolderScopes {
		if !IsWithinFolderScope(folderPath, &scope.Path) {
			continue
		}
		covered = true
		if best == "" || (scope.Permission.IsValid() && scope.Permission.HasPermission(best)) {
			best = scope.Permission
		}
	}
	return best, covered
}

// FolderScopes returns the granted subtree paths as pointers, nil entries
// dropped. Whole-KB grant sets return nil, meaning "no folder restriction".
func (g KBShareGrants) FolderScopesPtrs() []*string {
	if g.WholeKB {
		return nil
	}
	ptrs := make([]*string, 0, len(g.FolderScopes))
	for _, scope := range g.FolderScopes {
		path := scope.Path
		ptrs = append(ptrs, &path)
	}
	return ptrs
}

// IsWithinAnyFolderScope reports whether target falls inside at least one of
// the granted scopes. Used where multiple folder grants cover one knowledge
// base (multi-organization grants).
func IsWithinAnyFolderScope(target string, scopes []*string) bool {
	for _, scope := range scopes {
		if IsWithinFolderScope(target, scope) {
			return true
		}
	}
	return false
}

// IsWithinFolderScope reports whether target (a folder path or the folder
// part of an upload path) falls inside the granted scope. Matching uses
// path-boundary semantics: the grant "docs" covers "docs/spec" but never
// "docs-backup". Both sides are normalized before comparison so callers
// can pass raw client input.
func IsWithinFolderScope(target string, allowed *string) bool {
	if allowed == nil {
		return true
	}
	allowedPath := NormalizeKnowledgeFolderPath(*allowed)
	if allowedPath == "" {
		return true
	}
	targetPath := NormalizeKnowledgeFolderPath(target)
	return targetPath == allowedPath || strings.HasPrefix(targetPath, allowedPath+"/")
}

// FolderScopesOverlap reports whether two grants cover at least one common
// directory. Used by folder-move and folder-rename checks: a move whose
// source and target both stay inside granted subtrees passes even when the
// grants differ. nil / "" (whole KB) overlaps everything.
func FolderScopesOverlap(a, b *string) bool {
	if a == nil || b == nil {
		return true
	}
	aPath := NormalizeKnowledgeFolderPath(*a)
	bPath := NormalizeKnowledgeFolderPath(*b)
	if aPath == "" || bPath == "" {
		return true
	}
	return aPath == bPath ||
		strings.HasPrefix(aPath, bPath+"/") ||
		strings.HasPrefix(bPath, aPath+"/")
}

// EffectiveSharePermission returns the highest permission among the grants
// that cover folderPath, or "" when no grant covers it. Callers must pass
// every active grant the principal holds for the knowledge base — multiple
// grants combine as a union of scopes with per-scope permission maxima; a
// whole-KB grant (FolderPath nil) beats every folder-scoped restriction.
func EffectiveSharePermission(grants []*KnowledgeBaseShare, folderPath string) OrgMemberRole {
	best := OrgMemberRole("")
	for _, grant := range grants {
		if grant == nil {
			continue
		}
		if !IsWithinFolderScope(folderPath, grant.FolderPath) {
			continue
		}
		if !grant.Permission.IsValid() {
			continue
		}
		if best == "" || grant.Permission.HasPermission(best) {
			best = grant.Permission
		}
	}
	return best
}

// GrantFolderScopes returns the distinct granted scopes of the given share
// records, normalized: "" entries (root scope) are collapsed to nil so the
// result treats a root grant as a whole-KB grant. Used to build retrieval
// scopes and to trim the folder tree.
func GrantFolderScopes(grants []*KnowledgeBaseShare) []*string {
	seen := map[string]bool{}
	scopes := make([]*string, 0, len(grants))
	for _, grant := range grants {
		if grant == nil || grant.FolderPath == nil {
			// A whole-KB grant makes every other scope redundant.
			return []*string{nil}
		}
		path := NormalizeKnowledgeFolderPath(*grant.FolderPath)
		if path == "" || seen[path] {
			if path == "" {
				return []*string{nil}
			}
			continue
		}
		seen[path] = true
		scope := path
		scopes = append(scopes, &scope)
	}
	return scopes
}
