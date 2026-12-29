package service

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/google/uuid"
)

// synonymCacheTTL bounds how long a workspace's loaded groups stay valid
// without refresh. CRUD writes invalidate the cache eagerly; the TTL only
// covers multi-instance deployments where another replica performed the write.
const synonymCacheTTL = 5 * time.Minute

// maxSynonymExpansionTerms caps how many synonyms one query can gain, so a
// broad query cannot blow up into a huge keyword list.
const maxSynonymExpansionTerms = 20

// SynonymService implements CRUD on synonym groups plus the retrieval-side
// query expansion. The same instance serves writers and readers (singleton in
// the DI container, bound to both interfaces.SynonymService and
// interfaces.SynonymQueryExpander), so CRUD invalidation lands directly on
// the shared cache.
type SynonymService struct {
	repo interfaces.SynonymGroupRepository

	mu    sync.RWMutex
	cache map[uint64]*synonymCacheEntry
}

type synonymCacheEntry struct {
	groups   []*types.SynonymGroup
	loadedAt time.Time
}

// NewSynonymService creates a new synonym service
func NewSynonymService(repo interfaces.SynonymGroupRepository) *SynonymService {
	return &SynonymService{
		repo:  repo,
		cache: make(map[uint64]*synonymCacheEntry),
	}
}

// --- CRUD ---

// ListGroups lists all synonym groups of the workspace.
func (s *SynonymService) ListGroups(ctx context.Context) ([]*types.SynonymGroup, error) {
	tenantID := types.MustTenantIDFromContext(ctx)
	return s.repo.ListByTenant(ctx, tenantID)
}

// CreateGroup validates and persists a new synonym group.
func (s *SynonymService) CreateGroup(ctx context.Context, group *types.SynonymGroup) (*types.SynonymGroup, error) {
	tenantID := types.MustTenantIDFromContext(ctx)
	if err := group.Validate(); err != nil {
		return nil, errors.NewBadRequestError(err.Error())
	}
	group.ID = uuid.New().String()
	group.TenantID = tenantID
	if userID, ok := types.UserIDFromContext(ctx); ok {
		group.CreatedBy = userID
	}
	if err := s.repo.Create(ctx, group); err != nil {
		return nil, errors.NewInternalServerError(err.Error())
	}
	s.invalidateCache(tenantID)
	logger.Infof(ctx, "Created synonym group: tenant=%d, id=%s, terms=%v", tenantID, group.ID, group.Terms)
	return group, nil
}

// UpdateGroup updates an existing synonym group. nil pointers keep the old value.
func (s *SynonymService) UpdateGroup(ctx context.Context, tenantID uint64, id string, terms types.SynonymTerms, description *string, enabled *bool) (*types.SynonymGroup, error) {
	group, err := s.repo.GetByID(ctx, tenantID, id)
	if err != nil {
		return nil, mapSynonymRepoError(err)
	}
	if terms != nil {
		group.Terms = terms
	}
	if description != nil {
		group.Description = *description
	}
	if enabled != nil {
		group.Enabled = *enabled
	}
	if err := group.Validate(); err != nil {
		return nil, errors.NewBadRequestError(err.Error())
	}
	if err := s.repo.Update(ctx, group); err != nil {
		return nil, errors.NewInternalServerError(err.Error())
	}
	s.invalidateCache(tenantID)
	logger.Infof(ctx, "Updated synonym group: tenant=%d, id=%s", tenantID, group.ID)
	return group, nil
}

// DeleteGroup soft-deletes a synonym group.
func (s *SynonymService) DeleteGroup(ctx context.Context, tenantID uint64, id string) error {
	if err := s.repo.Delete(ctx, tenantID, id); err != nil {
		return mapSynonymRepoError(err)
	}
	s.invalidateCache(tenantID)
	logger.Infof(ctx, "Deleted synonym group: tenant=%d, id=%s", tenantID, id)
	return nil
}

// MatchGroups returns the groups hit by the query text plus the expanded
// query, without running any retrieval. Backs the UI's "try it" preview.
// matched_groups is always a JSON array (possibly empty), never null.
func (s *SynonymService) MatchGroups(ctx context.Context, queryText string) ([]*types.SynonymGroup, string, error) {
	tenantID, _ := types.TenantIDFromContext(ctx)
	groups := s.enabledGroupsFor(ctx, tenantID)
	matched := matchSynonymGroups(queryText, groups)
	if matched == nil {
		matched = []*types.SynonymGroup{}
	}
	expanded := expandWithGroups(queryText, matched)
	return matched, expanded, nil
}

func mapSynonymRepoError(err error) error {
	if err == repository.ErrSynonymGroupNotFound {
		return errors.NewNotFoundError(err.Error())
	}
	return errors.NewInternalServerError(err.Error())
}

func (s *SynonymService) invalidateCache(tenantID uint64) {
	s.mu.Lock()
	delete(s.cache, tenantID)
	s.mu.Unlock()
}

// --- query expansion (interfaces.SynonymQueryExpander side) ---

// MatchedGroups returns the groups whose terms appear in the query text across
// the given workspaces (empty slice when none). Shared matching semantics with
// ExpandQuery.
func (s *SynonymService) MatchedGroups(ctx context.Context, tenantIDs []uint64, queryText string) []*types.SynonymGroup {
	groups := s.groupsForTenants(ctx, tenantIDs)
	matched := matchSynonymGroups(strings.TrimSpace(queryText), groups)
	if matched == nil {
		matched = []*types.SynonymGroup{}
	}
	return matched
}

// ExpandQuery appends the synonyms of every matched group to the query
// text used by keyword-matching consumers (full-text retrieval and the rerank
// query). Matching runs on jieba tokens (exact, case-insensitive) plus
// substring containment for terms of two or more characters, which keeps
// multi-character Chinese jargon robust when jieba splits it differently.
// No match returns the original text unchanged.
//
// tenantIDs lists the workspaces whose libraries apply: the owner workspace
// of the knowledge bases being searched (shared KBs keep their owner's
// library, not the caller's), plus the caller's own for chat searches that
// mix both.
//
// The vector path deliberately keeps the original sentence — callers must not
// feed the expanded text to the embedding model, appending terms there would
// blur the sentence embedding.
func (s *SynonymService) ExpandQuery(ctx context.Context, tenantIDs []uint64, queryText string) string {
	queryText = strings.TrimSpace(queryText)
	if queryText == "" || len(tenantIDs) == 0 {
		return queryText
	}
	groups := s.groupsForTenants(ctx, tenantIDs)
	if len(groups) == 0 {
		return queryText
	}
	matched := matchSynonymGroups(queryText, groups)
	if len(matched) == 0 {
		return queryText
	}
	expanded := expandWithGroups(queryText, matched)
	if expanded != queryText {
		logger.Debugf(ctx, "Synonym expansion matched %d group(s) across %d workspace(s), keyword query expanded", len(matched), len(tenantIDs))
	}
	return expanded
}

// groupsForTenants unions the enabled groups of each workspace, deduped by
// group ID. A chat search may span the caller's own KBs and shared KBs from
// another workspace, so both libraries apply to the same query.
func (s *SynonymService) groupsForTenants(ctx context.Context, tenantIDs []uint64) []*types.SynonymGroup {
	if len(tenantIDs) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(tenantIDs))
	var out []*types.SynonymGroup
	for _, tenantID := range tenantIDs {
		if tenantID == 0 {
			continue
		}
		for _, group := range s.enabledGroupsFor(ctx, tenantID) {
			if _, dup := seen[group.ID]; dup {
				continue
			}
			seen[group.ID] = struct{}{}
			out = append(out, group)
		}
	}
	return out
}

// enabledGroupsFor returns the enabled groups of one workspace behind a read
// lock, refreshing the per-tenant cache when it is stale.
func (s *SynonymService) enabledGroupsFor(ctx context.Context, tenantID uint64) []*types.SynonymGroup {
	if tenantID == 0 {
		return nil
	}

	s.mu.RLock()
	entry, hit := s.cache[tenantID]
	s.mu.RUnlock()
	if hit && time.Since(entry.loadedAt) < synonymCacheTTL {
		return entry.groups
	}

	groups, err := s.repo.ListByTenant(ctx, tenantID)
	if err != nil {
		// Expansion is best-effort: on a backend failure keep serving the
		// stale cache (if any) rather than failing the retrieval request.
		logger.Warnf(ctx, "Failed to load synonym groups for tenant %d: %v", tenantID, err)
		if hit {
			return entry.groups
		}
		return nil
	}

	enabled := make([]*types.SynonymGroup, 0, len(groups))
	for _, group := range groups {
		if group.Enabled && len(group.Terms) >= 2 {
			enabled = append(enabled, group)
		}
	}

	s.mu.Lock()
	s.cache[tenantID] = &synonymCacheEntry{groups: enabled, loadedAt: time.Now()}
	s.mu.Unlock()
	return enabled
}

// --- matching helpers (shared by expansion and the match preview) ---

// matchSynonymGroups returns the groups whose terms appear in the query text.
func matchSynonymGroups(queryText string, groups []*types.SynonymGroup) []*types.SynonymGroup {
	if queryText == "" || len(groups) == 0 {
		return nil
	}
	tokens := tokenizeSynonymQuery(queryText)
	var matched []*types.SynonymGroup
	for _, group := range groups {
		if groupHitsQuery(queryText, group.Terms, tokens) {
			matched = append(matched, group)
		}
	}
	return matched
}

// groupHitsQuery reports whether any term of the group occurs in the query,
// either as an exact (case-insensitive) token or as a substring for terms of
// two or more characters.
func groupHitsQuery(queryText string, terms types.SynonymTerms, tokens map[string]struct{}) bool {
	lowerQuery := strings.ToLower(queryText)
	for _, term := range terms {
		key := strings.ToLower(strings.TrimSpace(term))
		if key == "" {
			continue
		}
		if _, ok := tokens[key]; ok {
			return true
		}
		if len([]rune(key)) >= 2 && strings.Contains(lowerQuery, key) {
			return true
		}
	}
	return false
}

// expandWithGroups appends the synonyms of the matched groups that are not
// already present in the query, preserving each group's term order.
func expandWithGroups(queryText string, matched []*types.SynonymGroup) string {
	if len(matched) == 0 {
		return queryText
	}
	existing := tokenizeSynonymQuery(queryText)
	// existing also feeds the raw lowercase containment check below so
	// multi-character terms already written in the query are not re-added.
	lowerQuery := strings.ToLower(queryText)

	added := 0
	extras := make([]string, 0, maxSynonymExpansionTerms)
	for _, group := range matched {
		for _, term := range group.Terms {
			key := strings.ToLower(strings.TrimSpace(term))
			if key == "" {
				continue
			}
			if _, ok := existing[key]; ok {
				continue
			}
			if strings.Contains(lowerQuery, key) {
				continue
			}
			existing[key] = struct{}{}
			extras = append(extras, strings.TrimSpace(term))
			added++
			if added >= maxSynonymExpansionTerms {
				return strings.Join(append([]string{queryText}, extras...), " ")
			}
		}
	}
	if added == 0 {
		return queryText
	}
	return strings.Join(append([]string{queryText}, extras...), " ")
}

// tokenizeSynonymQuery cuts the query into lowercase comparison tokens. The
// jieba global instance honours the JIEBA_DICT_DIR user dictionary, so
// proprietary jargon already fed there tokenizes as a single term.
func tokenizeSynonymQuery(queryText string) map[string]struct{} {
	tokens := make(map[string]struct{})
	for _, token := range types.Jieba.CutForSearch(queryText, true) {
		trimmed := strings.ToLower(strings.TrimSpace(token))
		if trimmed != "" {
			tokens[trimmed] = struct{}{}
		}
	}
	return tokens
}
