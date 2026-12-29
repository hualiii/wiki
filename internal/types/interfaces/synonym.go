package interfaces

import (
	"context"

	"github.com/Tencent/WeKnora/internal/types"
)

// SynonymService defines CRUD operations on tenant-scoped synonym groups.
type SynonymService interface {
	// ListGroups lists all synonym groups of the workspace.
	ListGroups(ctx context.Context) ([]*types.SynonymGroup, error)
	// CreateGroup creates a synonym group after validating its terms.
	CreateGroup(ctx context.Context, group *types.SynonymGroup) (*types.SynonymGroup, error)
	// UpdateGroup updates an existing synonym group (partial fields allowed).
	UpdateGroup(ctx context.Context, tenantID uint64, id string, terms types.SynonymTerms, description *string, enabled *bool) (*types.SynonymGroup, error)
	// DeleteGroup soft-deletes a synonym group.
	DeleteGroup(ctx context.Context, tenantID uint64, id string) error
	// MatchGroups returns the groups hit by the given query text and the
	// expanded query, without performing any retrieval. Used by the UI's
	// "try it" preview so users can verify a group before relying on it.
	MatchGroups(ctx context.Context, queryText string) (groups []*types.SynonymGroup, expandedQuery string, err error)
}

// SynonymQueryExpander expands a retrieval query with the synonyms of the
// workspaces the searched knowledge bases belong to. Implementations must be
// cheap on cache hit and must return the original text unchanged when nothing
// matches.
type SynonymQueryExpander interface {
	// ExpandQuery appends the synonyms of every matched group to the query
	// text for keyword-matching consumers (full-text retrieval and the rerank
	// query, which both treat terms as an OR match). The vector path
	// deliberately keeps the original sentence: appending terms there would
	// blur the sentence embedding.
	//
	// tenantIDs lists the workspaces whose libraries apply. Shared-KB
	// searches must pass the KB owner's workspace — the documents were
	// written (and the synonyms maintained) there — not the caller's.
	ExpandQuery(ctx context.Context, tenantIDs []uint64, queryText string) string
	// MatchedGroups returns the groups whose terms appear in the query text
	// across the given workspaces (empty slice when none). The chat pipeline
	// uses it to surface the term mapping to the answering model — expansion
	// alone widens recall, the glossary lets the model actually read the
	// retrieved passages as being about the user's wording.
	MatchedGroups(ctx context.Context, tenantIDs []uint64, queryText string) []*types.SynonymGroup
}

// SynonymGroupRepository defines persistence operations for synonym groups.
type SynonymGroupRepository interface {
	Create(ctx context.Context, group *types.SynonymGroup) error
	Update(ctx context.Context, group *types.SynonymGroup) error
	GetByID(ctx context.Context, tenantID uint64, id string) (*types.SynonymGroup, error)
	ListByTenant(ctx context.Context, tenantID uint64) ([]*types.SynonymGroup, error)
	Delete(ctx context.Context, tenantID uint64, id string) error
}
