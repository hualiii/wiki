package service

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// DingTalkApprovalNotifier pushes knowledge-approval events into a DingTalk
// group via a custom robot webhook (钉钉群自定义机器人). It is fully optional:
// with no webhook configured every call is a no-op. Sends are fire-and-forget
// — a DingTalk outage never delays or fails the approval workflow itself.
type DingTalkApprovalNotifier struct {
	cfg      *config.Config
	settings interfaces.SystemSettingService
	userSvc  interfaces.UserService
	http     *http.Client
	now      func() time.Time

	// 应用机器人通道：企业内部应用凭证 + 访问令牌缓存。
	tokenMu     sync.Mutex
	accessToken string
	tokenExpiry time.Time
	// apiBaseURL 可被测试覆盖（默认 dingTalkAPIBase）。
	apiBaseURL string
}

// NewDingTalkApprovalNotifier constructs the notifier. All collaborators are
// optional; a nil settings service (some test harnesses) disables sending.
func NewDingTalkApprovalNotifier(
	cfg *config.Config,
	settings interfaces.SystemSettingService,
	userSvc interfaces.UserService,
) *DingTalkApprovalNotifier {
	return &DingTalkApprovalNotifier{
		cfg:      cfg,
		settings: settings,
		userSvc:  userSvc,
		http:     &http.Client{Timeout: 10 * time.Second},
		now:      func() time.Time { return time.Now().UTC() },
	}
}

// Approval notification kinds (mapped to message headlines).
const (
	DingTalkKindSubmitted   = "submitted"
	DingTalkKindApproved    = "approved"
	DingTalkKindRejected    = "rejected"
	DingTalkKindApplied     = "applied"
	DingTalkKindFailed      = "failed"
	DingTalkKindConflicted  = "conflicted"
	DingTalkKindAutoAllowed = "auto_allowed" // applicant approved their own merged batch
	DingTalkKindOverdue     = "overdue"
)

// dingTalkHeadline maps each kind to the message headline.
var dingTalkHeadline = map[string]string{
	DingTalkKindSubmitted:   "新申请待审批",
	DingTalkKindApproved:    "审批通过",
	DingTalkKindRejected:    "审批驳回",
	DingTalkKindApplied:     "执行完成",
	DingTalkKindFailed:      "执行失败",
	DingTalkKindConflicted:  "版本冲突",
	DingTalkKindAutoAllowed: "自动通过",
	DingTalkKindOverdue:     "超时提醒",
}

// dingTalkTone picks the marker emoji per kind so group members can triage
// at a glance.
func dingTalkTone(kind string) string {
	switch kind {
	case DingTalkKindSubmitted, DingTalkKindOverdue:
		return "🔔"
	case DingTalkKindApproved, DingTalkKindApplied, DingTalkKindAutoAllowed:
		return "✅"
	case DingTalkKindRejected, DingTalkKindFailed, DingTalkKindConflicted:
		return "❌"
	}
	return "🔔"
}

// dingTalkLinkKind picks the approval-center tab for the deep link.
func dingTalkLinkKind(kind string) string {
	switch kind {
	case DingTalkKindSubmitted, DingTalkKindOverdue:
		return "pending"
	case DingTalkKindApproved, DingTalkKindRejected, DingTalkKindApplied,
		DingTalkKindFailed, DingTalkKindConflicted, DingTalkKindAutoAllowed:
		return "mine"
	}
	return "pending"
}

// NotifyApprovalEvent sends one event to the configured robot(s). Safe to
// call from anywhere; blocks at most a couple of HTTP round trips (callers
// typically wrap in a goroutine).
//
//   - webhook 通道：配置了自定义机器人 Webhook 时推送到群。
//   - 应用机器人通道：使用应用凭证（config dingtalk_auth）时：
//     submitted/overdue 私聊 recipientIDs（审批人），decisions 私聊申请人；
//     配置了 open_conversation_id 时同时推送群聊。
func (n *DingTalkApprovalNotifier) NotifyApprovalEvent(ctx context.Context, kind string, req *types.KBApprovalRequest, operator, comment string, recipientIDs ...string) {
	if n == nil || req == nil {
		return
	}
	withButton := kind == DingTalkKindSubmitted || kind == DingTalkKindOverdue
	link := n.deepLink(kind)
	message := n.buildMessage(ctx, kind, req, operator, comment, !withButton)
	if message == "" {
		return
	}
	title := dingTalkTone(kind) + " " + headlineFor(kind)

	// 通道一：自定义机器人 webhook。待审批事件用 actionCard（带「去处理」按钮）。
	if webhook, secret := n.webhookConfig(); webhook != "" {
		postURL := webhook
		if secret != "" {
			ts := n.now().UnixMilli()
			sign := dingTalkSign(secret, ts)
			sep := "&"
			if !strings.Contains(webhook, "?") {
				sep = "?"
			}
			postURL = webhook + sep + fmt.Sprintf("timestamp=%d&sign=%s", ts, url.QueryEscape(sign))
		}
		if withButton {
			n.postActionCard(ctx, postURL, title, message, "去处理", link)
		} else {
			n.postRobot(ctx, postURL, title, message)
		}
	}

	// 通道二：企业内部应用机器人（应用凭证）。
	if n.appCredentialsPresent() {
		// 提交/超时私聊审批人（recipients 由调用方传入）；决策类事件私聊申请人。
		recipients := n.resolveStaffIDs(ctx, recipientIDs)
		if kind != DingTalkKindSubmitted && kind != DingTalkKindOverdue {
			recipients = n.resolveStaffIDs(ctx, []string{req.ApplicantUserID})
		}
		for _, staffID := range recipients {
			n.sendOToMessage(ctx, staffID, title, message, withButton, link)
		}
		if cid := n.openConversationID(); cid != "" {
			n.sendGroupMessage(ctx, cid, title, message, withButton, link)
		}
	}
}

// postActionCard POSTs an action-card message to a custom-robot webhook,
// rendering with a clickable "去处理" button instead of a plain markdown body.
func (n *DingTalkApprovalNotifier) postActionCard(ctx context.Context, postURL, title, message, btnTitle, btnURL string) {
	payload, err := json.Marshal(map[string]any{
		"msgtype": "actionCard",
		"actionCard": map[string]string{
			"title":       title,
			"text":        message,
			"singleTitle": btnTitle,
			"singleURL":   dingTalkExternalLink(btnURL),
		},
	})
	if err != nil {
		logger.Warnf(ctx, "[DingTalkNotify] marshal actionCard: %v", err)
		return
	}
	resp, err := n.http.Post(postURL, "application/json", strings.NewReader(string(payload)))
	if err != nil {
		logger.Warnf(ctx, "[DingTalkNotify] actionCard send failed: %v", err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		logger.Warnf(ctx, "[DingTalkNotify] actionCard got HTTP %d", resp.StatusCode)
	}
}

// buildMsgParam returns (msgKey, msgParam) for the oTo/group robot API.
// withButton selects the actionCard template (button) vs markdown.
func (n *DingTalkApprovalNotifier) buildMsgParam(title, message string, withButton bool, buttonURL string) (string, string) {
	if withButton {
		param, _ := json.Marshal(map[string]string{
			"title":       title,
			"text":        message,
			"singleTitle": "去处理",
			"singleURL":   dingTalkExternalLink(buttonURL),
		})
		return "sampleActionCard", string(param)
	}
	param, _ := json.Marshal(map[string]string{"title": title, "text": message})
	return "sampleMarkdown", string(param)
}

// postRobot POSTs one markdown message to a custom-robot webhook.
func (n *DingTalkApprovalNotifier) postRobot(ctx context.Context, postURL, title, message string) {
	payload, err := json.Marshal(map[string]any{
		"msgtype": "markdown",
		"markdown": map[string]string{
			"title": title,
			"text":  message,
		},
	})
	if err != nil {
		logger.Warnf(ctx, "[DingTalkNotify] marshal payload: %v", err)
		return
	}
	resp, err := n.http.Post(postURL, "application/json", strings.NewReader(string(payload)))
	if err != nil {
		logger.Warnf(ctx, "[DingTalkNotify] send failed: %v", err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		logger.Warnf(ctx, "[DingTalkNotify] send got HTTP %d", resp.StatusCode)
	}
}

// webhookConfig reads the runtime-tunable webhook settings.
func (n *DingTalkApprovalNotifier) webhookConfig() (webhook, secret string) {
	if n == nil || n.settings == nil {
		return "", ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	webhook = strings.TrimSpace(n.settings.GetString(ctx, "dingtalk.notify.webhook_url", "DINGTALK_NOTIFY_WEBHOOK_URL", ""))
	if webhook == "" {
		return "", ""
	}
	secret = strings.TrimSpace(n.settings.GetString(ctx, "dingtalk.notify.webhook_secret", "DINGTALK_NOTIFY_WEBHOOK_SECRET", ""))
	return webhook, secret
}

// buildMessage renders the markdown body. Empty when there is nothing to say.
func (n *DingTalkApprovalNotifier) buildMessage(ctx context.Context, kind string, req *types.KBApprovalRequest, operator, comment string, withLink bool) string {
	head := headlineFor(kind)
	if head == "" {
		return ""
	}
	var b strings.Builder
	b.WriteString(fmt.Sprintf("### %s%s\n\n", dingTalkTone(kind), head))
	b.WriteString(fmt.Sprintf("- **标题**：%s\n", req.TargetTitleSnapshot))
	if kb, err := n.kbName(ctx, req.KnowledgeBaseID); err == nil && kb != "" {
		b.WriteString(fmt.Sprintf("- **知识库**：%s\n", kb))
	}
	opLabel := operationLabel(req.Operation)
	if opLabel != "" {
		b.WriteString(fmt.Sprintf("- **操作**：%s\n", opLabel))
	}
	if req.FolderPath != "" {
		b.WriteString(fmt.Sprintf("- **目录**：%s\n", req.FolderPath))
	}
	if operator != "" {
		role := "申请人"
		if kind == DingTalkKindApproved || kind == DingTalkKindRejected || kind == DingTalkKindAutoAllowed {
			role = "审批人"
		}
		if name := n.userName(ctx, operator); name != "" {
			operator = name
		}
		b.WriteString(fmt.Sprintf("- **%s**：%s\n", role, operator))
	}
	if comment != "" {
		b.WriteString(fmt.Sprintf("- **意见**：%s\n", comment))
	}
	if withLink {
		if link := n.deepLink(kind); link != "" {
			b.WriteString(fmt.Sprintf("\n[点击处理](%s)\n", link))
		}
	}
	return b.String()
}

// headlineFor returns the headline for kind ("" for unknown kinds).
func headlineFor(kind string) string { return dingTalkHeadline[kind] }

// operationLabel renders the operation constant for humans.
func operationLabel(op string) string {
	labels := map[string]string{
		types.ApprovalOpCreateFile:      "新增文件",
		types.ApprovalOpCreateFolder:    "文件夹上传",
		types.ApprovalOpCreateURL:       "新增 URL",
		types.ApprovalOpCreateManual:    "新增手工文档",
		types.ApprovalOpCreatePassage:   "新增文本片段",
		types.ApprovalOpUpdateInfo:      "编辑文档信息",
		types.ApprovalOpUpdateManual:    "编辑文档正文",
		types.ApprovalOpUpdateImageInfo: "图片信息修正",
		types.ApprovalOpReplaceSource:   "替换源文件",
		types.ApprovalOpDelete:          "删除",
		types.ApprovalOpMoveFolder:      "移动文件夹",
		types.ApprovalOpRenameFolder:    "文件夹重命名",
		types.ApprovalOpMoveKB:          "跨库移动",
		types.ApprovalOpMetadata:        "标签/元数据",
		types.ApprovalOpChunkEdit:       "分块编辑",
		types.ApprovalOpChunkRevert:     "分块回滚",
		types.ApprovalOpFAQCreate:       "新增 FAQ",
		types.ApprovalOpFAQUpdate:       "更新 FAQ",
		types.ApprovalOpFAQDelete:       "删除 FAQ",
		types.ApprovalOpFAQTagBatch:     "FAQ 标签变更",
		types.ApprovalOpFAQImport:       "FAQ 导入",
		types.ApprovalOpWikiCreate:      "新增页面",
		types.ApprovalOpWikiUpdate:      "编辑页面",
		types.ApprovalOpWikiDelete:      "删除页面",
	}
	return labels[op]
}

// kbName resolves the KB display name; best-effort ("" when unresolvable).
func (n *DingTalkApprovalNotifier) kbName(ctx context.Context, kbID string) (string, error) {
	// The notifier deliberately avoids a KnowledgeBaseService dependency to
	// stay leaf-weight; the title snapshot already carries most context, so
	// the KB name is resolved by the caller when cheap. Kept as a hook.
	return "", nil
}

// userName resolves a display name; best-effort.
func (n *DingTalkApprovalNotifier) userName(ctx context.Context, userID string) string {
	if n.userSvc == nil || userID == "" {
		return ""
	}
	if u, err := n.userSvc.GetUserByID(ctx, userID); err == nil && u != nil && u.Username != "" {
		return u.Username
	}
	return ""
}

// dingTalkExternalLink wraps a regular URL in the dingtalk:// scheme so
// clicking the button opens the URL in the system default browser instead
// of DingTalk's built-in webview.
func dingTalkExternalLink(rawURL string) string {
	if rawURL == "" {
		return ""
	}
	return "dingtalk://dingtalkclient/page/link?url=" + url.QueryEscape(rawURL)
}

// deepLink composes the SPA link to the relevant approval-center tab.
func (n *DingTalkApprovalNotifier) deepLink(kind string) string {
	base := ""
	if n.cfg != nil {
		base = strings.TrimRight(n.cfg.FrontendBaseURL, "/")
	}
	if base == "" {
		base = strings.TrimRight(os.Getenv("FRONTEND_BASE_URL"), "/")
	}
	if base == "" {
		return ""
	}
	return base + "/platform/approvals?tab=" + dingTalkLinkKind(kind)
}

// dingTalkSign implements the custom-robot 加签 scheme:
// string-to-sign = "{timestamp}\n{secret}", HMAC-SHA256, base64.
func dingTalkSign(secret string, timestampMilli int64) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(fmt.Sprintf("%d\n%s", timestampMilli, secret)))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

// ---- 应用机器人通道（企业内部应用凭证） -------------------------------------

const dingTalkAPIBase = "https://api.dingtalk.com"

func (n *DingTalkApprovalNotifier) apiBase() string {
	if n != nil && n.apiBaseURL != "" {
		return n.apiBaseURL
	}
	return dingTalkAPIBase
}

// appCredentialsPresent reports whether the enterprise app credentials needed
// for the robot channel are configured.
func (n *DingTalkApprovalNotifier) appCredentialsPresent() bool {
	return n != nil && n.cfg != nil && n.cfg.DingTalkAuth != nil &&
		strings.TrimSpace(n.cfg.DingTalkAuth.AppKey) != "" &&
		strings.TrimSpace(n.cfg.DingTalkAuth.AppSecret) != ""
}

// resolveStaffIDs maps WeKnora user IDs to DingTalk enterprise userids,
// skipping users without a persisted id.
func (n *DingTalkApprovalNotifier) resolveStaffIDs(ctx context.Context, userIDs []string) []string {
	if n == nil || n.userSvc == nil || len(userIDs) == 0 {
		return nil
	}
	var missing []string
	for _, id := range userIDs {
		if id != "" {
			missing = append(missing, id)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	users, err := n.userSvc.GetUsersByIDs(ctx, missing)
	if err != nil || users == nil {
		return nil
	}
	out := make([]string, 0, len(missing))
	for _, id := range missing {
		if u, ok := users[id]; ok && u != nil && u.DingTalkStaffID != "" {
			out = append(out, u.DingTalkStaffID)
		}
	}
	return out
}

// robotCode returns the robot code: the configured override or the app key
// (for enterprise internal app robots both are the same value).
func (n *DingTalkApprovalNotifier) robotCode(ctx context.Context) string {
	if n.settings != nil {
		if v := strings.TrimSpace(n.settings.GetString(ctx, "dingtalk.notify.robot_code", "DINGTALK_NOTIFY_ROBOT_CODE", "")); v != "" {
			return v
		}
	}
	if n.cfg != nil && n.cfg.DingTalkAuth != nil {
		return strings.TrimSpace(n.cfg.DingTalkAuth.AppKey)
	}
	return ""
}

// openConversationID reads the optional group chat id.
func (n *DingTalkApprovalNotifier) openConversationID() string {
	if n.settings == nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return strings.TrimSpace(n.settings.GetString(ctx, "dingtalk.notify.open_conversation_id", "DINGTALK_NOTIFY_OPEN_CONVERSATION_ID", ""))
}

// appAccessToken mints and caches the enterprise access token.
func (n *DingTalkApprovalNotifier) appAccessToken(ctx context.Context) (string, error) {
	n.tokenMu.Lock()
	defer n.tokenMu.Unlock()
	if n.accessToken != "" && n.now().Before(n.tokenExpiry) {
		return n.accessToken, nil
	}
	if !n.appCredentialsPresent() {
		return "", fmt.Errorf("dingtalk app credentials not configured")
	}
	body, _ := json.Marshal(map[string]string{
		"appKey":    n.cfg.DingTalkAuth.AppKey,
		"appSecret": n.cfg.DingTalkAuth.AppSecret,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		n.apiBase()+"/v1.0/oauth2/accessToken", strings.NewReader(string(body)))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := n.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var out struct {
		AccessToken string `json:"accessToken"`
		ExpireIn    int64  `json:"expireIn"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", err
	}
	if out.AccessToken == "" {
		return "", fmt.Errorf("dingtalk accessToken response empty")
	}
	n.accessToken = out.AccessToken
	n.tokenExpiry = n.now().Add(time.Duration(out.ExpireIn-60) * time.Second)
	return n.accessToken, nil
}

// sendOToMessage pushes one 1:1 robot message to a DingTalk user.
func (n *DingTalkApprovalNotifier) sendOToMessage(ctx context.Context, staffID, title, message string, withButton bool, buttonURL string) {
	if staffID == "" {
		return
	}
	token, err := n.appAccessToken(ctx)
	if err != nil {
		logger.Warnf(ctx, "[DingTalkNotify] app token: %v", err)
		return
	}
	robotCode := n.robotCode(ctx)
	msgKey, msgParam := n.buildMsgParam(title, message, withButton, buttonURL)
	body, _ := json.Marshal(map[string]any{
		"robotCode": robotCode,
		"userIds":   []string{staffID},
		"msgKey":    msgKey,
		"msgParam":  msgParam,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		n.apiBase()+"/v1.0/robot/oToMessages/batchSend", strings.NewReader(string(body)))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-acs-dingtalk-access-token", token)
	resp, err := n.http.Do(req)
	if err != nil {
		logger.Warnf(ctx, "[DingTalkNotify] oTo send failed: %v", err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		logger.Warnf(ctx, "[DingTalkNotify] oTo send got HTTP %d", resp.StatusCode)
	}
}

// sendGroupMessage pushes one robot message to the configured group chat.
func (n *DingTalkApprovalNotifier) sendGroupMessage(ctx context.Context, conversationID, title, message string, withButton bool, buttonURL string) {
	token, err := n.appAccessToken(ctx)
	if err != nil {
		logger.Warnf(ctx, "[DingTalkNotify] app token: %v", err)
		return
	}
	robotCode := n.robotCode(ctx)
	msgKey, msgParam := n.buildMsgParam(title, message, withButton, buttonURL)
	body, _ := json.Marshal(map[string]any{
		"robotCode":          robotCode,
		"openConversationId": conversationID,
		"msgKey":             msgKey,
		"msgParam":           msgParam,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		n.apiBase()+"/v1.0/robot/groupMessages/send", strings.NewReader(string(body)))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-acs-dingtalk-access-token", token)
	resp, err := n.http.Do(req)
	if err != nil {
		logger.Warnf(ctx, "[DingTalkNotify] group send failed: %v", err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		logger.Warnf(ctx, "[DingTalkNotify] group send got HTTP %d", resp.StatusCode)
	}
}
