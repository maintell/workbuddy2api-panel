package panel

import (
	"net/http"
	"testing"
)

// TestLoginCommonHeaders 钉住 5.13.x 设备流请求头：按 realm 取最新 UA、
// X-Domain 跟随主入口主机、Origin/Referer 同域。
func TestLoginCommonHeaders(t *testing.T) {
	cases := []struct {
		realm, origin, wantUA, wantDomain string
	}{
		{"cn", "https://www.workbuddy.cn", "WorkBuddy/5.13.2 WorkBuddy/5.13.2 CLI/2.185.0", "www.workbuddy.cn"},
		{"global", "https://www.workbuddy.ai", "WorkBuddy/5.13.4 workbuddy-ai/5.13.4 CLI/2.185.0", "www.workbuddy.ai"},
	}
	for _, c := range cases {
		req, _ := http.NewRequest(http.MethodPost, "https://example.test/v2/plugin/auth/state?platform=CLI", nil)
		commonHeaders(req, c.origin)
		if got := req.Header.Get("User-Agent"); got != c.wantUA {
			t.Errorf("%s UA=%q want %q", c.realm, got, c.wantUA)
		}
		if got := req.Header.Get("X-Domain"); got != c.wantDomain {
			t.Errorf("%s X-Domain=%q want %q", c.realm, got, c.wantDomain)
		}
		if got := req.Header.Get("Origin"); got != c.origin {
			t.Errorf("%s Origin=%q want %q", c.realm, got, c.origin)
		}
	}
}

// TestLoginEndpoints realm→端点映射：global 三端点全在 workbuddy.ai 域，
// cn/空/非法值 → www.workbuddy.cn（官方 5.13.2 product.json 主入口，Origin 同域）。
func TestLoginEndpoints(t *testing.T) {
	cases := []struct {
		realm      string
		wantState  string
		wantOrigin string
	}{
		{"global", "https://www.workbuddy.ai/v2/plugin/auth/state?platform=CLI", "https://www.workbuddy.ai"},
		{"cn", "https://www.workbuddy.cn/v2/plugin/auth/state?platform=CLI", "https://www.workbuddy.cn"},
		{"", "https://www.workbuddy.cn/v2/plugin/auth/state?platform=CLI", "https://www.workbuddy.cn"},
		{"weird", "https://www.workbuddy.cn/v2/plugin/auth/state?platform=CLI", "https://www.workbuddy.cn"},
	}
	for _, c := range cases {
		t.Run(c.realm, func(t *testing.T) {
			st, tok, acct, origin := loginEndpoints(c.realm)
			if st != c.wantState {
				t.Errorf("realm=%q state=%q want %q", c.realm, st, c.wantState)
			}
			if origin != c.wantOrigin {
				t.Errorf("realm=%q origin=%q want %q", c.realm, origin, c.wantOrigin)
			}
			// token/account 端点必与 state 同 base。
			if c.realm == "global" {
				if tok[:len("https://www.workbuddy.ai")] != "https://www.workbuddy.ai" ||
					acct[:len("https://www.workbuddy.ai")] != "https://www.workbuddy.ai" {
					t.Errorf("global token/account endpoints should be workbuddy.ai: %q %q", tok, acct)
				}
			} else {
				if tok[:len("https://www.workbuddy.cn")] != "https://www.workbuddy.cn" ||
					acct[:len("https://www.workbuddy.cn")] != "https://www.workbuddy.cn" {
					t.Errorf("cn token/account endpoints should be workbuddy.cn: %q %q", tok, acct)
				}
			}
		})
	}
}
