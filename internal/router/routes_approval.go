package router

import (
	"github.com/Tencent/WeKnora/internal/handler"
	"github.com/gin-gonic/gin"
)

// RegisterApprovalRoutes mounts the content-approval center under
// /api/v1/approvals. The group is JWT-only (no apiKeyGroup): API keys are
// writer identities, never reviewers, so their requests are denied here by
// the global authorizer default — matching the audit-activity feed.
//
// Static siblings (pending / submitted / stats / pending-count) coexist with
// the :id parameter routes on gin's radix tree; gin resolves static segments
// before parameters.
func RegisterApprovalRoutes(r *gin.RouterGroup, approvalHandler *handler.ContentApprovalHandler, g *rbacGuards) {
	if approvalHandler == nil {
		return
	}
	approvals := r.Group("/approvals", g.Viewer())
	{
		// Box lists.
		approvals.GET("", approvalHandler.List)
		approvals.GET("/pending", approvalHandler.List)
		approvals.GET("/submitted", approvalHandler.List)
		approvals.GET("/records", approvalHandler.List)
		approvals.GET("/pending-count", approvalHandler.PendingCount)
		approvals.GET("/stats", approvalHandler.Stats)

		// Detail + actions. :id sub-paths cannot clash with the static
		// siblings above.
		approvals.GET("/:id", approvalHandler.GetRequest)
		approvals.GET("/:id/attachments", approvalHandler.ListAttachments)
		approvals.GET("/:id/attachments/:attachment_id", approvalHandler.DownloadAttachment)
		approvals.POST("/batch-review", approvalHandler.BatchReview)
		approvals.POST("/:id/approve", approvalHandler.Approve)
		approvals.POST("/:id/reject", approvalHandler.Reject)
		approvals.POST("/:id/cancel", approvalHandler.Cancel)
		approvals.POST("/:id/retry", approvalHandler.Retry)
	}
}
