package handler

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	stderrors "errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	secutils "github.com/Tencent/WeKnora/internal/utils"
)

// DingTalk enterprise internal app login handlers. The flow mirrors the
// OIDC redirect flow's security posture:
//
//	/auth/dingtalk/start    → sign a short-lived state, bind it to this
//	                          browser via an HttpOnly cookie, 302 to the
//	                          DingTalk consent page
//	/auth/dingtalk/callback → verify the state (signature + freshness +
//	                          cookie binding, one-time use), exchange the
//	                          auth code server-side, resolve the trusted
//	                          enterprise identity, match/provision the
//	                          local account, and hand the login result to
//	                          the SPA via the same #oidc_result= hash
//	                          delivery the OIDC callback already uses
//
// DingTalk access tokens and the app secret never leave the server; the
// SPA only ever receives the WeKnora token pair.
const (
	dingTalkNonceCookieName   = "weknora_dingtalk_nonce"
	dingTalkNonceCookieMaxAge = 600
)

// dingTalkIdentityProvider is the handler-facing surface of the DingTalk
// provider adapter. service.DingTalkIdentityProvider is the production
// implementation; tests stub this interface.
type dingTalkIdentityProvider interface {
	BuildAuthorizationURL(cfg *config.DingTalkAuthConfig, callbackURL, state string) string
	ResolveTrustedIdentity(ctx context.Context, cfg *config.DingTalkAuthConfig, authCode string) (*types.OIDCUserInfo, error)
}

// dingTalkLoginEnabled reports whether the login surface is usable with the
// current configuration.
func (h *AuthHandler) dingTalkLoginEnabled() bool {
	return service.DingTalkLoginEnabled(h.dingTalkAuthConfig())
}

func (h *AuthHandler) dingTalkAuthConfig() *config.DingTalkAuthConfig {
	if h.configInfo == nil {
		return nil
	}
	return h.configInfo.DingTalkAuth
}

// GetDingTalkConfig godoc
// @Summary      获取钉钉登录配置
// @Description  返回钉钉登录是否启用以及按钮展示名称，供前端决定是否展示钉钉登录入口
// @Tags         认证
// @Produce      json
// @Success      200  {object}  types.OIDCConfigResponse
// @Router       /auth/dingtalk/config [get]
func (h *AuthHandler) GetDingTalkConfig(c *gin.Context) {
	displayName := ""
	enabled := false
	if cfg := h.dingTalkAuthConfig(); cfg != nil {
		enabled = h.dingTalkLoginEnabled()
		displayName = strings.TrimSpace(cfg.DisplayName)
	}
	c.JSON(http.StatusOK, &types.OIDCConfigResponse{
		Success:             true,
		Enabled:             enabled,
		ProviderDisplayName: displayName,
	})
}

// dingTalkCallbackURL derives the absolute /auth/dingtalk/callback URL.
// An explicitly configured redirect_url wins (it must equal the URL
// registered in the DingTalk console); otherwise it falls back to
// frontend_base_url or the request's own origin, mirroring
// oidcCallbackURL.
func dingTalkCallbackURL(c *gin.Context, cfg *config.Config) string {
	if cfg != nil && cfg.DingTalkAuth != nil {
		if explicit := strings.TrimSpace(cfg.DingTalkAuth.RedirectURL); explicit != "" {
			return explicit
		}
	}
	if base := frontendBaseURLFor(cfg); base != "" {
		return base + "/api/v1/auth/dingtalk/callback"
	}
	scheme := "http"
	if c.Request.TLS != nil || strings.EqualFold(c.GetHeader("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	return scheme + "://" + c.Request.Host + "/api/v1/auth/dingtalk/callback"
}

// setDingTalkNonceCookie binds the signed state nonce to this browser so an
// attacker cannot replay their own authorization code into a victim's
// callback. SameSite=Lax still delivers the cookie on the top-level
// navigation back from login.dingtalk.com.
func setDingTalkNonceCookie(c *gin.Context, nonce string, maxAge int) {
	secure := c.Request.TLS != nil || strings.EqualFold(c.GetHeader("X-Forwarded-Proto"), "https")
	c.SetSameSite(http.SameSiteLaxMode)
	c.SetCookie(dingTalkNonceCookieName, nonce, maxAge, "/", "", secure, true)
}

// DingTalkStart godoc
// @Summary      发起钉钉登录（直接 302）
// @Description  校验钉钉登录已启用后，生成一次性签名 state 并写入 HttpOnly Cookie，
// @Description  随后 302 重定向到钉钉授权页。登录页仅需整页跳转到此端点即可发起登录。
// @Tags         认证
// @Success      302
// @Failure      403  {object}  errors.AppError  "钉钉登录未启用"
// @Router       /auth/dingtalk/start [get]
func (h *AuthHandler) DingTalkStart(c *gin.Context) {
	ctx := c.Request.Context()
	cfg := h.dingTalkAuthConfig()
	if !h.dingTalkLoginEnabled() {
		logger.Warn(ctx, "DingTalk login start rejected: not enabled")
		_ = c.Error(errors.NewForbiddenError("DingTalk login is disabled"))
		return
	}

	callbackURL := dingTalkCallbackURL(c, h.configInfo)

	nonceBytes := make([]byte, 24)
	if _, err := rand.Read(nonceBytes); err != nil {
		logger.Errorf(ctx, "Failed to generate dingtalk state nonce: %v", err)
		_ = c.Error(errors.NewInternalServerError("Failed to start DingTalk login").WithDetails(err.Error()))
		return
	}
	nonce := base64.RawURLEncoding.EncodeToString(nonceBytes)

	state, err := secutils.SignOIDCState(&secutils.OIDCStatePayload{
		Nonce:       nonce,
		RedirectURI: callbackURL,
	})
	if err != nil {
		logger.Errorf(ctx, "Failed to sign dingtalk state: %v", err)
		_ = c.Error(errors.NewInternalServerError("Failed to start DingTalk login").WithDetails(err.Error()))
		return
	}

	setDingTalkNonceCookie(c, nonce, dingTalkNonceCookieMaxAge)

	authURL := h.dingtalkProvider.BuildAuthorizationURL(cfg, callbackURL, state)
	logger.Infof(ctx, "Redirecting to DingTalk authorization (callback=%s)", callbackURL)
	c.Redirect(http.StatusFound, authURL)
}

// decodeDingTalkState validates the signed state and its cookie binding.
// The state's redirect_uri must equal the callback URL this request would
// have produced, so a state minted for another deployment cannot be
// replayed here.
func decodeDingTalkState(raw string, req *http.Request, expectedCallbackURL string) (*secutils.OIDCStatePayload, error) {
	payload, err := secutils.VerifyOIDCState(raw)
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(strings.TrimSpace(payload.RedirectURI), expectedCallbackURL) {
		return nil, stderrors.New("dingtalk state redirect_uri mismatch")
	}
	cookie, err := req.Cookie(dingTalkNonceCookieName)
	if err != nil || cookie == nil || strings.TrimSpace(cookie.Value) == "" {
		return nil, stderrors.New("dingtalk nonce cookie missing")
	}
	if cookie.Value != payload.Nonce {
		return nil, stderrors.New("dingtalk nonce mismatch")
	}
	return payload, nil
}

// dingTalkErrorKey maps a provider failure to a frontend-facing error key
// plus a human-readable description. Descriptions follow the design's
// login-UI interaction copy; raw DingTalk responses and credentials never
// appear here.
func dingTalkErrorKey(err error) (string, string) {
	var derr *service.DingTalkError
	if stderrors.As(err, &derr) {
		switch derr.Code {
		case "missing_email":
			return "dingtalk_no_email",
				"无法获取钉钉企业邮箱，请联系管理员在钉钉通讯录中补全企业邮箱后重试"
		case "corp_mismatch", "corp_check_failed":
			return "dingtalk_corp_mismatch",
				"当前钉钉账号不属于允许登录的企业"
		case "token_exchange_failed":
			return "dingtalk_code_invalid",
				"钉钉授权码无效或已过期，请重新发起登录"
		case "upstream_unreachable", "upstream_invalid":
			return "dingtalk_upstream",
				"无法获取钉钉用户信息，请稍后重试或联系管理员"
		}
	}
	return "dingtalk_login_failed", "钉钉登录失败，请联系管理员"
}

// DingTalkRedirectCallback godoc
// @Summary      钉钉登录回调
// @Description  接收钉钉授权回调：校验 state 与授权码，服务端换取身份并完成
// @Description  本地账号匹配/开户与 Token 签发，随后以 #oidc_result= 方式重定向回前端。
// @Tags         认证
// @Param        authCode  query string false "钉钉授权码"
// @Param        state     query string false "签名状态"
// @Param        error     query string false "钉钉错误码"
// @Success      302
// @Router       /auth/dingtalk/callback [get]
func (h *AuthHandler) DingTalkRedirectCallback(c *gin.Context) {
	ctx := c.Request.Context()
	frontendRedirectURI := frontendBaseURLFor(h.configInfo) + "/"

	redirectWithError := func(key, description string) {
		target := frontendRedirectURI + "#oidc_error=" + urlQueryEscape(key)
		if description != "" {
			target += "&oidc_error_description=" + urlQueryEscape(description)
		}
		c.Redirect(http.StatusFound, target)
	}

	if providerError := strings.TrimSpace(c.Query("error")); providerError != "" {
		// User denied the consent page (or DingTalk aborted the flow).
		key, description := "dingtalk_cancelled", "已取消钉钉授权，请重试"
		if providerError != "access_denied" {
			key = "dingtalk_error"
			description = "钉钉授权失败，请重试"
		}
		logger.Warnf(ctx, "DingTalk callback reported provider error: %s", secutils.SanitizeForLog(providerError))
		redirectWithError(key, description)
		return
	}

	callbackURL := dingTalkCallbackURL(c, h.configInfo)
	state := strings.TrimSpace(c.Query("state"))
	if _, err := decodeDingTalkState(state, c.Request, callbackURL); err != nil {
		logger.Warnf(ctx, "DingTalk state validation failed: %v", err)
		// One-time use: clear the binding cookie as soon as it is checked.
		setDingTalkNonceCookie(c, "", -1)
		redirectWithError("dingtalk_invalid_state", "登录状态校验失败，请重新发起钉钉登录")
		return
	}
	setDingTalkNonceCookie(c, "", -1)

	authCode := strings.TrimSpace(c.Query("authCode"))
	if authCode == "" {
		redirectWithError("missing_code", "钉钉回调缺少授权码")
		return
	}

	cfg := h.dingTalkAuthConfig()
	if !h.dingTalkLoginEnabled() {
		redirectWithError("dingtalk_disabled", "钉钉登录未启用")
		return
	}

	identity, err := h.dingtalkProvider.ResolveTrustedIdentity(ctx, cfg, authCode)
	if err != nil {
		key, description := dingTalkErrorKey(err)
		logger.Warnf(ctx, "DingTalk identity resolution failed: %v", err)
		redirectWithError(key, description)
		return
	}

	resp, err := h.userService.LoginWithDingTalk(ctx, identity, h.resolveDefaultTenantMode(ctx))
	if err != nil {
		logger.Errorf(ctx, "DingTalk login failed during local account handling: %v", err)
		redirectWithError("dingtalk_login_failed", "钉钉登录失败，请联系管理员")
		return
	}
	if !resp.Success {
		// The account exists but is disabled; login deliberately refused.
		redirectWithError("dingtalk_account_disabled", "账号已停用，请联系管理员")
		return
	}

	payload, err := encodeOIDCCallbackPayload(resp)
	if err != nil {
		logger.Errorf(ctx, "Failed to encode dingtalk callback payload: %v", err)
		redirectWithError("payload_encode_failed", "")
		return
	}

	logger.Infof(ctx, "DingTalk login succeeded for email %s (new_user=%v)",
		secutils.SanitizeForLog(identity.Email), resp.IsNewUser)
	c.Redirect(http.StatusFound, frontendRedirectURI+"#oidc_result="+urlQueryEscape(payload))
}
