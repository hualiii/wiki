package access

import (
	"context"

	"github.com/Tencent/WeKnora/internal/types"
)

// Folder-scope enforcement helpers.
//
// KB-boundary grants (ResolveKB / route middleware) answer "may this caller
// reach the knowledge base at all". A folder-scoped share passes that boundary
// at its grant role, so every resource entry point that exposes per-folder
// content must additionally verify the accessed path against the grant's
// folder scopes. nil scopes mean unrestricted; non-nil scopes restrict.

// KBFolderScopesForKB returns the caller's folder restriction for kbID from
// previously resolved grants carried in ctx. nil means unrestricted: the
// caller is the owner tenant, holds a whole-KB share, arrived through a
// shared agent, or the KB was never resolved through a folder-scoped grant.
func KBFolderScopesForKB(ctx context.Context, kbID string) []types.KBFolderScope {
	if kbID == "" {
		return nil
	}
	caller := types.CallerFromContext(ctx)
	grants, _ := ctx.Value(types.KBGrantsContextKey).([]kbGrant)
	for _, grant := range grants {
		if grant.kbID == kbID && grant.caller == caller {
			return grant.folderScopes
		}
	}
	return nil
}

// RequireKBFolderPermission reports whether the caller's grant on kbID covers
// folderPath with at least the required role. Unrestricted grants pass — the
// KB-boundary check has already validated the caller; folder-scoped grants
// pass only when some scope covers the path at the required role.
func RequireKBFolderPermission(ctx context.Context, kbID, folderPath string, required types.OrgMemberRole) bool {
	scopes := KBFolderScopesForKB(ctx, kbID)
	if scopes == nil {
		return true
	}
	if !required.IsValid() {
		return false
	}
	for _, scope := range scopes {
		if scope.Permission.IsValid() && scope.Permission.HasPermission(required) &&
			types.IsWithinFolderScope(folderPath, &scope.Path) {
			return true
		}
	}
	return false
}

// RequireKBFolderMove is the move/rename gate: both the source and the target
// path must be covered. Checking only the target would let callers pull
// foreign files into their grant; checking only the source would let them
// push granted files out of it.
func RequireKBFolderMove(ctx context.Context, kbID, sourcePath, targetPath string, required types.OrgMemberRole) bool {
	return RequireKBFolderPermission(ctx, kbID, sourcePath, required) &&
		RequireKBFolderPermission(ctx, kbID, targetPath, required)
}

// FolderScopePaths flattens the grant's folder scopes to normalized paths.
// nil when unrestricted; a whole-KB share entry (empty path) also yields nil
// because it covers every directory. Retrieval scope building uses this to
// decide between whole-KB search and folder-restricted search.
func FolderScopePaths(ctx context.Context, kbID string) []*string {
	scopes := KBFolderScopesForKB(ctx, kbID)
	if scopes == nil {
		return nil
	}
	paths := make([]*string, 0, len(scopes))
	for _, scope := range scopes {
		if scope.Path == "" {
			// Whole-KB entry: covers everything, so no restriction remains.
			return nil
		}
		path := scope.Path
		paths = append(paths, &path)
	}
	return paths
}

// CoveringKBFolderScope returns the highest-permission grant scope that
// covers folderPath, or nil when the caller's grant on kbID is unrestricted
// (owner, shared agent, task context) or covers nothing. Audit trails use it
// to attribute a cross-org action to the organization whose share authorized
// it.
func CoveringKBFolderScope(ctx context.Context, kbID, folderPath string) *types.KBFolderScope {
	scopes := KBFolderScopesForKB(ctx, kbID)
	if scopes == nil {
		return nil
	}
	var best *types.KBFolderScope
	for i := range scopes {
		scope := &scopes[i]
		if !scope.Permission.IsValid() || !types.IsWithinFolderScope(folderPath, &scope.Path) {
			continue
		}
		if best == nil || scope.Permission.HasPermission(best.Permission) {
			best = scope
		}
	}
	return best
}
