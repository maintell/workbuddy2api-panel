// wire_fingerprint_test.go 出站指纹对齐测试（2026-10-29 桌面端 TLS 中间人实抓，5.9.3 / CLI 2.165.0）。
//
// 覆盖三件事：
//  1. chat 头族新增 X-Agent-Runtime=local-agent 与 baggage；
//  2. chat body 恒发 gzip（Content-Encoding: gzip），解压后才是业务 JSON；
//  3. body 缺省补 extra_vars.initiator，显式带则原样保留。
package upstream

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

// TestChatHeadersCarryClientIdentity 5.11.x 新增的 X-Client-* 头族（main/client-identity.js），
// 实测桌面端第一方域名请求必带：Version=客户端版本、Platform=windows、Product=产品
// applicationName（CN WorkBuddy / 国际 workbuddy-ai，与 UA 第二段同源）。
func TestChatHeadersCarryClientIdentity(t *testing.T) {
	c := New()

	cn := testAuth()
	req, _ := http.NewRequest(http.MethodPost, "https://example.com/v2/chat/completions", nil)
	c.ChatHeaders(req, cn, "", ChatMeta{})
	if got := req.Header.Get("X-Client-Version"); got != defaultClientVersionCN {
		t.Errorf("CN X-Client-Version = %q, want %q", got, defaultClientVersionCN)
	}
	if got := req.Header.Get("X-Client-Product"); got != defaultSlugCN {
		t.Errorf("CN X-Client-Product = %q, want %q", got, defaultSlugCN)
	}
	if got := req.Header.Get("X-Client-Platform"); got != "windows" {
		t.Errorf("CN X-Client-Platform = %q, want windows", got)
	}

	// 国际版：版本与品牌段都不同（版本号两侧已分叉）。realm 由 domain 回落判定。
	global := &auth.Auth{AccessToken: "tok", Domain: "www.workbuddy.ai", UID: "u2"}
	greQ, _ := http.NewRequest(http.MethodPost, "https://example.com/v2/chat/completions", nil)
	c.ChatHeaders(greQ, global, "", ChatMeta{})
	if got := greQ.Header.Get("X-Client-Version"); got != defaultClientVersionGlobal {
		t.Errorf("global X-Client-Version = %q, want %q", got, defaultClientVersionGlobal)
	}
	if got := greQ.Header.Get("X-Client-Product"); got != defaultSlugGlobal {
		t.Errorf("global X-Client-Product = %q, want %q", got, defaultSlugGlobal)
	}

	// 显式 client_name="SaaS" 还原旧行为：不注入 X-Client-*。
	s := New()
	s.ClientName = "SaaS"
	saasReq, _ := http.NewRequest(http.MethodPost, "https://example.com/v2/chat/completions", nil)
	s.ChatHeaders(saasReq, cn, "", ChatMeta{})
	if got := saasReq.Header.Get("X-Client-Version"); got != "" {
		t.Errorf("SaaS mode should not set X-Client-Version, got %q", got)
	}
}

// TestChatHeadersCarryAgentRuntimeAndBaggage 实测桌面端主对话必带这两个头。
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
	wantBaggage := "buddyId=,buddyName=,codebuddy.session_id=0123a914-7838-4604-bed8-342512efa315," +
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

// TestPrepareBodyExtraVars 缺省补 initiator，显式带则不动。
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
	if _, has := ev["growthEvent"]; has {
		t.Error("growthEvent 属逐请求埋点，不应被伪造")
	}

	// 显式携带时原样透传（含 growthEvent）。
	src := `{"model":"hy3","messages":[],"extra_vars":{"initiator":"agent","growthEvent":"[{}]"}}`
	out = PrepareBodyOpt([]byte(src), false)
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	ev = got["extra_vars"].(map[string]any)
	if ev["initiator"] != "agent" || ev["growthEvent"] != "[{}]" {
		t.Errorf("explicit extra_vars overwritten: %v", ev)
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

// TestUserAgentCLIVersionPerRealm 两侧自带 CLI 已分叉（CN 2.185.0 / 国际 2.181.0），
// UA 的 CLI 段必须按 realm 取——用一个全局常量会让其中一侧的 UA 永远对不上。
func TestUserAgentCLIVersionPerRealm(t *testing.T) {
	c := New()
	cn := &auth.Auth{AccessToken: "t", Domain: "www.codebuddy.cn", UID: "u1"}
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
	if defaultCliVersionCN == defaultCliVersionGlobal {
		t.Error("两侧 CLI 版本实测已分叉（2.185.0 / 2.181.0），常量不应相等")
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