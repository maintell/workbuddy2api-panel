// checkin_feedback_test.go 钉住「签到失败必须显示失败」这条前端契约。
//
// 背景（2026-12-10 线上）：CN 账号池 refresh token 被上游批量吊销后，签到收到网关层
// HTML 401；旧实现无论成败都 toast「签到完成」，把 401 包装成了成功，运维误以为签到
// 正常。后端现在回 checkin_ok=false + checkin_needs_login=true，前端必须据此显示
// 失败并给出重登提示。
package panel

import (
	"os"
	"strings"
	"testing"
)

func TestPanelCheckinFeedbackDistinguishesFailure(t *testing.T) {
	b, err := os.ReadFile("app.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(b)

	// 必须读取 checkin_ok 判断成败，而不是无条件「签到完成」。
	if !strings.Contains(js, "checkin_ok === false") {
		t.Error(`app.js 签到分支必须按 checkin_ok 判断成败（否则 401 会被文案包装成成功）`)
	}
	if !strings.Contains(js, "'签到失败'") && !strings.Contains(js, "签到失败") {
		t.Error(`app.js 缺少「签到失败」文案`)
	}
	// 失败时用错误样式，且不能落在 ok 风格上。
	idx := strings.Index(js, "checkin_ok === false")
	if idx >= 0 {
		seg := js[idx:]
		if end := strings.Index(seg, "} else if (a === 'balance')"); end > 0 {
			seg = seg[:end]
		}
		if !strings.Contains(seg, "err") {
			t.Error(`签到失败分支必须使用 err 样式`)
		}
	}

	// 旧的无条件文案不得回归。
	if strings.Contains(js, "toast('签到完成' + (r.credits") {
		t.Error(`app.js 仍存在无条件「签到完成」的旧实现`)
	}
}

// TestPanelCheckinResponseCarriesVerdict 后端响应必须带 checkin_ok，
// 失败且登录态失效时带 checkin_needs_login。
func TestPanelCheckinResponseCarriesVerdict(t *testing.T) {
	b, err := os.ReadFile("panel.go")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	for _, want := range []string{`"checkin_ok": checkinOK`, `"checkin_needs_login"`, "IsDeadSessionError"} {
		if !strings.Contains(src, want) {
			t.Errorf("panel.go 缺少 %s（签到成败与重登提示的判定链路）", want)
		}
	}
}
