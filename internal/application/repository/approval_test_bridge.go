package repository

import (
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"gorm.io/gorm"
)

// NewKnowledgeApprovalRepositoryForTest exposes the approval repository for
// in-memory service tests (production code uses the dig-provided instance).
func NewKnowledgeApprovalRepositoryForTest(db *gorm.DB) interfaces.KnowledgeApprovalRepository {
	return NewKnowledgeApprovalRepository(db)
}
