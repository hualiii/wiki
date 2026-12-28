package router

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestApprovalRoutesStaticAndParamCoexist(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	h := func(flag string) gin.HandlerFunc {
		return func(c *gin.Context) { c.String(http.StatusOK, flag) }
	}
	g := r.Group("/api/v1/approvals")
	{
		g.GET("", h("list"))
		g.GET("/pending", h("pending"))
		g.GET("/submitted", h("submitted"))
		g.GET("/pending-count", h("count"))
		g.GET("/:id", h("detail"))
		g.POST("/:id/approve", h("approve"))
	}
	for path, want := range map[string]string{
		"/api/v1/approvals":               "list",
		"/api/v1/approvals/pending":       "pending",
		"/api/v1/approvals/submitted":     "submitted",
		"/api/v1/approvals/pending-count": "count",
		"/api/v1/approvals/abc":           "detail",
	} {
		w := httptest.NewRecorder()
		req, _ := http.NewRequest(http.MethodGet, path, nil)
		r.ServeHTTP(w, req)
		if w.Code != http.StatusOK || w.Body.String() != want {
			t.Fatalf("GET %s => %d %q, want %q", path, w.Code, w.Body.String(), want)
		}
	}
}
