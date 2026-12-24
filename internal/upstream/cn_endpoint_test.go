// cn_endpoint_test.go 钉住 CN 对话默认走官方桌面端**主入口** www.workbuddy.cn。
//
// 2026-12-24 线上实案（uat-ubuntu）：CN 账号在默认 ChatBaseCN=copilot.tencent.com
// 下完成一次成功对话后即被上游吊销整个会话（401 Session has been revoked +
// 12153 refresh token revoked）；未被用于对话的账号长期有效。copilot.tencent.com
// 是官方桌面端 product.json 里 NetworkFailover 的**备选**入口，主入口是
// www.workbuddy.cn——拿备选入口发桌面形态 chat 属于可判别的非官方形态，触发风控。
package upstream

import (
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

func TestDefaultCNChatBaseIsOfficialDesktopEndpoint(t *testing.T) {
	c := New()
	if c.ChatBaseCN != "https://www.workbuddy.cn" {
		t.Fatalf("ChatBaseCN=%q want https://www.workbuddy.cn（官方桌面端主入口）", c.ChatBaseCN)
	}
	cn := &auth.Auth{UID: "u1", AccessToken: "at", Domain: "www.codebuddy.cn"}
	if got := c.chatBase(cn); got != "https://www.workbuddy.cn" {
		t.Errorf("chatBase(cn)=%q want https://www.workbuddy.cn", got)
	}
	// global 默认不受 CN 影响。
	if got := c.ChatBaseGlobal; got != "" {
		t.Errorf("ChatBaseGlobal=%q want empty (falls back to workbuddy.ai)", got)
	}
	if got := c.chatBase(&auth.Auth{UID: "g1", AccessToken: "at", Domain: "www.workbuddy.ai"}); got != "https://www.workbuddy.ai" {
		t.Errorf("chatBase(global)=%q want https://www.workbuddy.ai", got)
	}
	// 计费仍走既有默认（不改 CLI 指纹/任务计分链路）。
	if c.BillingBaseCN != "https://www.codebuddy.cn" {
		t.Errorf("BillingBaseCN=%q want https://www.codebuddy.cn", c.BillingBaseCN)
	}
}
