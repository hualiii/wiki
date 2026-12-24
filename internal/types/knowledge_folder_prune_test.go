package types

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func node(path string, count int64, children ...*KnowledgeFolderNode) *KnowledgeFolderNode {
	return &KnowledgeFolderNode{Path: path, Name: KnowledgeFolderName(path), DocumentCount: count, Children: children}
}

func sampleTree() *KnowledgeFolderTree {
	// root: 2 docs; 产品资料: 3 (+TK6: 4, TK5: 1); 内部管理: 5
	return &KnowledgeFolderTree{
		RootDocumentCount:  2,
		TotalDocumentCount: 15,
		Folders: []*KnowledgeFolderNode{
			node("产品资料", 3,
				node("产品资料/TK6", 4),
				node("产品资料/TK5", 1),
			),
			node("内部管理", 5),
		},
	}
}

func TestPruneKnowledgeFolderTree(t *testing.T) {
	t.Run("nil scopes returns the tree unchanged", func(t *testing.T) {
		tree := sampleTree()
		pruned := PruneKnowledgeFolderTree(tree, nil)
		require.True(t, pruned == tree, "nil scopes must not rebuild the tree")
	})

	t.Run("granted folder keeps its subtree and hides siblings", func(t *testing.T) {
		pruned := PruneKnowledgeFolderTree(sampleTree(), []*string{strPtr("产品资料")})
		require.Len(t, pruned.Folders, 1)
		top := pruned.Folders[0]
		require.Equal(t, "产品资料", top.Path)
		require.Equal(t, int64(3), top.DocumentCount)
		require.Equal(t, int64(8), top.TotalCount, "3 own + 4 TK6 + 1 TK5")
		require.Len(t, top.Children, 2)
		require.Equal(t, int64(0), pruned.RootDocumentCount, "root docs are outside the grant")
		require.Equal(t, int64(8), pruned.TotalDocumentCount)
	})

	t.Run("deep grant materializes zero-count ancestors", func(t *testing.T) {
		pruned := PruneKnowledgeFolderTree(sampleTree(), []*string{strPtr("产品资料/TK6")})
		require.Len(t, pruned.Folders, 1)
		top := pruned.Folders[0]
		require.Equal(t, "产品资料", top.Path)
		require.Equal(t, int64(0), top.DocumentCount, "ancestor counts must not leak sibling content")
		require.Equal(t, int64(4), top.TotalCount)
		require.Len(t, top.Children, 1)
		require.Equal(t, "产品资料/TK6", top.Children[0].Path)
		require.Equal(t, int64(4), top.Children[0].DocumentCount)
		require.Equal(t, int64(4), pruned.TotalDocumentCount)
	})

	t.Run("multiple grants union with deduplicated totals", func(t *testing.T) {
		pruned := PruneKnowledgeFolderTree(sampleTree(), []*string{strPtr("产品资料"), strPtr("内部管理")})
		require.Equal(t, int64(13), pruned.TotalDocumentCount, "3+4+1+5")
		require.Len(t, pruned.Folders, 2)
	})

	t.Run("whole KB grant returns the original tree", func(t *testing.T) {
		tree := sampleTree()
		pruned := PruneKnowledgeFolderTree(tree, []*string{nil})
		require.True(t, pruned == tree)
	})

	t.Run("grants are normalized before matching", func(t *testing.T) {
		pruned := PruneKnowledgeFolderTree(sampleTree(), []*string{strPtr("产品资料/")})
		require.Len(t, pruned.Folders, 1)
		require.Equal(t, int64(8), pruned.TotalDocumentCount)
	})
}
