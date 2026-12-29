package types

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
)

// SynonymTerms is the equivalent-term list of a synonym group, persisted as a
// JSON array column. All terms in one group denote the same entity, so a query
// matching any of them expands to the whole group.
type SynonymTerms []string

// Value implements the driver.Valuer interface, used to convert SynonymTerms to database value
func (t SynonymTerms) Value() (driver.Value, error) {
	return json.Marshal(t)
}

// Scan implements the sql.Scanner interface, used to convert database value to SynonymTerms
func (t *SynonymTerms) Scan(value interface{}) error {
	if value == nil {
		return nil
	}
	b, ok := value.([]byte)
	if !ok {
		return nil
	}
	return json.Unmarshal(b, t)
}

// SynonymGroup represents a tenant-scoped synonym group: a set of equivalent
// terms for the same entity (person aliases, part nicknames, alternate
// spellings of domain jargon...). Retrieval expands matched terms so that a
// query written in one variant also recalls content written in another.
type SynonymGroup struct {
	// Unique identifier of the group (UUID)
	ID string `json:"id" gorm:"type:varchar(36);primaryKey"`
	// Workspace ID
	TenantID uint64 `json:"tenant_id"`
	// Equivalent terms of this group (at least 2)
	Terms SynonymTerms `json:"terms" gorm:"type:json"`
	// Optional human-readable description of what the terms denote
	Description string `json:"description" gorm:"type:varchar(512)"`
	// Disabled groups are excluded from query expansion but kept for later re-use
	Enabled bool `json:"enabled" gorm:"default:true"`
	// User ID that created the group
	CreatedBy string `json:"created_by" gorm:"type:varchar(36)"`
	// Creation time
	CreatedAt time.Time `json:"created_at"`
	// Last updated time
	UpdatedAt time.Time `json:"updated_at"`
	// Soft delete timestamp
	DeletedAt gorm.DeletedAt `json:"deleted_at" gorm:"index"`
}

// MaxSynonymTermsPerGroup caps the group size so one query can never expand
// into an unbounded keyword list.
const MaxSynonymTermsPerGroup = 32

// Validate checks the group invariants: at least 2 distinct non-empty terms
// after trimming, bounded group size and term length. Duplicated terms are
// dropped silently (case-insensitive), which keeps UI tag inputs forgiving.
func (g *SynonymGroup) Validate() error {
	seen := make(map[string]struct{}, len(g.Terms))
	cleaned := make(SynonymTerms, 0, len(g.Terms))
	for _, term := range g.Terms {
		trimmed := strings.TrimSpace(term)
		if trimmed == "" {
			continue
		}
		if len(trimmed) > 128 {
			return fmt.Errorf("synonym term too long (max 128 chars): %s", trimmed)
		}
		key := strings.ToLower(trimmed)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		cleaned = append(cleaned, trimmed)
	}
	if len(cleaned) < 2 {
		return fmt.Errorf("a synonym group requires at least 2 distinct non-empty terms")
	}
	if len(cleaned) > MaxSynonymTermsPerGroup {
		return fmt.Errorf("a synonym group allows at most %d terms", MaxSynonymTermsPerGroup)
	}
	g.Terms = cleaned
	return nil
}
