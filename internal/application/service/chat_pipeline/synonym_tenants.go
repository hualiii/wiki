package chatpipeline

import (
	"context"

	"github.com/Tencent/WeKnora/internal/types"
)

// synonymTenantIDs lists the workspaces whose synonym libraries apply to a
// chat search: the caller's own workspace plus the owner workspace of every
// search target. Shared KBs keep their owner's library — the documents were
// written (and the synonyms maintained) there — while the caller's own KBs
// use the caller's library, so a mixed search unions both.
func synonymTenantIDs(ctx context.Context, chatManage *types.ChatManage) []uint64 {
	tenantIDs := make([]uint64, 0, 2)
	seen := make(map[uint64]struct{}, len(chatManage.SearchTargets)+1)
	if tenantID, ok := types.TenantIDFromContext(ctx); ok && tenantID != 0 {
		tenantIDs = append(tenantIDs, tenantID)
		seen[tenantID] = struct{}{}
	}
	for _, target := range chatManage.SearchTargets {
		if target == nil || target.TenantID == 0 {
			continue
		}
		if _, dup := seen[target.TenantID]; dup {
			continue
		}
		seen[target.TenantID] = struct{}{}
		tenantIDs = append(tenantIDs, target.TenantID)
	}
	return tenantIDs
}
