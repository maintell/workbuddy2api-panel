// chat_401_test.go 钉住「业务 401 立即刷新一次」与 401 会话吊销处置。
//
// 2026-12-24 uat-ubuntu 实案：7 个 CN 账号会话被上游吊销，401 响应是 APISIX HTML
// 错误页 + WWW-Authenticate: Session has been revoked。旧实现：401 落 ErrClient →
// 只换号不禁用 → 全池轮转 3 号后恒 503，面板显示健康。新行为：
//   - 401 先强制刷新一次并同号重试（对齐官方客户端）；
//   - 刷新被拒（吊销/12153）或新 token 仍 401 → ErrSessionDead → 禁用并透出重登 hint。
package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

const testRevokedWWWAuth = `Bearer realm="copilot", error="invalid_token", error_description="Session has been revoked, please login again"`

const testAPISIX401HTML = `<html><head><title>401 Authorization Required</title></head>` +
	`<body><center><h1>401 Authorization Required</h1></center><hr><center>openresty</center></body></html>`

func testRespWith(status int, ct, wwwAuth, body string) *http.Response {
	h := http.Header{"Content-Type": []string{ct}}
	if wwwAuth != "" {
		h.Set("WWW-Authenticate", wwwAuth)
	}
	return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(body))}
}

// TestChat401RevokedHeaderDisablesWithReason 复刻现场：chat 与 refresh 都回 401
// 会话吊销（APISIX HTML 页 + WWW-Authenticate 头）→ 强制刷新一次被拒 → 账号禁用，
// disabled_reason 标明会话吊销，响应 gateway_hint 指向重登。
func TestChat401RevokedHeaderDisablesWithReason(t *testing.T) {
	var refreshCalls int32
	up := &upstream.Client{
		HTTP: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch {
			case strings.HasSuffix(r.URL.Path, "/v2/plugin/auth/token/refresh"):
				atomic.AddInt32(&refreshCalls, 1)
				return testRespWith(401, "text/html; charset=utf-8", testRevokedWWWAuth, testAPISIX401HTML), nil
			case strings.HasSuffix(r.URL.Path, "/v2/chat/completions"):
				return testRespWith(401, "text/html; charset=utf-8", testRevokedWWWAuth, testAPISIX401HTML), nil
			}
			return testRespWith(404, "application/json", "", `{}`), nil
		})},
		ChatBaseCN:    "https://fake.example",
		BillingBaseCN: "https://fake.example",
	}
	p := testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", RefreshToken: "rt1", ExpiresAt: 9999999999})
	h := NewHandler(Config{Pool: p, Upstream: up})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"glm-5.2","messages":[]}`)))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
	}
	if got := atomic.LoadInt32(&refreshCalls); got != 1 {
		t.Errorf("refresh calls=%d want 1 (401 先强制刷新一次)", got)
	}
	st, _ := p.Status("u1")
	if !st.Disabled {
		t.Fatalf("会话吊销账号应禁用: %+v", st)
	}
	if st.DisabledReason != "401 session revoked; re-login required" {
		t.Errorf("disabled_reason=%q want 401 session revoked; re-login required", st.DisabledReason)
	}
	var e struct {
		Error struct {
			Code string `json:"code"`
			Hint string `json:"gateway_hint"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil {
		t.Fatalf("响应非 JSON: %s", rec.Body)
	}
	if !strings.Contains(e.Error.Hint, "re-login") {
		t.Errorf("gateway_hint=%q 应指向重新登录", e.Error.Hint)
	}
}

// TestChat401RefreshRecovers 服务端提前作废 access token（401）但 refresh token 仍
// 有效：强制刷新一次 → 用新 token 重试同号成功，账号保持健康。
func TestChat401RefreshRecovers(t *testing.T) {
	var refreshCalls, chatCalls int32
	up := &upstream.Client{
		HTTP: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch {
			case strings.HasSuffix(r.URL.Path, "/v2/plugin/auth/token/refresh"):
				atomic.AddInt32(&refreshCalls, 1)
				if got := r.Header.Get("X-Refresh-Token"); got != "rt1" {
					t.Errorf("X-Refresh-Token=%q want rt1", got)
				}
				return testRespWith(200, "application/json", "",
					`{"code":0,"msg":"ok","data":{"accessToken":"at2","refreshToken":"rt2","expiresIn":3600}}`), nil
			case strings.HasSuffix(r.URL.Path, "/v2/chat/completions"):
				if atomic.AddInt32(&chatCalls, 1) == 1 {
					return testRespWith(401, "application/json", "", `{"code":9999,"msg":"bad token"}`), nil
				}
				if got := r.Header.Get("Authorization"); got != "Bearer at2" {
					t.Errorf("重试 Authorization=%q want Bearer at2", got)
				}
				return testRespWith(200, "text/event-stream", "", sseOK), nil
			}
			return testRespWith(404, "application/json", "", `{}`), nil
		})},
		ChatBaseCN:    "https://fake.example",
		BillingBaseCN: "https://fake.example",
	}
	p := testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", RefreshToken: "rt1", ExpiresAt: 9999999999})
	h := NewHandler(Config{Pool: p, Upstream: up})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"glm-5.2","messages":[]}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
	}
	if got := atomic.LoadInt32(&refreshCalls); got != 1 {
		t.Errorf("refresh calls=%d want 1", got)
	}
	if got := atomic.LoadInt32(&chatCalls); got != 2 {
		t.Errorf("chat calls=%d want 2 (原请求 + 刷新后重试)", got)
	}
	if got := p.AuthByUID("u1").AccessTokenValue(); got != "at2" {
		t.Errorf("accessToken=%q want at2（新 token 应写回内存）", got)
	}
	st, _ := p.Status("u1")
	if st.Disabled || st.Cooling {
		t.Errorf("可被刷新救回的号不应被罚: %+v", st)
	}
}

// TestChat401AfterRefreshStill401Disables 刷新成功但新 token 仍被拒 → 会话失效 → 禁用。
func TestChat401AfterRefreshStill401Disables(t *testing.T) {
	var refreshCalls, chatCalls int32
	up := &upstream.Client{
		HTTP: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch {
			case strings.HasSuffix(r.URL.Path, "/v2/plugin/auth/token/refresh"):
				atomic.AddInt32(&refreshCalls, 1)
				return testRespWith(200, "application/json", "",
					`{"code":0,"msg":"ok","data":{"accessToken":"at2","refreshToken":"rt2","expiresIn":3600}}`), nil
			case strings.HasSuffix(r.URL.Path, "/v2/chat/completions"):
				atomic.AddInt32(&chatCalls, 1)
				return testRespWith(401, "application/json", "", `{"code":9999,"msg":"bad token"}`), nil
			}
			return testRespWith(404, "application/json", "", `{}`), nil
		})},
		ChatBaseCN:    "https://fake.example",
		BillingBaseCN: "https://fake.example",
	}
	p := testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", RefreshToken: "rt1", ExpiresAt: 9999999999})
	h := NewHandler(Config{Pool: p, Upstream: up})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"glm-5.2","messages":[]}`)))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
	}
	if atomic.LoadInt32(&refreshCalls) != 1 || atomic.LoadInt32(&chatCalls) != 2 {
		t.Errorf("refresh=%d chat=%d want 1/2", refreshCalls, chatCalls)
	}
	st, _ := p.Status("u1")
	if !st.Disabled {
		t.Fatalf("刷新后仍 401 应判会话失效禁用: %+v", st)
	}
}

// TestSearch401RefreshRecovers 搜索路径同口径：401 → 强制刷新一次 → 同号重试成功。
func TestSearch401RefreshRecovers(t *testing.T) {
	var refreshCalls, searchCalls int32
	up := newSearchUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/v2/plugin/auth/token/refresh"):
			atomic.AddInt32(&refreshCalls, 1)
			_, _ = w.Write([]byte(`{"code":0,"msg":"ok","data":{"accessToken":"at2","refreshToken":"rt2","expiresIn":3600}}`))
		case strings.HasSuffix(r.URL.Path, "/agenttool/v1/search"):
			if atomic.AddInt32(&searchCalls, 1) == 1 {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"code":9999,"msg":"bad token"}`))
				return
			}
			if got := r.Header.Get("Authorization"); got != "Bearer at2" {
				t.Errorf("重试 Authorization=%q want Bearer at2", got)
			}
			_, _ = w.Write([]byte(searchOKBody))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	p := testPoolWith(&auth.Auth{UID: "u1", AccessToken: "at1", RefreshToken: "rt1", ExpiresAt: 9999999999})
	h := NewHandler(Config{Pool: p, Upstream: up})
	out, fail := h.runSearch(context.Background(), "golang", 5, upstream.ChatMeta{})
	if fail != nil {
		t.Fatalf("runSearch failed: status=%d msg=%s", fail.status, fail.msg)
	}
	if out == nil || len(out.Results) == 0 {
		t.Fatalf("out=%+v want results", out)
	}
	if atomic.LoadInt32(&refreshCalls) != 1 || atomic.LoadInt32(&searchCalls) != 2 {
		t.Errorf("refresh=%d search=%d want 1/2", refreshCalls, searchCalls)
	}
	if got := p.AuthByUID("u1").AccessTokenValue(); got != "at2" {
		t.Errorf("accessToken=%q want at2", got)
	}
}
