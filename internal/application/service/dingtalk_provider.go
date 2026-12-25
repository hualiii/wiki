package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
)

// DingTalk endpoints for the enterprise internal app (企业内部应用) login
// flow. They are compiled-in constants rather than operator-configurable
// settings on purpose: the callback handler must never be coaxed into
// sending the app secret or the auth code to an arbitrary host (SSRF), and
// the API surface must track DingTalk's current official documentation.
// Verified against open.dingtalk.com:
//   - authorization page: https://login.dingtalk.com/oauth2/auth
//     (callback carries authCode + state)
//   - user token:        POST https://api.dingtalk.com/v1.0/oauth2/userAccessToken
//   - user profile:      GET  https://api.dingtalk.com/v1.0/contact/users/me
//     (header x-acs-dingtalk-access-token)
//   - corp token:        POST https://api.dingtalk.com/v1.0/oauth2/accessToken
//   - unionId → userid:  POST https://oapi.dingtalk.com/topapi/user/getbyunionid
//   - user detail:       POST https://oapi.dingtalk.com/topapi/v2/user/get
const (
	dingTalkAuthorizeURL   = "https://login.dingtalk.com/oauth2/auth"
	dingTalkUserTokenURL   = "https://api.dingtalk.com/v1.0/oauth2/userAccessToken"
	dingTalkUsersMeURL     = "https://api.dingtalk.com/v1.0/contact/users/me"
	dingTalkCorpTokenURL   = "https://api.dingtalk.com/v1.0/oauth2/accessToken"
	dingTalkUserByUnionURL = "https://oapi.dingtalk.com/topapi/user/getbyunionid"
	dingTalkUserDetailURL  = "https://oapi.dingtalk.com/topapi/v2/user/get"
)

// dingTalkEndpoints groups the outbound API URLs so tests can point the
// provider at a local httptest server without exposing the override to
// operators.
type dingTalkEndpoints struct {
	authorizeURL   string
	userTokenURL   string
	usersMeURL     string
	corpTokenURL   string
	userByUnionURL string
	userDetailURL  string
}

func defaultDingTalkEndpoints() dingTalkEndpoints {
	return dingTalkEndpoints{
		authorizeURL:   dingTalkAuthorizeURL,
		userTokenURL:   dingTalkUserTokenURL,
		usersMeURL:     dingTalkUsersMeURL,
		corpTokenURL:   dingTalkCorpTokenURL,
		userByUnionURL: dingTalkUserByUnionURL,
		userDetailURL:  dingTalkUserDetailURL,
	}
}

// DingTalkUserToken models the userAccessToken exchange response.
type DingTalkUserToken struct {
	AccessToken  string `json:"accessToken"`
	RefreshToken string `json:"refreshToken"`
	ExpireIn     int64  `json:"expireIn"`
}

// DingTalkUserMe models the subset of GET /v1.0/contact/users/me that the
// login flow consumes. email is optional on this endpoint — the trusted
// enterprise email is resolved from the corp directory instead.
type DingTalkUserMe struct {
	Nick      string `json:"nick"`
	AvatarURL string `json:"avatarUrl"`
	Mobile    string `json:"mobile"`
	OpenID    string `json:"openId"`
	UnionID   string `json:"unionId"`
	Email     string `json:"email"`
	StateCode string `json:"stateCode"`
}

// dingTalkCorpUserDetail models the subset of the corp-directory record
// (topapi/v2/user/get result payload) the login flow consumes. org_email is
// the managed enterprise email; email is the personal mailbox field.
type dingTalkCorpUserDetail struct {
	Userid   string `json:"userid"`
	Name     string `json:"name"`
	Email    string `json:"email"`
	OrgEmail string `json:"org_email"`
	Avatar   string `json:"avatar"`
}

// dingTalkUserIDEnvelope models topapi/user/getbyunionid: unionId →
// enterprise-internal userid.
type dingTalkUserIDEnvelope struct {
	ErrCode int    `json:"errcode"`
	ErrMsg  string `json:"errmsg"`
	Result  struct {
		Userid string `json:"userid"`
	} `json:"result"`
}

// dingTalkUserDetailEnvelope models topapi/v2/user/get (userid → detail).
type dingTalkUserDetailEnvelope struct {
	ErrCode int                    `json:"errcode"`
	ErrMsg  string                 `json:"errmsg"`
	Result  dingTalkCorpUserDetail `json:"result"`
}

// dingTalkCorpToken is the internal-app enterprise access token response.
type dingTalkCorpToken struct {
	AccessToken string `json:"accessToken"`
	ExpireIn    int64  `json:"expireIn"`
}

// DingTalkIdentityProvider performs the server-side DingTalk identity
// chain: authCode → user token → users/me → corp directory lookup. It is
// deliberately the ONLY DingTalk-aware component; the resulting trusted
// identity is handed to UserService.LoginWithDingTalk, which reuses the
// shared local-account match/provision/token logic. It holds no state and
// carries no secrets of its own — credentials come from cfg per call.
type DingTalkIdentityProvider struct {
	endpoints dingTalkEndpoints
}

// NewDingTalkIdentityProvider returns a provider pointed at DingTalk's
// production endpoints.
func NewDingTalkIdentityProvider() *DingTalkIdentityProvider {
	return &DingTalkIdentityProvider{endpoints: defaultDingTalkEndpoints()}
}

// BuildAuthorizationURL composes the DingTalk consent page URL. scope is
// openid: the corp binding is enforced server-side via the directory
// lookup, not by an extra user-consent scope.
func (p *DingTalkIdentityProvider) BuildAuthorizationURL(
	cfg *config.DingTalkAuthConfig, callbackURL, state string,
) string {
	query := url.Values{}
	query.Set("redirect_uri", callbackURL)
	query.Set("response_type", "code")
	query.Set("client_id", strings.TrimSpace(cfg.AppKey))
	query.Set("scope", "openid")
	query.Set("state", state)
	query.Set("prompt", "consent")
	return p.endpoints.authorizeURL + "?" + query.Encode()
}

// DingTalkError is a classified DingTalk login failure. Code is a stable
// machine-readable key the HTTP layer maps to a user-facing message;
// Detail stays server-side (log) only and never carries credentials.
type DingTalkError struct {
	Code   string
	Detail string
}

func (e *DingTalkError) Error() string { return e.Code + ": " + e.Detail }

func newDingTalkError(code, detail string) *DingTalkError {
	return &DingTalkError{Code: code, Detail: detail}
}

// ResolveTrustedIdentity runs the full identity chain and returns a
// trusted DingTalk identity (Subject = unionId, Username = nick/display
// name, Email = controlled enterprise email). Every hop is a server-side
// call: the auth code, the user access token and the app secret never
// reach the browser. Errors are *DingTalkError with stable codes the
// callback handler can log and translate into generic frontend messages.
func (p *DingTalkIdentityProvider) ResolveTrustedIdentity(
	ctx context.Context, cfg *config.DingTalkAuthConfig, authCode string,
) (*types.OIDCUserInfo, error) {
	userToken, err := p.exchangeAuthCode(ctx, cfg, authCode)
	if err != nil {
		return nil, err
	}

	me, err := p.fetchUsersMe(ctx, userToken.AccessToken)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(me.UnionID) == "" {
		return nil, newDingTalkError("corp_check_failed",
			"DingTalk users/me response missing unionId")
	}

	corpUser, err := p.lookupCorpUser(ctx, cfg, me.UnionID)
	if err != nil {
		return nil, err
	}

	email := firstNonEmptyTrimmed(corpUser.OrgEmail, corpUser.Email, me.Email)
	if email == "" {
		// No persistent third-party subject mapping exists in WeKnora, so
		// matching/provisioning relies on the controlled enterprise email
		// (design §4.2). A synthetic address would silently break email
		// notifications, so the login is rejected instead.
		return nil, newDingTalkError("missing_email",
			"no enterprise email on DingTalk directory record for unionId")
	}

	displayName := firstNonEmptyTrimmed(me.Nick, corpUser.Name)
	return &types.OIDCUserInfo{
		Subject:  strings.TrimSpace(me.UnionID),
		Username: displayName,
		Email:    email,
		Claims: map[string]interface{}{
			"provider":  "dingtalk",
			"open_id":   strings.TrimSpace(me.OpenID),
			"corp_user": strings.TrimSpace(corpUser.Userid),
			"avatar":    firstNonEmptyTrimmed(me.AvatarURL, corpUser.Avatar),
		},
	}, nil
}

// exchangeAuthCode swaps the one-time authorization code for the user's
// access token. DingTalk expects a JSON body (unlike standard OAuth2 form
// encoding) — a key protocol divergence that keeps the dedicated provider
// necessary.
func (p *DingTalkIdentityProvider) exchangeAuthCode(
	ctx context.Context, cfg *config.DingTalkAuthConfig, authCode string,
) (*DingTalkUserToken, error) {
	payload := map[string]string{
		"clientId":     strings.TrimSpace(cfg.AppKey),
		"clientSecret": strings.TrimSpace(cfg.AppSecret),
		"code":         authCode,
		"grantType":    "authorization_code",
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal dingtalk token request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoints.userTokenURL, strings.NewReader(string(body)))
	if err != nil {
		return nil, fmt.Errorf("create dingtalk token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	token := &DingTalkUserToken{}
	if err := p.doJSON(ctx, "token exchange", req, token); err != nil {
		return nil, err
	}
	if strings.TrimSpace(token.AccessToken) == "" {
		return nil, newDingTalkError("token_exchange_failed",
			"dingtalk token response missing accessToken")
	}
	return token, nil
}

// fetchUsersMe loads the authorized user's self profile with the user
// access token.
func (p *DingTalkIdentityProvider) fetchUsersMe(
	ctx context.Context, userAccessToken string,
) (*DingTalkUserMe, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.endpoints.usersMeURL, nil)
	if err != nil {
		return nil, fmt.Errorf("create dingtalk users/me request: %w", err)
	}
	req.Header.Set("x-acs-dingtalk-access-token", userAccessToken)
	req.Header.Set("Accept", "application/json")

	me := &DingTalkUserMe{}
	if err := p.doJSON(ctx, "userinfo", req, me); err != nil {
		return nil, err
	}
	return me, nil
}

// lookupCorpUser resolves the unionId inside the app's own enterprise via
// the corp directory, in two steps (both documented DingTalk endpoints):
//
//  1. topapi/user/getbyunionid: unionId → the enterprise-internal userid.
//     A unionId that does not resolve here belongs to a different
//     enterprise and must be rejected.
//  2. topapi/v2/user/get (body {"userid":...}): the full directory record,
//     including the managed org email.
//
// This is the authoritative enterprise check for an internal app: the corp
// access token is minted from the app credentials, so the corp token only
// ever sees the app's own enterprise.
func (p *DingTalkIdentityProvider) lookupCorpUser(
	ctx context.Context, cfg *config.DingTalkAuthConfig, unionID string,
) (*dingTalkCorpUserDetail, error) {
	corpToken, err := p.fetchCorpToken(ctx, cfg)
	if err != nil {
		return nil, err
	}

	corpUserID, err := p.resolveCorpUserID(ctx, corpToken.AccessToken, unionID)
	if err != nil {
		return nil, err
	}
	return p.fetchCorpUserDetail(ctx, corpToken.AccessToken, corpUserID)
}

// resolveCorpUserID maps a unionId to the enterprise-internal userid.
func (p *DingTalkIdentityProvider) resolveCorpUserID(
	ctx context.Context, corpAccessToken, unionID string,
) (string, error) {
	endpoint := p.endpoints.userByUnionURL + "?access_token=" + url.QueryEscape(corpAccessToken)
	body, err := json.Marshal(map[string]string{"unionid": unionID})
	if err != nil {
		return "", fmt.Errorf("marshal dingtalk getbyunionid request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(string(body)))
	if err != nil {
		return "", fmt.Errorf("create dingtalk getbyunionid request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	envelope := &dingTalkUserIDEnvelope{}
	if err := p.doJSON(ctx, "getbyunionid", req, envelope); err != nil {
		return "", err
	}
	// topapi reports "user not in this corp" (and every other failure) as a
	// nonzero errcode rather than an HTTP error status.
	if envelope.ErrCode != 0 {
		return "", newDingTalkError("corp_mismatch", fmt.Sprintf(
			"unionId did not resolve inside the enterprise: errcode=%d errmsg=%s",
			envelope.ErrCode, envelope.ErrMsg))
	}
	if strings.TrimSpace(envelope.Result.Userid) == "" {
		return "", newDingTalkError("corp_check_failed",
			"getbyunionid returned an empty userid")
	}
	return envelope.Result.Userid, nil
}

// fetchCorpUserDetail loads the directory record for an enterprise userid.
func (p *DingTalkIdentityProvider) fetchCorpUserDetail(
	ctx context.Context, corpAccessToken, corpUserID string,
) (*dingTalkCorpUserDetail, error) {
	endpoint := p.endpoints.userDetailURL + "?access_token=" + url.QueryEscape(corpAccessToken)
	body, err := json.Marshal(map[string]string{"userid": corpUserID})
	if err != nil {
		return nil, fmt.Errorf("marshal dingtalk user detail request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(string(body)))
	if err != nil {
		return nil, fmt.Errorf("create dingtalk user detail request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	envelope := &dingTalkUserDetailEnvelope{}
	if err := p.doJSON(ctx, "user detail", req, envelope); err != nil {
		return nil, err
	}
	if envelope.ErrCode != 0 {
		return nil, newDingTalkError("corp_check_failed", fmt.Sprintf(
			"enterprise user detail lookup failed: errcode=%d errmsg=%s",
			envelope.ErrCode, envelope.ErrMsg))
	}
	return &envelope.Result, nil
}

// fetchCorpToken mints the internal-app enterprise access token from the
// app credentials.
func (p *DingTalkIdentityProvider) fetchCorpToken(
	ctx context.Context, cfg *config.DingTalkAuthConfig,
) (*dingTalkCorpToken, error) {
	payload := map[string]string{
		"appKey":    strings.TrimSpace(cfg.AppKey),
		"appSecret": strings.TrimSpace(cfg.AppSecret),
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal dingtalk corp token request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoints.corpTokenURL, strings.NewReader(string(body)))
	if err != nil {
		return nil, fmt.Errorf("create dingtalk corp token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	token := &dingTalkCorpToken{}
	if err := p.doJSON(ctx, "corp token", req, token); err != nil {
		return nil, err
	}
	if strings.TrimSpace(token.AccessToken) == "" {
		return nil, newDingTalkError("corp_token_failed",
			"dingtalk corp token response missing accessToken")
	}
	return token, nil
}

// doJSON performs the request through the SSRF-safe client, decodes the
// JSON body into out, and normalises failures into *DingTalkError. Raw
// response bodies and credentials are never logged.
func (p *DingTalkIdentityProvider) doJSON(
	ctx context.Context, label string, req *http.Request, out interface{},
) error {
	resp, err := newOIDCHTTPClient().Do(req)
	if err != nil {
		return newDingTalkError("upstream_unreachable", label+": request failed")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 2048))
		logger.Warnf(ctx, "dingtalk %s failed: status=%d", label, resp.StatusCode)
		return newDingTalkError("upstream_unreachable", label+": unexpected status")
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out); err != nil {
		logger.Warnf(ctx, "dingtalk %s returned undecodable payload", label)
		return newDingTalkError("upstream_invalid", label+": invalid response")
	}
	return nil
}

// DingTalkLoginEnabled reports whether the DingTalk surface is usable with
// the current config.
func DingTalkLoginEnabled(cfg *config.DingTalkAuthConfig) bool {
	return cfg.IsEnabled() &&
		strings.TrimSpace(cfg.AppKey) != "" &&
		strings.TrimSpace(cfg.AppSecret) != ""
}

func firstNonEmptyTrimmed(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
