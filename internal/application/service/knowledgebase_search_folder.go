package service

import (
	"context"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
)

// restrictParamsToFolders clips a hybrid search to the caller's folder-scoped
// share grants. KBs reached through a whole-KB grant (or owned outright)
// impose no restriction; folder-scoped grants are resolved into an allowed
// knowledge ID set that is intersected into params.KnowledgeIDs before
// recall. When the search spans both restricted and unrestricted KBs, the
// unrestricted KBs contribute their full document ID sets so their recall is
// not accidentally clipped by the shared filter.
//
// An empty allowed set reports emptyResult=true so the caller returns an
// empty search (never "no filter"): engines treat an absent KnowledgeIDs
// filter as unrestricted, so an explicit early return is the only safe
// encoding of "nothing is granted".
func (s *knowledgeBaseService) restrictParamsToFolders(
	ctx context.Context,
	kbs []*types.KnowledgeBase,
	params *types.SearchParams,
) (emptyResult bool, err error) {
	restricted := 0
	allowed := make(map[string]struct{})
	for _, kb := range kbs {
		if kb == nil {
			continue
		}
		scopes := access.FolderScopePaths(ctx, kb.ID)
		if scopes == nil {
			continue
		}
		restricted++
		ids, err := s.kgRepo.ListKnowledgeIDsInFolderScopes(ctx, kb.TenantID, kb.ID, scopes)
		if err != nil {
			logger.ErrorWithFields(ctx, err, map[string]interface{}{
				"knowledge_base_id": kb.ID,
			})
			return false, err
		}
		for _, id := range ids {
			allowed[id] = struct{}{}
		}
	}
	if restricted == 0 {
		return false, nil
	}

	// Unrestricted KBs keep their full recall: add every document ID so the
	// shared KnowledgeIDs filter does not clip them.
	for _, kb := range kbs {
		if kb == nil || access.FolderScopePaths(ctx, kb.ID) != nil {
			continue
		}
		ids, err := s.kgRepo.ListKnowledgeIDsInFolderScopes(ctx, kb.TenantID, kb.ID, nil)
		if err != nil {
			logger.ErrorWithFields(ctx, err, map[string]interface{}{
				"knowledge_base_id": kb.ID,
			})
			return false, err
		}
		for _, id := range ids {
			allowed[id] = struct{}{}
		}
	}

	if len(allowed) == 0 {
		logger.Infof(ctx, "Folder-scoped grants allow no documents; search returns empty")
		return true, nil
	}

	if len(params.KnowledgeIDs) > 0 {
		filtered := make([]string, 0, len(params.KnowledgeIDs))
		for _, id := range params.KnowledgeIDs {
			if _, ok := allowed[id]; ok {
				filtered = append(filtered, id)
			}
		}
		if len(filtered) == 0 {
			logger.Infof(ctx, "Folder-scoped grants exclude every requested document; search returns empty")
			return true, nil
		}
		params.KnowledgeIDs = filtered
		return false, nil
	}

	ids := make([]string, 0, len(allowed))
	for id := range allowed {
		ids = append(ids, id)
	}
	params.KnowledgeIDs = ids
	logger.Infof(ctx, "Search restricted to %d granted documents across %d folder-scoped KBs",
		len(ids), restricted)
	return false, nil
}
