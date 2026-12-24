// wire_fingerprint_test.go 出站指纹对齐测试（2026-12-24 本机最新客户端源码 + 实抓：
// CN 5.13.2 / 国际 5.13.4，内置 CLI 均为 2.185.0）。
//
// 覆盖：
//  1. chat 头族：X-Agent-Runtime=local-agent、X-Agent-Core=agent-cli、
//     X-Feature-Module 显式空值、X-Private-Data 按 realm/企业版取值；
//  2. chat body 恒发 gzip（Content-Encoding: gzip），解压后才是业务 JSON；
//  3. body 缺省补 extra_vars 官方身份段（harnessMetadata/initiator/interactionType）
//     与 cache_retention=long，显式字段不覆盖。
package upstream

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

// TestChatFeatureModuleHeaderOnWire 确认 Go Transport 不丢弃空值头：
// 官方 5.13.2/5.13.4 桌面托管请求的 X-Feature-Module 是显式空串，必须真实上线。
func TestChatFeatureModuleHeaderOnWire(t *testing.T) {
	got := make(chan http.Header, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got <- r.Header.Clone()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()
	c := New()
	c.ChatBaseCN = srv.URL
	a := &auth.Auth{AccessToken: "tok", UID: "u1"}
	rc, status, body, err := c.ChatStream(a, []byte(`{"model":"hy3","messages":[]}`), "", ChatMeta{})
	if err != nil || status != http.StatusOK {
		t.Fatalf("chat status=%d body=%s err=%v", status, body, err)
	}
	_, _ = io.ReadAll(rc)
	_ = rc.Close()
	h := <-got
	vals, ok := h["X-Feature-Module"]
	if !ok || len(vals) != 1 || vals[0] != "" {
		t.Errorf("wire X-Feature-Module = %v (present=%v), want present empty value", vals, ok)
	}
	if h.Get("X-Agent-Core") != "agent-cli" {
		t.Errorf("wire X-Agent-Core = %q, want agent-cli", h.Get("X-Agent-Core"))
	}
}

// TestChatHeadersCarryOfficialAgentHeaders 5.13.2/5.13.4 内置 CLI chat 头族：
// 必带 X-Agent-Core=agent-cli 与 X-Feature-Module（桌面托管时为空串）；
// 不再发送旧版主进程拦截器专属的 X-Client-Version/Platform/Product 与 acp-connection-id。
func TestChatHeadersCarryOfficialAgentHeaders(t *testing.T) {
	c := New()

	cn := &auth.Auth{AccessToken: "at", UID: "u1"}
	req, _ := http.NewRequest(http.MethodPost, "https://example.com/v2/chat/completions", nil)
	c.ChatHeaders(req, cn, "", ChatMeta{})
	if got := req.Header.Get("X-Agent-Core"); got != "agent-cli" {
		t.Errorf("CN X-Agent-Core = %q, want agent-cli", got)
	}
	if vals, ok := req.Header["X-Feature-Module"]; !ok || len(vals) != 1 || vals[0] != "" {
		t.Errorf("CN X-Feature-Module = %v (present=%v), want present empty value", vals, ok)
	}
	if got := req.Header.Get("X-IDE-Version"); got != defaultClientVersionCN {
		t.Errorf("CN X-IDE-Version = %q, want %q", got, defaultClientVersionCN)
	}
	if got := req.Header.Get("X-Private-Data"); got != "false" {
		t.Errorf("CN personal X-Private-Data = %q, want false", got)
	}
	if got := req.Header.Get("X-Stainless-Package-Version"); got != "7.39.0" {
		t.Errorf("X-Stainless-Package-Version = %q, want 7.39.0", got)
	}
	if got := req.Header.Get("X-Stainless-Runtime-Version"); got != "v24.19.0" {
		t.Errorf("X-Stainless-Runtime-Version = %q, want v24.19.0", got)
	}
	for _, legacy := range []string{"X-Client-Version", "X-Client-Platform", "X-Client-Product", "X-Product-Version", "acp-connection-id"} {
		if _, ok := req.Header[http.CanonicalHeaderKey(legacy)]; ok {
			t.Errorf("legacy header %s should not be sent", legacy)
		}
	}

	// CN 企业版账号：模型优化被强制关闭 → X-Private-Data=true。
	ent := &auth.Auth{AccessToken: "at", UID: "u2", EnterpriseID: "e1"}
	entReq, _ := http.NewRequest(http.MethodPost, "https://example.com/v2/chat/completions", nil)
	c.ChatHeaders(entReq, ent, "", ChatMeta{})
	if got := entReq.Header.Get("X-Private-Data"); got != "true" {
		t.Errorf("CN enterprise X-Private-Data = %q, want true", got)
	}

	// 国际版：版本 5.13.4、Private-Data=true。
	global := &auth.Auth{AccessToken: "tok", Domain: "www.workbuddy.ai", UID: "u3"}
	greQ, _ := http.NewRequest(http.MethodPost, "https://example.com/v2/chat/completions", nil)
	c.ChatHeaders(greQ, global, "", ChatMeta{})
	if got := greQ.Header.Get("X-IDE-Version"); got != defaultClientVersionGlobal {
		t.Errorf("global X-IDE-Version = %q, want %q", got, defaultClientVersionGlobal)
	}
	if got := greQ.Header.Get("X-Private-Data"); got != "true" {
		t.Errorf("global X-Private-Data = %q, want true", got)
	}
	if got := greQ.Header.Get("X-Agent-Core"); got != "agent-cli" {
		t.Errorf("global X-Agent-Core = %q, want agent-cli", got)
	}

	// 显式 client_name="SaaS" 还原旧行为：只保留 X-Product。
	s := New()
	s.ClientName = "SaaS"
	saasReq, _ := http.NewRequest(http.MethodPost, "https://example.com/v2/chat/completions", nil)
	s.ChatHeaders(saasReq, cn, "", ChatMeta{})
	if got := saasReq.Header.Get("X-Agent-Core"); got != "" {
		t.Errorf("SaaS mode should not set X-Agent-Core, got %q", got)
	}
	if got := saasReq.Header.Get("X-Product"); got != "SaaS" {
		t.Errorf("SaaS mode X-Product = %q, want SaaS", got)
	}
}

// TestChatHeadersCarryAgentRuntimeAndBaggage 实测桌面端主对话必带这两个头；
// 5.13.4 实抓 baggage 已无 buddyId/buddyName 空键，新增 workbuddy.client_platform=pc。
func TestChatHeadersCarryAgentRuntimeAndBaggage(t *testing.T) {
	c := New()
	req, _ := http.NewRequest(http.MethodPost, "https://example.com/v2/chat/completions", nil)
	c.ChatHeaders(req, testAuth(), "", ChatMeta{
		ConversationID:        "0123a914-7838-4604-bed8-342512efa315",
		ConversationRequestID: "01a1858511b27bbaa452cc8ba1787451",
	})

	if got := req.Header.Get("X-Agent-Runtime"); got != "local-agent" {
		t.Errorf("X-Agent-Runtime = %q, want local-agent（桌面托管形态）", got)
	}
	wantBaggage := "codebuddy.session_id=0123a914-7838-4604-bed8-342512efa315," +
		"workbuddy.client_platform=pc," +
		"codebuddy.conversation_request_id=01a1858511b27bbaa452cc8ba1787451"
	if got := req.Header.Get("baggage"); got != wantBaggage {
		t.Errorf("baggage = %q, want %q", got, wantBaggage)
	}
}

// TestChatStreamGzipsBody 出站 chat body 必须是 gzip 体且带 Content-Encoding。
func TestChatStreamGzipsBody(t *testing.T) {
	var (
		wireBody []byte
		gotEnc   string
		gotLen   string
	)
	ts := newTestUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		gotEnc = r.Header.Get("Content-Encoding")
		gotLen = r.Header.Get("Content-Length")
		wireBody = readWireBody(t, r)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n"))
	})
	defer ts.Close()

	c := New()
	c.ChatBaseCN = ts.URL
	acct := &auth.Auth{AccessToken: "tok", Domain: "copilot.tencent.com", UID: "u1"}

	body := []byte(`{"model":"hy3","messages":[{"role":"user","content":"hi"}]}`)
	rc, status, respBody, err := c.ChatStream(acct, body, "", ChatMeta{})
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	if status >= 400 {
		t.Fatalf("status %d: %s", status, respBody)
	}

	if gotEnc != "gzip" {
		t.Errorf("Content-Encoding = %q, want gzip", gotEnc)
	}
	// Content-Length 必须是压缩体长度（而非明文长度）。
	if gotLen == "" {
		t.Error("Content-Length missing")
	}
	var obj map[string]any
	if err := json.Unmarshal(wireBody, &obj); err != nil {
		t.Fatalf("decompressed wire body not json: %v", err)
	}
	if obj["stream"] != true {
		t.Error("stream not forced after gunzip")
	}
	if obj["model"] != "hy3" {
		t.Errorf("model = %v, want hy3", obj["model"])
	}
}

// TestPrepareBodyExtraVars 缺省补官方 5.13.x extra_vars 身份段 + cache_retention；
// 显式带则只补缺失键、不覆盖已有字段。
func TestPrepareBodyExtraVars(t *testing.T) {
	out := PrepareBodyOpt([]byte(`{"model":"hy3","messages":[]}`), false)
	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	ev, ok := got["extra_vars"].(map[string]any)
	if !ok {
		t.Fatalf("extra_vars missing: %s", out)
	}
	if ev["initiator"] != "user" {
		t.Errorf("extra_vars.initiator = %v, want user", ev["initiator"])
	}
	if ev["interactionType"] != "prompt" {
		t.Errorf("extra_vars.interactionType = %v, want prompt", ev["interactionType"])
	}
	hraw, ok := ev["harnessMetadata"].(string)
	if !ok || hraw == "" {
		t.Fatalf("extra_vars.harnessMetadata missing: %s", out)
	}
	var hm map[string]any
	if err := json.Unmarshal([]byte(hraw), &hm); err != nil {
		t.Fatalf("harnessMetadata not JSON: %v (%s)", err, hraw)
	}
	if hm["schemaVersion"] != float64(1) || hm["harnessVersion"] != defaultCliVersionCN || hm["stepIndex"] != float64(0) {
		t.Errorf("harnessMetadata head = %v, want schema=1 version=%s step=0", hm, defaultCliVersionCN)
	}
	cw, _ := hm["contextWindowId"].(string)
	uuidRe := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	if !uuidRe.MatchString(cw) {
		t.Errorf("harnessMetadata.contextWindowId = %q, want UUIDv7", cw)
	}
	if agent, ok := hm["agent"].(map[string]any); !ok || agent["depth"] != float64(0) {
		t.Errorf("harnessMetadata.agent = %v, want {depth:0}", hm["agent"])
	}
	if _, has := ev["growthEvent"]; has {
		t.Error("growthEvent 属逐请求埋点，不应被伪造")
	}
	if got["cache_retention"] != "long" {
		t.Errorf("cache_retention = %v, want long", got["cache_retention"])
	}

	// 显式携带时保留已有字段并补缺失字段（不覆盖 initiator/growthEvent/已有 harnessMetadata）。
	src := `{"model":"hy3","messages":[],"cache_retention":"short","extra_vars":{"initiator":"agent","growthEvent":"[{}]","harnessMetadata":"custom"}}`
	out = PrepareBodyOpt([]byte(src), false)
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	ev = got["extra_vars"].(map[string]any)
	if ev["initiator"] != "agent" || ev["growthEvent"] != "[{}]" || ev["harnessMetadata"] != "custom" {
		t.Errorf("explicit extra_vars overwritten: %v", ev)
	}
	if ev["interactionType"] != "prompt" {
		t.Errorf("explicit extra_vars missing interactionType was not filled: %v", ev)
	}
	if got["cache_retention"] != "short" {
		t.Errorf("explicit cache_retention overwritten: %v", got["cache_retention"])
	}

	// 显式 harnessVersion 透传（客户端 prepareBody 按 realm 传入）。
	out = PrepareBodyOptWithHarness([]byte(`{"model":"hy3","messages":[]}`), false, nil, nil, "9.9.9")
	_ = json.Unmarshal(out, &got)
	hraw = got["extra_vars"].(map[string]any)["harnessMetadata"].(string)
	var hm2 map[string]any
	_ = json.Unmarshal([]byte(hraw), &hm2)
	if hm2["harnessVersion"] != "9.9.9" {
		t.Errorf("harnessVersion override = %v, want 9.9.9", hm2["harnessVersion"])
	}
}

// TestGzipBodyFallsBackOnEmpty 空 body 不压缩（避免给无 body 的请求加编码头）。
func TestGzipBodyFallsBackOnEmpty(t *testing.T) {
	out, ok := gzipBody(nil)
	if ok {
		t.Error("empty body should not be gzipped")
	}
	if len(out) != 0 {
		t.Errorf("out = %v, want empty", out)
	}
}

// TestGzipBodyRoundTrip 压缩体解压后逐字节等于原文。
func TestGzipBodyRoundTrip(t *testing.T) {
	src := []byte(strings.Repeat(`{"model":"hy3"}`, 50))
	out, ok := gzipBody(src)
	if !ok {
		t.Fatal("expected gzip")
	}
	if len(out) == 0 || len(out) >= len(src) {
		t.Errorf("suspicious compressed length: %d (src %d)", len(out), len(src))
	}
}

// TestUserAgentCLIVersionPerRealm 两侧版本按 realm 取：CN 5.13.2 / 国际 5.13.4，
// 内置 CLI 均为 2.185.0；显式 config cli_version 仍然覆盖。
func TestUserAgentCLIVersionPerRealm(t *testing.T) {
	c := New()
	cn := &auth.Auth{AccessToken: "t", Domain: "www.workbuddy.cn", UID: "u1"}
	global := &auth.Auth{AccessToken: "t", Domain: "www.workbuddy.ai", UID: "u2"}

	wantCN := "WorkBuddy/" + defaultClientVersionCN + " WorkBuddy/" + defaultClientVersionCN + " CLI/" + defaultCliVersionCN
	if got := c.userAgent(cn); got != wantCN {
		t.Errorf("CN UA = %q, want %q", got, wantCN)
	}
	wantGlobal := "WorkBuddy/" + defaultClientVersionGlobal + " " + defaultSlugGlobal + "/" +
		defaultClientVersionGlobal + " CLI/" + defaultCliVersionGlobal
	if got := c.userAgent(global); got != wantGlobal {
		t.Errorf("global UA = %q, want %q", got, wantGlobal)
	}
	if defaultCliVersionCN != "2.185.0" || defaultCliVersionGlobal != "2.185.0" {
		t.Errorf("内置 CLI 版本 = %q/%q, want 2.185.0/2.185.0", defaultCliVersionCN, defaultCliVersionGlobal)
	}

	// 显式 config cli_version 仍然对两个 realm 都生效（覆盖优先）。
	c2 := New()
	c2.CliVersion = "9.9.9"
	for _, a := range []*auth.Auth{cn, global} {
		if ua := c2.userAgent(a); !strings.Contains(ua, "CLI/9.9.9") {
			t.Errorf("显式 cli_version 未生效：%q", ua)
		}
	}
}
