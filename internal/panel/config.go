// config.go 面板配置页接口：读取当前配置、校验并保存（热生效 + 重启项标注）。
//
// 分工：cmd/server 持有 Config 类型与校验逻辑（Load/normalize），此处只做
// HTTP 编排——GET 回显、POST 透传给注入的 SaveConfig 闭包（由 main 完成
// "校验 → 落盘 → 热应用 → 返回需重启字段列表"）。
package panel

import (
	"io"
	"log"
	"net/http"
)

// getConfig 返回当前配置文件内容与路径（前端按 schema 渲染表单）。
func (p *Panel) getConfig(w http.ResponseWriter, r *http.Request) {
	if p.cfg.LoadConfig == nil {
		writeErr(w, http.StatusNotImplemented, "config api not available")
		return
	}
	cfg, err := p.cfg.LoadConfig()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "load config: "+err.Error())
		return
	}
	resp := map[string]any{
		"ok":     true,
		"path":   p.cfg.ConfigPath,
		"config": cfg,
	}
	// checkin_effective_hours 是「覆盖保证」的实际执行时点：schedule.checkin_hours
	// 达不到「前后十二小时各 2 次、最后六小时 2 次复核」时会被补齐（见 scheduler
	// 的 checkin_coverage.go）。配置里保留用户填的原始值，这里回显真正会跑的时点，
	// 免得对着配置以为只签两次、实际跑了四轮。
	if p.cfg.Scheduler != nil {
		resp["checkin_effective_hours"] = p.cfg.Scheduler.EffectiveCheckinHours()
		// keepalive_effective_hours 同款：schedule.keepalive_hours 不足「每日至少 4 个
		// 检查窗口 + 最后一小时 23 点复核」时被补齐（见 scheduler/keepalive_coverage.go），
		// 这里回显真正会跑的时点。
		resp["keepalive_effective_hours"] = p.cfg.Scheduler.EffectiveKeepaliveHours()
	}
	writeJSON(w, http.StatusOK, resp)
}

// saveConfig 保存配置：body 直接是配置 JSON（前端按 schema 组装完整对象）。
// SaveConfig 闭包内部完成校验+落盘+热应用；校验失败返回 400 且不写盘。
func (p *Panel) saveConfig(w http.ResponseWriter, r *http.Request) {
	if p.cfg.SaveConfig == nil {
		writeErr(w, http.StatusNotImplemented, "config api not available")
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "read body: "+err.Error())
		return
	}
	restartRequired, err := p.cfg.SaveConfig(raw)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if restartRequired == nil {
		restartRequired = []string{}
	}
	log.Printf("panel: 配置已保存（热生效完成；需重启字段 %d 个）", len(restartRequired))
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"restart_required": restartRequired,
	})
}
