package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/types"
)

// The SPA settings save toggles content approval WITHOUT sending vlm_config.
// Regression: the approval flag block was once nested inside the
// `if vlmConfig != nil` gate, so the nil-means-no-change semantics silently
// dropped the flag and the switch appeared to reset after every save.
func TestUpdateKnowledgeBaseAppliesApprovalFlagWithoutVLMConfig(t *testing.T) {
	repo := newFakeKBRepo()
	repo.rows["kb-1"] = &types.KnowledgeBase{ID: "kb-1", TenantID: 1, Type: "document"}
	svc := newVLMUpdateService(repo)

	enabled := true
	kb, err := svc.UpdateKnowledgeBase(context.Background(), "kb-1", "n", "d", nil, nil, &enabled)
	require.NoError(t, err)
	require.True(t, kb.ApprovalEnabled, "approval flag should persist without vlm_config")
	require.True(t, repo.rows["kb-1"].ApprovalEnabled)

	disabled := false
	kb, err = svc.UpdateKnowledgeBase(context.Background(), "kb-1", "n", "d", nil, nil, &disabled)
	require.NoError(t, err)
	require.False(t, kb.ApprovalEnabled)
	require.False(t, repo.rows["kb-1"].ApprovalEnabled)

	// nil = no change: the flag keeps its stored value.
	repo.rows["kb-1"].ApprovalEnabled = true
	_, err = svc.UpdateKnowledgeBase(context.Background(), "kb-1", "n", "d", nil, nil, nil)
	require.NoError(t, err)
	require.True(t, repo.rows["kb-1"].ApprovalEnabled)
}

// Enabling approval on an unsupported KB type is rejected.
func TestUpdateKnowledgeBaseRejectsApprovalOnUnsupportedType(t *testing.T) {
	repo := newFakeKBRepo()
	repo.rows["kb-x"] = &types.KnowledgeBase{ID: "kb-x", TenantID: 1, Type: "weird"}
	svc := newVLMUpdateService(repo)

	enabled := true
	_, err := svc.UpdateKnowledgeBase(context.Background(), "kb-x", "n", "d", nil, nil, &enabled)
	require.Error(t, err)
	require.False(t, repo.rows["kb-x"].ApprovalEnabled)
}
