// keepalive_coverage.go 保活检查窗口的覆盖保证。
//
// 业务要求（2026-12-20）：
//
//	① 每日至少 4 个保活检查窗口；
//	② 每天最后一小时（23:00–23:59）追加一次检查轮；
//	③ 窗口内相邻两次保活动作错峰大于 1 分钟（落在 keepalive_window.go）。
//
// 2026-12-24 起对延续期节奏对齐官方客户端（5.13.1 main/common2.js）：
// 窗口仍逐号检查，但每个账号只在距上次成功刷新 / 登录约 24h（±5min）后才真正
// 调 refresh（见 keepalive_window.go keepaliveDue）。上游 refresh token 是一次性
// 轮换 + 重用检测，一天多轮无条件轮换只会放大撞车与整族吊销（12153）的风险。
//
// ① ② 是硬保证：用户配置的 schedule.keepalive_hours 达不到时，按固定锚点
// **补齐实际执行时点**（不改写用户配置，面板仍回显用户填的值），并在启动/热更新
// 时记一行日志说明补了哪些小时。与签到覆盖保证（checkin_coverage.go）同款，
// 补齐是确定性的——同一份配置每次得到同一结果，重启不会漂移。
//
// 「检查轮」= 逐号检查到期状态：到期的号续期（token 有效则成功，失效 12153 照常
// 计 session dead），未到期的号只检查不刷新。固定在 23 点的复核轮用于在当日结束
// 前兜住白天各轮失败的账号，避免带着过期 token 跨天。
package scheduler

import (
	"sort"
	"time"
)

const (
	// keepaliveMinRoundsPerDay 每日保活检查窗口下限（含最后一小时复核轮）。
	keepaliveMinRoundsPerDay = 4
	// keepaliveCheckHour 每日最后一小时的复核轮（23:00–23:59）。
	keepaliveCheckHour = 23
	// keepaliveMinSlotGap 同一窗口内相邻两个账号的最小错峰间隔（要求「错峰大于 1 分钟」）。
	// 取 61s 而不是 60s：整一分钟不算「大于」。
	keepaliveMinSlotGap = 61 * time.Second
)

// defaultKeepaliveHours 默认保活检查时点：02/10/16/20 四轮检查 + 23 点最后一小时复核。
// 每号实际续期仍按约 24h 节奏（keepaliveDue），不是每个窗口都刷新。
var defaultKeepaliveHours = []int{2, 10, 16, 20, 23}

// keepaliveAnchors 补齐轮次用的锚点（按顺序取尚未占用的小时；不含 23——最后一小时
// 检查由 ensure 单独保证，不会被锚点提前占用）。
var keepaliveAnchors = []int{2, 10, 16, 20, 5, 8, 12, 14, 18}

// keepaliveCoverage 一份时点表对两条要求的覆盖度。
type keepaliveCoverage struct {
	Rounds   int // 保活轮次总数（所有有效小时）
	LastHour int // 落在最后一小时（23 点）的检查轮数
}

// satisfied 两条要求是否全部达成。
func (c keepaliveCoverage) satisfied() bool {
	return c.Rounds >= keepaliveMinRoundsPerDay && c.LastHour >= 1
}

// measureKeepaliveCoverage 统计覆盖度。非法小时（<0 或 >23）忽略。
func measureKeepaliveCoverage(hours []int) keepaliveCoverage {
	var c keepaliveCoverage
	for _, h := range hours {
		if h < 0 || h > 23 {
			continue
		}
		c.Rounds++
		if h == keepaliveCheckHour {
			c.LastHour++
		}
	}
	return c
}

// EnsureKeepaliveCoverage 返回满足两条覆盖要求的实际执行时点。
//
// added 是为补齐而新增的小时（升序），供调用方记日志；输入已达标时 added 为空，
// 返回值只是规范化（去重/过滤/排序）后的副本。空输入按默认配置处理。
func EnsureKeepaliveCoverage(hours []int) (effective []int, added []int) {
	eff := normalizeCheckinHours(hours) // 去重 + 滤非法 + 升序，同包共用
	if len(eff) == 0 {
		return append([]int(nil), defaultKeepaliveHours...), nil
	}

	has := func(h int) bool {
		for _, v := range eff {
			if v == h {
				return true
			}
		}
		return false
	}
	add := func(h int) {
		eff = append(eff, h)
		sort.Ints(eff)
		added = append(added, h)
	}

	// ① 总轮次补到至少 4 轮：按锚点补（跳过已占用的小时）。
	for _, anchor := range keepaliveAnchors {
		if measureKeepaliveCoverage(eff).Rounds >= keepaliveMinRoundsPerDay {
			break
		}
		if !has(anchor) {
			add(anchor)
		}
	}
	// 兜底：锚点用尽仍未达标时按小时顺序补，保证函数永不返回未达标结果。
	for h := 0; h <= 22; h++ {
		if measureKeepaliveCoverage(eff).Rounds >= keepaliveMinRoundsPerDay {
			break
		}
		if !has(h) {
			add(h)
		}
	}

	// ② 最后一小时（23 点）检查轮：无论是否已有 4 轮，都必须包含 23 点。
	if !has(keepaliveCheckHour) {
		add(keepaliveCheckHour)
	}

	sort.Ints(added)
	return eff, added
}

// effectiveKeepaliveHours 实际的保活执行时点（已过覆盖保证）。
func (s *Scheduler) effectiveKeepaliveHours() []int {
	s.schedMu.Lock()
	defer s.schedMu.Unlock()
	return append([]int(nil), s.keepaliveHours...)
}

// EffectiveKeepaliveHours 供面板/日志读取的实际执行时点（用户配置可能被补齐）。
func (s *Scheduler) EffectiveKeepaliveHours() []int { return s.effectiveKeepaliveHours() }

// isKeepaliveCheckHour 该小时是否为「最后一小时检查轮」。
func (s *Scheduler) isKeepaliveCheckHour(hour int) bool {
	if hour != keepaliveCheckHour {
		return false
	}
	for _, h := range s.effectiveKeepaliveHours() {
		if h == hour {
			return true
		}
	}
	return false
}
