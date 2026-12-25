package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
)

// TestNoAuthAPI_ExternalLoginRoutesArePublic guards the auth middleware's
// public-path whitelist: the DingTalk login surface (and the OIDC one it
// mirrors) must stay reachable without a WeKnora session. Registering the
// route without whitelisting it here silently 401s every login attempt —
// the browser redirect lands on the middleware before any handler runs.
func TestNoAuthAPI_ExternalLoginRoutesArePublic(t *testing.T) {
	gin.SetMode(gin.TestMode)

	public := map[string]string{
		"/api/v1/auth/oidc/config":       http.MethodGet,
		"/api/v1/auth/oidc/url":          http.MethodGet,
		"/api/v1/auth/oidc/start":        http.MethodGet,
		"/api/v1/auth/oidc/callback":     http.MethodGet,
		"/api/v1/auth/dingtalk/config":   http.MethodGet,
		"/api/v1/auth/dingtalk/start":    http.MethodGet,
		"/api/v1/auth/dingtalk/callback": http.MethodGet,
		"/api/v1/auth/login":             http.MethodPost,
		"/api/v1/auth/config":            http.MethodGet,
	}

	for path, method := range public {
		assert.True(t, isNoAuthAPI(path, method), "%s %s must be public", method, path)
	}

	// Non-whitelisted methods on the same paths stay gated.
	assert.False(t, isNoAuthAPI("/api/v1/auth/dingtalk/config", http.MethodPost))
	assert.False(t, isNoAuthAPI("/api/v1/auth/dingtalk/start", http.MethodPost))
}

// TestNoAuthAPI_DingTalkRoutesReachHandler walks a real request through the
// Auth middleware to prove it is forwarded (not 401'd) — the regression the
// whitelist omission actually produced in production.
func TestNoAuthAPI_DingTalkRoutesReachHandler(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(Auth(nil, nil, nil, nil, nil))
	reached := false
	r.GET("/api/v1/auth/dingtalk/config", func(c *gin.Context) {
		reached = true
		c.JSON(http.StatusOK, gin.H{"success": true, "enabled": false})
	})

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/auth/dingtalk/config", nil))
	assert.True(t, reached, "dingtalk config request must reach the handler without auth")
	assert.Equal(t, http.StatusOK, w.Code)
}
