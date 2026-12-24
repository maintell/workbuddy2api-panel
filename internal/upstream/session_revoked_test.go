// session_revoked_test.go 钉住 401 会话吊销的分类口径（2026-12-24 uat-ubuntu 实案）。
//
// 现场：7 个 CN 账号的会话在同一分钟被上游吊销，chat / billing 全部返回 APISIX
// HTML 401；真实原因只在 WWW-Authenticate 头：
//
//	www-authenticate: Bearer realm="copilot", error="invalid_token",
//	                  error_description="Session has been revoked, please login again"
//
// 只看 body 会落 ErrClient → 全池请求轮转 3 号后恒 503、面板仍显示健康。
package upstream

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

const apisixRevokedBody = `<html>
<head><title>401 Authorization Required</title></head>
<body>
<center><h1>401 Authorization Required</h1></center>
<hr><center>openresty</center>
<p><em>Powered by <a href="https://apisix.apache.org/">APISIX</a>.</em></p></body>
</html>`

func revokedHeader() http.Header {
	h := http.Header{"Content-Type": []string{"text/html; charset=utf-8"}}
	h.Set("WWW-Authenticate", `Bearer realm="copilot", error="invalid_token", error_description="Session has been revoked, please login again"`)
	return h
}

func TestClassifyResponseSessionRevoked(t *testing.T) {
	cases := []struct {
		name   string
		status int
		header http.Header
		body   string
		want   ErrKind
	}{
		{"401 + WWW-Authenticate 会话吊销（APISIX HTML 体）", 401, revokedHeader(), apisixRevokedBody, ErrSessionDead},
		{"401 网关 HTML 页（无响应头，仍按登录态失效）", 401, nil, apisixRevokedBody, ErrSessionDead},
		{"401 普通 JSON 业务错不误判", 401, nil, `{"code":9999,"msg":"bad token"}`, ErrClient},
		{"401 body 带 Session has been revoked → 命中判据", 401, nil, `{"error":"invalid_token","error_description":"Session has been revoked, please login again"}`, ErrSessionDead},
		{"401 body 带 Session not active → 命中判据", 401, nil, `{"error":"invalid_grant","error_description":"Session not active"}`, ErrSessionDead},
		{"403 HTML 仍是 WAF 分类不变", 403, nil, `<html><body>403 Forbidden</body></html>`, ErrWafBlock},
		{"429 不受 401 逻辑影响", 429, revokedHeader(), `{"code":1,"msg":"rate limit"}`, ErrSoftRate},
		{"500 不受 401 逻辑影响", 500, nil, `boom`, ErrServer},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ClassifyResponse(tc.status, tc.header, tc.body); got != tc.want {
				t.Errorf("ClassifyResponse(%d, %q, %q) = %v, want %v",
					tc.status, tc.header.Get("WWW-Authenticate"), tc.body, got, tc.want)
			}
		})
	}
}

// TestChatStreamRevoked401IsSessionDead 走真实 HTTP 路径（ChatStream 读响应头）：
// 会话吊销归 ErrSessionDead，而不是 ErrClient。
func TestChatStreamRevoked401IsSessionDead(t *testing.T) {
	c := testClient(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 401, Header: revokedHeader(),
			Body: io.NopCloser(strings.NewReader(apisixRevokedBody))}, nil
	})
	_, status, _, err := c.ChatStream(&auth.Auth{UID: "u1", AccessToken: "at"}, []byte(`{"model":"glm-5.2","messages":[]}`), "", ChatMeta{})
	if status != 401 {
		t.Fatalf("status=%d want 401", status)
	}
	var ue *Error
	if !errors.As(err, &ue) || ue.Kind != ErrSessionDead {
		t.Fatalf("err=%v want *Error{Kind: ErrSessionDead}", err)
	}
}

func TestRefreshRevoked401IsSessionDead(t *testing.T) {
	c := testClient(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 401, Header: revokedHeader(),
			Body: io.NopCloser(strings.NewReader(apisixRevokedBody))}, nil
	})
	a := &auth.Auth{UID: "u1", AccessToken: "at", RefreshToken: "rt", ExpiresAt: 1}
	err := c.RefreshToken(a)
	var ue *Error
	if !errors.As(err, &ue) || ue.Kind != ErrSessionDead {
		t.Fatalf("err=%v want *Error{Kind: ErrSessionDead}", err)
	}
}

func TestSessionDeadReason(t *testing.T) {
	cases := []struct {
		body string
		want string
	}{
		{`{"code":12153,"msg":"Offline user session not found"}`, "12153 session dead"},
		{`{"code":12153,"msg":"12153:refresh token failed:refresh token revoked (http 401)"}`, "12153 session dead"},
		{`Session has been revoked, please login again`, "401 session revoked; re-login required"},
		{apisixRevokedBody, "401 session revoked; re-login required"},
	}
	for _, tc := range cases {
		if got := SessionDeadReason(tc.body); got != tc.want {
			t.Errorf("SessionDeadReason(%q)=%q want %q", tc.body, got, tc.want)
		}
	}
}
