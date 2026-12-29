package router

import (
	"github.com/Tencent/WeKnora/internal/handler"
	"github.com/gin-gonic/gin"
)

// RegisterSynonymRoutes registers tenant-level synonym group routes.
//
// Synonym groups shape retrieval for the whole workspace, so — like the
// other tenant-level configuration resources (web-search-providers,
// vector-stores) — reads are Viewer+ while every mutation is Admin+. The
// match preview is read-only (it only string-matches against stored groups),
// so it stays open to Viewer+ as well.
//
// The routes intentionally stay JWT-only: retrieval expansion happens inside
// HybridSearch regardless of how a search was started, so workspace API keys
// never need to reach this management surface directly.
func RegisterSynonymRoutes(r *gin.RouterGroup, h *handler.SynonymHandler, g *rbacGuards) {
	if h == nil {
		return
	}
	synonyms := r.Group("/synonyms")
	{
		synonyms.GET("", g.Viewer(), h.ListSynonymGroups)
		synonyms.POST("", g.Admin(), h.CreateSynonymGroup)
		// Preview is a static POST path; the :id param only exists on
		// PUT/DELETE, so there is no wildcard collision in the POST tree.
		synonyms.POST("/match", g.Viewer(), h.MatchSynonymGroups)
		synonyms.PUT("/:id", g.Admin(), h.UpdateSynonymGroup)
		synonyms.DELETE("/:id", g.Admin(), h.DeleteSynonymGroup)
	}
}
