package config

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDingTalkValidation_RequiresCredentialsWhenEnabled(t *testing.T) {
	cfg := &Config{DingTalkAuth: &DingTalkAuthConfig{Enable: true}}
	err := ValidateConfig(cfg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "dingtalk_auth.app_key is required")
	assert.Contains(t, err.Error(), "dingtalk_auth.app_secret is required")
}

func TestDingTalkValidation_AcceptsCompleteConfig(t *testing.T) {
	cfg := &Config{DingTalkAuth: &DingTalkAuthConfig{
		Enable:      true,
		AppKey:      "k",
		AppSecret:   "s",
		RedirectURL: "https://weknora.example.com/api/v1/auth/dingtalk/callback",
	}}
	assert.NoError(t, ValidateConfig(cfg))
}

func TestDingTalkValidation_RejectsPrivateRedirectURL(t *testing.T) {
	for _, bad := range []string{
		"http://127.0.0.1:8080/api/v1/auth/dingtalk/callback",
		"http://localhost/api/v1/auth/dingtalk/callback",
		"http://192.168.1.10/api/v1/auth/dingtalk/callback",
		"file:///etc/passwd",
	} {
		cfg := &Config{DingTalkAuth: &DingTalkAuthConfig{Enable: true, AppKey: "k", AppSecret: "s", RedirectURL: bad}}
		err := ValidateConfig(cfg)
		require.Error(t, err, "redirect_url %q must be rejected", bad)
		assert.True(t, strings.Contains(err.Error(), "dingtalk_auth.redirect_url"),
			"error should name the offending field, got: %v", err)
	}
}

func TestDingTalkEnvOverrides(t *testing.T) {
	t.Setenv("DINGTALK_AUTH_ENABLE", "true")
	t.Setenv("DINGTALK_CORP_ID", "ding123")
	t.Setenv("DINGTALK_APP_KEY", "key-x")
	t.Setenv("DINGTALK_APP_SECRET", "sec-y")
	t.Setenv("DINGTALK_DISPLAY_NAME", "企业钉钉登录")

	cfg := &Config{}
	applyDingTalkEnvOverrides(cfg)
	d := cfg.DingTalkAuth
	require.NotNil(t, d)
	assert.True(t, d.Enable)
	assert.Equal(t, "ding123", d.CorpID)
	assert.Equal(t, "key-x", d.AppKey)
	assert.Equal(t, "sec-y", d.AppSecret)
	assert.Equal(t, "企业钉钉登录", d.DisplayName)
}

func TestDingTalkDisplayNameDefaults(t *testing.T) {
	cfg := &Config{}
	applyDingTalkEnvOverrides(cfg)
	assert.Equal(t, "钉钉登录", cfg.DingTalkAuth.DisplayName)
}
