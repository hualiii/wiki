package repository

import (
	"context"
	"errors"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"gorm.io/gorm"
)

// ErrSynonymGroupNotFound is returned when a synonym group does not exist in
// the tenant (or has been soft-deleted).
var ErrSynonymGroupNotFound = errors.New("synonym group not found")

// synonymGroupRepository implements persistence operations for synonym groups.
// Every query filters by tenant_id explicitly — there is no GORM-level tenant
// plugin in this codebase (see knowledgeBaseRepository for the same pattern).
type synonymGroupRepository struct {
	db *gorm.DB
}

// NewSynonymGroupRepository creates a new synonym group repository
func NewSynonymGroupRepository(db *gorm.DB) interfaces.SynonymGroupRepository {
	return &synonymGroupRepository{db: db}
}

// Create inserts a new synonym group.
func (r *synonymGroupRepository) Create(ctx context.Context, group *types.SynonymGroup) error {
	return r.db.WithContext(ctx).Create(group).Error
}

// Update saves mutable fields of a synonym group.
func (r *synonymGroupRepository) Update(ctx context.Context, group *types.SynonymGroup) error {
	return r.db.WithContext(ctx).Model(&types.SynonymGroup{}).
		Where("id = ? AND tenant_id = ?", group.ID, group.TenantID).
		Updates(map[string]interface{}{
			"terms":       group.Terms,
			"description": group.Description,
			"enabled":     group.Enabled,
		}).Error
}

// GetByID loads one synonym group of the tenant. Soft-deleted rows are
// excluded by GORM automatically via the DeletedAt field.
func (r *synonymGroupRepository) GetByID(ctx context.Context, tenantID uint64, id string) (*types.SynonymGroup, error) {
	var group types.SynonymGroup
	err := r.db.WithContext(ctx).
		Where("id = ? AND tenant_id = ?", id, tenantID).
		First(&group).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrSynonymGroupNotFound
		}
		return nil, err
	}
	return &group, nil
}

// ListByTenant returns all synonym groups of the workspace, newest first.
func (r *synonymGroupRepository) ListByTenant(ctx context.Context, tenantID uint64) ([]*types.SynonymGroup, error) {
	var groups []*types.SynonymGroup
	if err := r.db.WithContext(ctx).
		Where("tenant_id = ?", tenantID).
		Order("created_at DESC").
		Find(&groups).Error; err != nil {
		return nil, err
	}
	return groups, nil
}

// Delete soft-deletes a synonym group.
func (r *synonymGroupRepository) Delete(ctx context.Context, tenantID uint64, id string) error {
	res := r.db.WithContext(ctx).
		Where("id = ? AND tenant_id = ?", id, tenantID).
		Delete(&types.SynonymGroup{})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrSynonymGroupNotFound
	}
	return nil
}
