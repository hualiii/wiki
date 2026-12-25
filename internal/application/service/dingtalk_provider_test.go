package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/utils"
)

// newDingTalkTestProvider points the provider at a local httptest mux and
// whitelists loopback for the SSRF-safe HTTP client (same approach as the
// OIDC exchange tests).
func newDingTalkTestProvider(t *testing.T, mux *http.ServeMux) (*DingTalkIdentityProvider, *httptest.Server) {
	t.Helper()
	withOIDCSSRFWhitelist(t, "127.0.0.1")
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	p := NewDingTalkIdentityProvider()
	p.endpoints = dingTalkEndpoints{
		authorizeURL:   server.URL + "/oauth2/auth",
		userTokenURL:   server.URL + "/v1.0/oauth2/userAccessToken",
		usersMeURL:     server.URL + "/v1.0/contact/users/me",
		corpTokenURL:   server.URL + "/v1.0/oauth2/accessToken",
		userByUnionURL: server.URL + "/topapi/user/getbyunionid",
		userDetailURL:  server.URL + "/topapi/v2/user/get",
	}
	return p, server
}

func dingTalkTestConfig() *config.DingTalkAuthConfig {
	return &config.DingTalkAuthConfig{
		Enable:      true,
		AppKey:      "test-app-key",
		AppSecret:   "test-app-secret",
		RedirectURL: "https://weknora.example.com/api/v1/auth/dingtalk/callback",
		DisplayName: "钉钉登录",
	}
}

func TestBuildDingTalkAuthorizationURL(t *testing.T) {
	p := NewDingTalkIdentityProvider()
	url := p.BuildAuthorizationURL(dingTalkTestConfig(),
		"https://weknora.example.com/api/v1/auth/dingtalk/callback", "signed-state")
	assert.Contains(t, url, "login.dingtalk.com/oauth2/auth?")
	assert.Contains(t, url, "client_id=test-app-key")
	assert.Contains(t, url, "response_type=code")
	assert.Contains(t, url, "scope=openid")
	assert.Contains(t, url, "state=signed-state")
	assert.Contains(t, url, "redirect_uri=https%3A%2F%2Fweknora.example.com")
}

// TestResolveDingTalkIdentityHappyPath walks the full identity chain and
// asserts the trusted identity prefers the enterprise (org) email.
func TestResolveDingTalkIdentityHappyPath(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1.0/oauth2/userAccessToken", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var payload map[string]string
		require.NoError(t, json.Unmarshal(body, &payload))
		assert.Equal(t, "test-app-key", payload["clientId"])
		assert.Equal(t, "test-app-secret", payload["clientSecret"])
		assert.Equal(t, "one-time-auth-code", payload["code"])
		assert.Equal(t, "authorization_code", payload["grantType"])
		_, _ = w.Write([]byte(`{"accessToken":"user-token","refreshToken":"r","expireIn":7200}`))
	})
	mux.HandleFunc("/v1.0/contact/users/me", func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "user-token", r.Header.Get("x-acs-dingtalk-access-token"))
		_, _ = w.Write([]byte(`{"nick":"张三","avatarUrl":"https://a.example/x.png","openId":"op1","unionId":"uni-1","email":"zhangsan@gmail.com"}`))
	})
	mux.HandleFunc("/v1.0/oauth2/accessToken", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var payload map[string]string
		require.NoError(t, json.Unmarshal(body, &payload))
		assert.Equal(t, "test-app-key", payload["appKey"])
		assert.Equal(t, "test-app-secret", payload["appSecret"])
		_, _ = w.Write([]byte(`{"accessToken":"corp-token","expireIn":7200}`))
	})
	mux.HandleFunc("/topapi/user/getbyunionid", func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "corp-token", r.URL.Query().Get("access_token"))
		body, _ := io.ReadAll(r.Body)
		var payload map[string]string
		require.NoError(t, json.Unmarshal(body, &payload))
		assert.Equal(t, "uni-1", payload["unionid"])
		_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok","result":{"userid":"0123"}}`))
	})
	mux.HandleFunc("/topapi/v2/user/get", func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "corp-token", r.URL.Query().Get("access_token"))
		body, _ := io.ReadAll(r.Body)
		var payload map[string]string
		require.NoError(t, json.Unmarshal(body, &payload))
		// v2/user/get is keyed by the enterprise-internal userid, not the unionId.
		assert.Equal(t, "0123", payload["userid"])
		_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok","result":{"userid":"0123","name":"张三","org_email":"zhangsan@corp.example.com","email":""}}`))
	})

	p, _ := newDingTalkTestProvider(t, mux)
	identity, err := p.ResolveTrustedIdentity(context.Background(), dingTalkTestConfig(), "one-time-auth-code")
	require.NoError(t, err)
	require.NotNil(t, identity)
	assert.Equal(t, "uni-1", identity.Subject)
	assert.Equal(t, "张三", identity.Username)
	// The managed org email wins over the personal mailbox / users/me email.
	assert.Equal(t, "zhangsan@corp.example.com", identity.Email)
}

func TestResolveDingTalkIdentityCorpMismatch(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1.0/oauth2/userAccessToken", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"accessToken":"user-token","expireIn":7200}`))
	})
	mux.HandleFunc("/v1.0/contact/users/me", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"nick":"外部用户","unionId":"uni-outsider"}`))
	})
	mux.HandleFunc("/v1.0/oauth2/accessToken", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"accessToken":"corp-token","expireIn":7200}`))
	})
	mux.HandleFunc("/topapi/user/getbyunionid", func(w http.ResponseWriter, r *http.Request) {
		// 60121 = unionid does not belong to this enterprise.
		_, _ = w.Write([]byte(`{"errcode":60121,"errmsg":"unionid not exist"}`))
	})

	p, _ := newDingTalkTestProvider(t, mux)
	_, err := p.ResolveTrustedIdentity(context.Background(), dingTalkTestConfig(), "code")
	require.Error(t, err)
	var derr *DingTalkError
	require.ErrorAs(t, err, &derr)
	assert.Equal(t, "corp_mismatch", derr.Code)
}

func TestResolveDingTalkIdentityMissingEmail(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1.0/oauth2/userAccessToken", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"accessToken":"user-token","expireIn":7200}`))
	})
	mux.HandleFunc("/v1.0/contact/users/me", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"nick":"无邮箱","unionId":"uni-2"}`))
	})
	mux.HandleFunc("/v1.0/oauth2/accessToken", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"accessToken":"corp-token","expireIn":7200}`))
	})
	mux.HandleFunc("/topapi/user/getbyunionid", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"errcode":0,"result":{"userid":"0456"}}`))
	})
	mux.HandleFunc("/topapi/v2/user/get", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"errcode":0,"result":{"userid":"0456","name":"无邮箱"}}`))
	})

	p, _ := newDingTalkTestProvider(t, mux)
	_, err := p.ResolveTrustedIdentity(context.Background(), dingTalkTestConfig(), "code")
	require.Error(t, err)
	var derr *DingTalkError
	require.ErrorAs(t, err, &derr)
	assert.Equal(t, "missing_email", derr.Code)
}

func TestResolveDingTalkIdentityUpstreamError(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1.0/oauth2/userAccessToken", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
	})
	p, _ := newDingTalkTestProvider(t, mux)
	_, err := p.ResolveTrustedIdentity(context.Background(), dingTalkTestConfig(), "code")
	require.Error(t, err)
	var derr *DingTalkError
	require.ErrorAs(t, err, &derr)
	assert.Equal(t, "upstream_unreachable", derr.Code)
}

// TestDingTalkProviderDoesNotLeakSecretsIntoLogs walks the failure path and
// asserts error strings never carry the app secret or user access token.
func TestDingTalkProviderDoesNotLeakSecretsIntoLogs(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1.0/oauth2/userAccessToken", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	p, _ := newDingTalkTestProvider(t, mux)
	_, err := p.ResolveTrustedIdentity(context.Background(), dingTalkTestConfig(), "code")
	require.Error(t, err)
	assert.False(t, strings.Contains(err.Error(), "test-app-secret"))
	assert.False(t, strings.Contains(utils.SanitizeForLog(err.Error()), "test-app-secret"))
}

func TestDingTalkLoginEnabled(t *testing.T) {
	assert.False(t, DingTalkLoginEnabled(nil))
	assert.False(t, DingTalkLoginEnabled(&config.DingTalkAuthConfig{Enable: true}))
	assert.False(t, DingTalkLoginEnabled(&config.DingTalkAuthConfig{Enable: true, AppKey: "k"}))
	assert.True(t, DingTalkLoginEnabled(&config.DingTalkAuthConfig{Enable: true, AppKey: "k", AppSecret: "s"}))
}
