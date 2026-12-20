// keepalive_coverage.go 保活轮次的覆盖保证。
//
// 业务要求（2026-12-20）：
//
//	① 每日至少 4 次保活动作（token 刷新轮次）；
//	② 每天最后一小时（23:00–23:59）追加一次检查轮；
//	③ 窗口内相邻两次保活动作错峰大于 1 分钟（落在 keepalive_window.go）。
//
// ① ② 是硬保证：用户配置的 schedule.keepalive_hours 达不到时，按固定锚点
// **补齐实际执行时点**（不改写用户配置，面板仍回显用户填的值），并在启动/热更新
// 时记一行日志说明补了哪些小时。与签到覆盖保证（checkin_coverage.go）同款，
// 补齐是确定性的——同一份配置每次得到同一结果，重启不会漂移。
//
// 「检查轮」在保活语义里就是一次全量刷新 + 状态确认：token 有效则续期成功，
// 失效（12153）则照常计 session dead。把它固定在 23 点，是为了在当日结束前
// 兜住白天各轮失败的账号，避免带着过期 token 跨天。
package scheduler

import (
	"sort"
	"time"
)

const (
	// keepaliveMinRoundsPerDay 每日保活轮次下限（含最后一小时检查轮）。
	keepaliveMinRoundsPerDay = 4
	// keepaliveCheckHour 每日最后一小时的检查轮（23:00–23:59）。
	keepaliveCheckHour = 23
	// keepaliveMinSlotGap 同一窗口内相邻两个账号的最小错峰间隔（要求「错峰大于 1 分钟」）。
	// 取 61s 而不是 60s：整一分钟不算「大于」。
	keepaliveMinSlotGap = 61 * time.Second
)

// defaultKeepaliveHours 默认保活时点：02/10/16/20 四轮保活 + 23 点最后一小时检查。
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
