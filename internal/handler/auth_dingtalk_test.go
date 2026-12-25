package handler

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	secutils "github.com/Tencent/WeKnora/internal/utils"
)

// stubDingTalkUserService only implements LoginWithDingTalk; every other
// UserService call panics via the nil interface embedding.
type stubDingTalkUserService struct {
	interfaces.UserService
	login func(ctx context.Context, info *types.OIDCUserInfo, provisioning types.TenantProvisioningMode) (*types.OIDCCallbackResponse, error)
}

func (s *stubDingTalkUserService) LoginWithDingTalk(
	ctx context.Context, info *types.OIDCUserInfo, provisioning types.TenantProvisioningMode,
) (*types.OIDCCallbackResponse, error) {
	return s.login(ctx, info, provisioning)
}

// fakeDingTalkProvider replaces the real DingTalk API chain in handler tests.
type fakeDingTalkProvider struct {
	authURL string
	resolve func(ctx context.Context, cfg *config.DingTalkAuthConfig, authCode string) (*types.OIDCUserInfo, error)
}

func (f *fakeDingTalkProvider) BuildAuthorizationURL(
	cfg *config.DingTalkAuthConfig, callbackURL, state string,
) string {
	clientID := ""
	if cfg != nil {
		clientID = cfg.AppKey
	}
	return f.authURL + "?client_id=" + url.QueryEscape(clientID) +
		"&redirect_uri=" + url.QueryEscape(callbackURL) +
		"&state=" + url.QueryEscape(state)
}

func (f *fakeDingTalkProvider) ResolveTrustedIdentity(
	ctx context.Context, cfg *config.DingTalkAuthConfig, authCode string,
) (*types.OIDCUserInfo, error) {
	return f.resolve(ctx, cfg, authCode)
}

func newDingTalkTestHandler(
	t *testing.T, cfg *config.Config, login func(context.Context, *types.OIDCUserInfo, types.TenantProvisioningMode) (*types.OIDCCallbackResponse, error),
	provider *fakeDingTalkProvider,
) (*AuthHandler, *gin.Engine) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	h := NewAuthHandler(cfg, &stubDingTalkUserService{login: login}, nil, nil, nil)
	h.dingtalkProvider = provider
	r := gin.New()
	r.Use(errorCapture())
	r.GET("/auth/dingtalk/config", h.GetDingTalkConfig)
	r.GET("/auth/dingtalk/start", h.DingTalkStart)
	r.GET("/auth/dingtalk/callback", h.DingTalkRedirectCallback)
	return h, r
}

func dingTalkEnabledConfig() *config.Config {
	return &config.Config{
		FrontendBaseURL: "https://spa.example.com",
		DingTalkAuth: &config.DingTalkAuthConfig{
			Enable:      true,
			AppKey:      "k",
			AppSecret:   "s",
			DisplayName: "钉钉登录",
		},
	}
}

func fragmentParam(t *testing.T, location, key string) string {
	t.Helper()
	idx := strings.Index(location, "#")
	require.GreaterOrEqual(t, idx, 0, "location must carry a fragment: %s", location)
	params, err := url.ParseQuery(location[idx+1:])
	require.NoError(t, err)
	return params.Get(key)
}

func TestGetDingTalkConfig(t *testing.T) {
	_, r := newDingTalkTestHandler(t, &config.Config{}, nil, &fakeDingTalkProvider{authURL: "http://dt"})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/auth/dingtalk/config", nil))
	require.Equal(t, http.StatusOK, w.Code)

	var body types.OIDCConfigResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	assert.False(t, body.Enabled)

	_, r = newDingTalkTestHandler(t, dingTalkEnabledConfig(), nil, &fakeDingTalkProvider{authURL: "http://dt"})
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/auth/dingtalk/config", nil))
	require.Equal(t, http.StatusOK, w.Code)
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	assert.True(t, body.Enabled)
	assert.Equal(t, "钉钉登录", body.ProviderDisplayName)
}

func TestDingTalkStart_DisabledReturns403(t *testing.T) {
	_, r := newDingTalkTestHandler(t, &config.Config{}, nil, &fakeDingTalkProvider{authURL: "http://dt"})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/auth/dingtalk/start", nil))
	assert.Equal(t, http.StatusForbidden, w.Code)
}

// TestDingTalkStart_RedirectsAndBindsCookie mirrors TestOIDCStart_RedirectsToAuthProvider:
// a 302 to the provider authorization page plus the HttpOnly nonce cookie.
func TestDingTalkStart_RedirectsAndBindsCookie(t *testing.T) {
	_, r := newDingTalkTestHandler(t, dingTalkEnabledConfig(), nil, &fakeDingTalkProvider{authURL: "https://login.dingtalk.com/oauth2/auth"})
	req := httptest.NewRequest(http.MethodGet, "/auth/dingtalk/start", nil)
	req.Header.Set("X-Forwarded-Proto", "https")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusFound, w.Code)
	loc := w.Header().Get("Location")
	assert.True(t, strings.HasPrefix(loc, "https://login.dingtalk.com/oauth2/auth?"))
	parsed, err := url.Parse(loc)
	require.NoError(t, err)
	q := parsed.Query()
	assert.Equal(t, "k", q.Get("client_id"))
	assert.Equal(t, "https://spa.example.com/api/v1/auth/dingtalk/callback", q.Get("redirect_uri"))
	assert.NotEmpty(t, q.Get("state"), "signed state must be present")

	var nonceCookie *http.Cookie
	for _, ck := range w.Result().Cookies() {
		if ck.Name == dingTalkNonceCookieName && ck.Value != "" {
			nonceCookie = ck
		}
	}
	require.NotNil(t, nonceCookie, "nonce cookie must be set")
	// The state must verify against the cookie nonce and the callback URL.
	payload, err := secutils.VerifyOIDCState(q.Get("state"))
	require.NoError(t, err)
	assert.Equal(t, nonceCookie.Value, payload.Nonce)
	assert.Equal(t, "https://spa.example.com/api/v1/auth/dingtalk/callback", payload.RedirectURI)
}

// TestDingTalkCallback_RejectsBadStates covers missing / tampered / cookie-less
// states: every variant must land back on the login page with an error fragment.
func TestDingTalkCallback_RejectsBadStates(t *testing.T) {
	_, r := newDingTalkTestHandler(t, dingTalkEnabledConfig(), nil, &fakeDingTalkProvider{authURL: "https://dt"})

	cases := []struct {
		name  string
		state string
		nonce string // cookie value; empty = no cookie
	}{
		{"missing state", "", ""},
		{"tampered state", "garbage.state", ""},
		{"valid signature without cookie", mustSignState(t, "nonce1"), ""},
		{"cookie nonce mismatch", mustSignState(t, "nonce1"), "other"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			target := "/auth/dingtalk/callback?authCode=abc"
			if tc.state != "" {
				target += "&state=" + url.QueryEscape(tc.state)
			}
			req := httptest.NewRequest(http.MethodGet, target, nil)
			req.Header.Set("X-Forwarded-Proto", "https")
			if tc.nonce != "" {
				req.AddCookie(&http.Cookie{Name: dingTalkNonceCookieName, Value: tc.nonce})
			}
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)

			require.Equal(t, http.StatusFound, w.Code)
			loc := w.Header().Get("Location")
			assert.True(t, strings.HasPrefix(loc, "https://spa.example.com/"), "must redirect to frontend, got %s", loc)
			assert.Equal(t, "dingtalk_invalid_state", fragmentParam(t, loc, "oidc_error"))
		})
	}
}

func TestDingTalkCallback_MissingAuthCode(t *testing.T) {
	_, r := newDingTalkTestHandler(t, dingTalkEnabledConfig(), nil, &fakeDingTalkProvider{authURL: "https://dt"})
	req := dingTalkCallbackRequest(t, "nonce1", "")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusFound, w.Code)
	loc := w.Header().Get("Location")
	assert.Equal(t, "missing_code", fragmentParam(t, loc, "oidc_error"))
}

func TestDingTalkCallback_UserCancelled(t *testing.T) {
	_, r := newDingTalkTestHandler(t, dingTalkEnabledConfig(), nil, &fakeDingTalkProvider{authURL: "https://dt"})
	req := httptest.NewRequest(http.MethodGet, "/auth/dingtalk/callback?error=access_denied&state=x", nil)
	req.Header.Set("X-Forwarded-Proto", "https")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusFound, w.Code)
	loc := w.Header().Get("Location")
	assert.Equal(t, "dingtalk_cancelled", fragmentParam(t, loc, "oidc_error"))
	assert.NotEmpty(t, fragmentParam(t, loc, "oidc_error_description"))
}

// TestDingTalkCallback_ProviderErrorsDoNotCreateAccounts asserts the known
// provider failure codes map to their dedicated frontend error keys.
func TestDingTalkCallback_ProviderErrorsDoNotCreateAccounts(t *testing.T) {
	cases := []struct {
		name        string
		resolveErr  error
		wantErrCode string
	}{
		{
			name:        "missing enterprise email",
			resolveErr:  &service.DingTalkError{Code: "missing_email", Detail: "none"},
			wantErrCode: "dingtalk_no_email",
		},
		{
			name:        "outside enterprise",
			resolveErr:  &service.DingTalkError{Code: "corp_mismatch", Detail: "60121"},
			wantErrCode: "dingtalk_corp_mismatch",
		},
		{
			name:        "unknown provider failure",
			resolveErr:  &service.DingTalkError{Code: "weird", Detail: "x"},
			wantErrCode: "dingtalk_login_failed",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, r := newDingTalkTestHandler(t, dingTalkEnabledConfig(), nil, &fakeDingTalkProvider{
				authURL: "https://dt",
				resolve: func(context.Context, *config.DingTalkAuthConfig, string) (*types.OIDCUserInfo, error) {
					return nil, tc.resolveErr
				},
			})
			req := dingTalkCallbackRequest(t, "nonce1", "code-1")
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)

			require.Equal(t, http.StatusFound, w.Code)
			loc := w.Header().Get("Location")
			assert.Equal(t, tc.wantErrCode, fragmentParam(t, loc, "oidc_error"))
			assert.NotEmpty(t, fragmentParam(t, loc, "oidc_error_description"))
		})
	}
}

// TestDingTalkCallback_SuccessDeliversTokensViaFragment walks the happy path:
// trusted identity → LoginWithDingTalk → #oidc_result= payload carrying the
// WeKnora token pair; the DingTalk token never appears in the redirect.
func TestDingTalkCallback_SuccessDeliversTokensViaFragment(t *testing.T) {
	var captured *types.OIDCUserInfo
	var capturedProvisioning types.TenantProvisioningMode
	_, r := newDingTalkTestHandler(t, dingTalkEnabledConfig(),
		func(_ context.Context, info *types.OIDCUserInfo, provisioning types.TenantProvisioningMode) (*types.OIDCCallbackResponse, error) {
			captured = info
			capturedProvisioning = provisioning
			return &types.OIDCCallbackResponse{
				Success:      true,
				User:         &types.User{ID: "u1", Email: info.Email, Username: info.Username, IsActive: true},
				Token:        "weknora-access-token",
				RefreshToken: "weknora-refresh-token",
				IsNewUser:    true,
			}, nil
		}, &fakeDingTalkProvider{
			authURL: "https://dt",
			resolve: func(_ context.Context, _ *config.DingTalkAuthConfig, authCode string) (*types.OIDCUserInfo, error) {
				assert.Equal(t, "code-1", authCode)
				return &types.OIDCUserInfo{Subject: "uni-1", Username: "张三", Email: "zs@corp.example.com"}, nil
			},
		})

	req := dingTalkCallbackRequest(t, "nonce1", "code-1")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusFound, w.Code)
	loc := w.Header().Get("Location")
	payload := fragmentParam(t, loc, "oidc_result")
	require.NotEmpty(t, payload)

	decoded, err := base64.RawURLEncoding.DecodeString(payload)
	require.NoError(t, err)
	var resp types.OIDCCallbackResponse
	require.NoError(t, json.Unmarshal(decoded, &resp))
	assert.True(t, resp.Success)
	assert.Equal(t, "weknora-access-token", resp.Token)
	assert.Equal(t, "weknora-refresh-token", resp.RefreshToken)
	assert.True(t, resp.IsNewUser)
	// DingTalk access tokens must never be forwarded to the SPA.
	assert.NotContains(t, string(decoded), "dingtalk-user-token")

	require.NotNil(t, captured)
	assert.Equal(t, "zs@corp.example.com", captured.Email)
	assert.Equal(t, types.TenantProvisioningCreatePersonal, capturedProvisioning)

	// The nonce cookie is one-time use and must be cleared on success.
	var cleared bool
	for _, ck := range w.Result().Cookies() {
		if ck.Name == dingTalkNonceCookieName && ck.Value == "" {
			cleared = ck.MaxAge < 0
		}
	}
	assert.True(t, cleared, "nonce cookie must be cleared after use")
}

func TestDingTalkCallback_AccountDisabled(t *testing.T) {
	_, r := newDingTalkTestHandler(t, dingTalkEnabledConfig(),
		func(context.Context, *types.OIDCUserInfo, types.TenantProvisioningMode) (*types.OIDCCallbackResponse, error) {
			return &types.OIDCCallbackResponse{Success: false, Message: "Account is disabled"}, nil
		}, &fakeDingTalkProvider{
			authURL: "https://dt",
			resolve: func(context.Context, *config.DingTalkAuthConfig, string) (*types.OIDCUserInfo, error) {
				return &types.OIDCUserInfo{Subject: "uni-1", Email: "zs@corp.example.com"}, nil
			},
		})

	req := dingTalkCallbackRequest(t, "nonce1", "code-1")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusFound, w.Code)
	loc := w.Header().Get("Location")
	assert.Equal(t, "dingtalk_account_disabled", fragmentParam(t, loc, "oidc_error"))
}

// dingTalkCallbackRequest builds a callback request with a freshly signed
// state bound to the given nonce cookie.
func dingTalkCallbackRequest(t *testing.T, nonce, authCode string) *http.Request {
	t.Helper()
	target := "/auth/dingtalk/callback?state=" + url.QueryEscape(mustSignState(t, nonce))
	if authCode != "" {
		target += "&authCode=" + url.QueryEscape(authCode)
	}
	req := httptest.NewRequest(http.MethodGet, target, nil)
	req.Header.Set("X-Forwarded-Proto", "https")
	req.AddCookie(&http.Cookie{Name: dingTalkNonceCookieName, Value: nonce})
	return req
}

func mustSignState(t *testing.T, nonce string) string {
	t.Helper()
	state, err := secutils.SignOIDCState(&secutils.OIDCStatePayload{
		Nonce:       nonce,
		RedirectURI: "https://spa.example.com/api/v1/auth/dingtalk/callback",
	})
	require.NoError(t, err)
	return state
}
