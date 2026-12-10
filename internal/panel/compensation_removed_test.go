// compensation_removed_test.go 钉住「官方补偿功能已停用」这条契约（2026-12-10）。
//
// 停用原因：官方 compensation-status / claim-compensation 对失效账号返回网关 401，
// 且活动长期不存在；每日签到顺带查一次只会产生噪音，面板卡片也永远是空的。
//
// 这组断言防的是「悄悄长回来」：路由、前端卡片、签到里的调用任一处被恢复，
// 测试必须 FAIL——恢复功能是明确决策，应当同步更新本文件，而不是被顺手带回来。
package panel

import (
	"os"
	"strings"
	"testing"
)

func TestCompensationFeatureStaysDisabled(t *testing.T) {
	// 面板路由：三个入口都不得再注册。
	b, err := os.ReadFile("panel.go")
	if err != nil {
		t.Fatal(err)
	}
	panelSrc := string(b)
	for _, route := range []string{
		`/panel/api/compensation"`,
		`/panel/api/compensation_all`,
		`{uid}/compensation`,
	} {
		if strings.Contains(panelSrc, route) {
			t.Errorf("panel.go 仍注册补偿路由 %s（该功能已于 2026-12-10 停用）", route)
		}
	}

	// 前端：不得再有补偿取数或渲染。
	js, err := os.ReadFile("app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, marker := range []string{"loadCompensation", "renderCompensation", "compensation_all", "compCache"} {
		if strings.Contains(string(js), marker) {
			t.Errorf("app.js 仍存在补偿逻辑 %q（该功能已于 2026-12-10 停用）", marker)
		}
	}

	// 页面骨架：卡片与按钮元素一并移除。
	html, err := os.ReadFile("index.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, marker := range []string{`id="compBox"`, `id="btnCompRefresh"`, `id="btnCompClaimAll"`, "comp-row"} {
		if strings.Contains(string(html), marker) {
			t.Errorf("index.html 仍存在补偿卡片元素 %s（该功能已于 2026-12-10 停用）", marker)
		}
	}
}

// TestCheckinNoLongerTouchesCompensation 每日签到不得再顺带调用补偿领取。
func TestCheckinNoLongerTouchesCompensation(t *testing.T) {
	b, err := os.ReadFile("../scheduler/streak.go")
	if err != nil {
		t.Fatal(err)
	}
	// 逐行判断并跳过注释行：停用说明里会引用这行调用，只看真正生效的代码。
	for i, line := range strings.Split(string(b), "\n") {
		code := strings.TrimSpace(line)
		if strings.HasPrefix(code, "//") {
			continue
		}
		if strings.Contains(code, "claimCompensationQuiet(") {
			t.Errorf("streak.go:%d 仍在签到流程中调用 claimCompensationQuiet（该调用已于 2026-12-10 移除）", i+1)
		}
	}
}
