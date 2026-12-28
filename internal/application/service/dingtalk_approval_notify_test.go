package service

import (
	"context"
	"time"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

// DingTalk 官方加签算法校验向量：
// secret="secret", timestamp=1710000000000 → 已知 HMAC-SHA256(base64) 输出应稳定。
func TestDingTalkSignDeterministic(t *testing.T) {
	a := dingTalkSign("secret", 1710000000000)
	b := dingTalkSign("secret", 1710000000000)
	require.Equal(t, a, b)
	require.NotEmpty(t, a)
}

func TestDingTalkNotifierDisabledWithoutWebhook(t *testing.T) {
	n := NewDingTalkApprovalNotifier(&config.Config{}, nil, nil)
	// nil settings → webhookConfig 返回空 → 直接跳过，不发请求
	req := &types.KBApprovalRequest{ID: "r1", TargetTitleSnapshot: "t", Operation: "create_file"}
	require.NotPanics(t, func() { n.NotifyApprovalEvent(context.Background(), DingTalkKindSubmitted, req, "op", "") })
}

func TestDingTalkNotifierPostsMarkdownWithSign(t *testing.T) {
	var gotPath string
	var gotQuery string
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = r.URL.RawQuery
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"errcode":0}`))
	}))
	defer srv.Close()

	settings := &settingsStubForDingTalk{webhook: srv.URL + "/robot", secret: "SEC"}
	n := NewDingTalkApprovalNotifier(&config.Config{FrontendBaseURL: "http://localhost:8080"}, settings, nil)

	req := &types.KBApprovalRequest{
		ID:                  "r1",
		TargetTitleSnapshot: "Sample.pdf",
		Operation:           types.ApprovalOpCreateFile,
		FolderPath:          "docs",
		ApplicantUserID:     "u1",
	}
	n.NotifyApprovalEvent(context.Background(), DingTalkKindRejected, req, "u1", "")

	require.Equal(t, "/robot", gotPath)
	require.Contains(t, gotQuery, "timestamp=")
	require.Contains(t, gotQuery, "sign=")
	markdown, _ := body["markdown"].(map[string]any)
	require.NotNil(t, markdown)
	text, _ := markdown["text"].(string)
	require.Contains(t, text, "审批驳回")
	require.Contains(t, text, "Sample.pdf")
	require.Contains(t, text, "http://localhost:8080/platform/approvals?tab=mine")
}

// settingsStubForDingTalk 提供 webhook 配置的桩实现（其余方法 panic 防误用）。
type dingTalkSettingsStub struct {
	interfaces.SystemSettingService
	robotCode          string
	openConversationID string
	webhook            string
	secret             string
}

func (s *dingTalkSettingsStub) GetString(_ context.Context, key string, _ string, _ string) string {
	switch key {
	case "dingtalk.notify.robot_code":
		return s.robotCode
	case "dingtalk.notify.open_conversation_id":
		return s.openConversationID
	case "dingtalk.notify.webhook_url":
		return s.webhook
	case "dingtalk.notify.webhook_secret":
		return s.secret
	}
	return ""
}

type settingsStubForDingTalk struct {
	interfaces.SystemSettingService
	webhook string
	secret  string
}

func (s *settingsStubForDingTalk) GetString(_ context.Context, key string, _ string, _ string) string {
	if key == "dingtalk.notify.webhook_url" {
		return s.webhook
	}
	if key == "dingtalk.notify.webhook_secret" {
		return s.secret
	}
	return ""
}

func TestDingTalkResolveStaffIDsSkipsUnknownUsers(t *testing.T) {
	users := map[string]*types.User{
		"u1": {ID: "u1", DingTalkStaffID: "staff-1"},
		"u2": {ID: "u2"}, // 无 staff id → 跳过
	}
	userSvc := &dingTalkUserStub{users: users}
	n := NewDingTalkApprovalNotifier(&config.Config{}, nil, userSvc)
	out := n.resolveStaffIDs(context.Background(), []string{"u1", "u2", "u3"})
	require.Equal(t, []string{"staff-1"}, out)
}

func TestDingTalkOToMessagePayload(t *testing.T) {
	var gotPath string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		if r.URL.Path == "/v1.0/oauth2/accessToken" {
			_ = json.NewEncoder(w).Encode(map[string]any{"accessToken": "tok", "expireIn": 7200})
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	userSvc := &dingTalkUserStub{users: map[string]*types.User{
		"u1": {ID: "u1", DingTalkStaffID: "staff-9"},
	}}
	n := NewDingTalkApprovalNotifier(&config.Config{DingTalkAuth: &config.DingTalkAuthConfig{
		AppKey:    "dingxc-test",
		AppSecret: "sec-test",
	}}, nil, userSvc)
	n.apiBaseURL = srv.URL
	n.now = func() time.Time { return time.Unix(1710000000, 0) }
	n.settings = &dingTalkSettingsStub{robotCode: "dingxc-test", openConversationID: ""}

	n.sendOToMessage(context.Background(), "staff-9", "标题", "正文", false, "")
	require.Equal(t, "/v1.0/robot/oToMessages/batchSend", gotPath)
	require.Equal(t, "dingxc-test", gotBody["robotCode"])
	userIds, _ := gotBody["userIds"].([]any)
	require.Len(t, userIds, 1)
	require.Equal(t, "staff-9", userIds[0])
	require.Equal(t, "sampleMarkdown", gotBody["msgKey"])
	var mp map[string]string
	require.NoError(t, json.Unmarshal([]byte(gotBody["msgParam"].(string)), &mp))
	require.Equal(t, "标题", mp["title"])
}

type dingTalkUserStub struct {
	interfaces.UserService
	users map[string]*types.User
}

func (s *dingTalkUserStub) GetUserByID(_ context.Context, id string) (*types.User, error) {
	if u, ok := s.users[id]; ok {
		return u, nil
	}
	return nil, nil
}

func (s *dingTalkUserStub) GetUsersByIDs(_ context.Context, ids []string) (map[string]*types.User, error) {
	out := map[string]*types.User{}
	for _, id := range ids {
		if u, ok := s.users[id]; ok {
			out[id] = u
		}
	}
	return out, nil
}
