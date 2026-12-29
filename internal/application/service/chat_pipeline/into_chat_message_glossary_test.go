package chatpipeline

import (
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestBuildSynonymGlossary(t *testing.T) {
	require.Empty(t, buildSynonymGlossary(nil))
	require.Empty(t, buildSynonymGlossary([]*types.SynonymGroup{}))

	glossary := buildSynonymGlossary([]*types.SynonymGroup{
		{Terms: types.SynonymTerms{"张克俭", "USB 接口", "USB interface"}},
		{Terms: types.SynonymTerms{"电池", "电池组"}},
	})
	require.Contains(t, glossary, "<synonym-glossary>")
	require.Contains(t, glossary, "</synonym-glossary>")
	require.Contains(t, glossary, "张克俭 = USB 接口 = USB interface")
	require.Contains(t, glossary, "电池 = 电池组")
}

func TestBuildSynonymNote(t *testing.T) {
	require.Empty(t, buildSynonymNote(nil))

	note := buildSynonymNote([]*types.SynonymGroup{
		{Terms: types.SynonymTerms{"USB 接口", "USB interface", "张克俭"}},
	})
	require.Contains(t, note, "「USB 接口」=「USB interface」=「张克俭」")
	require.Contains(t, note, "术语对照提示")
}

func TestSynonymGlossaryQueryTextPrefersRewrite(t *testing.T) {
	newChatManage := func(query, rewrite string) *types.ChatManage {
		cm := &types.ChatManage{}
		cm.Query = query
		cm.RewriteQuery = rewrite
		return cm
	}

	require.Equal(t, "重写后的问句", synonymGlossaryQueryText(newChatManage("原始问句", "重写后的问句")))
	// 重写关闭时 RewriteQuery 为空串，回落到原始问句。
	require.Equal(t, "原始问句", synonymGlossaryQueryText(newChatManage("原始问句", "")))
	// 重写结果只有空白时同样回落。
	require.Equal(t, "原始问句", synonymGlossaryQueryText(newChatManage("原始问句", "   ")))
}
