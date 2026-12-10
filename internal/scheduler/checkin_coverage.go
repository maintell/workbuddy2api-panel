// checkin_coverage.go 签到轮次的覆盖保证。
//
// 业务要求（2026-12-10）：
//
//	① 前十二小时（00:00–12:00）至少 2 次签到操作；
//	② 后十二小时（12:00–24:00）至少 2 次签到操作；
//	③ 最后六小时（18:00–24:00）至少 2 次「检查是否已经签到」（复核轮）。
//
// 三条都是硬保证：用户配置的 schedule.checkin_hours 达不到时，本级按固定锚点
// **补齐实际执行时点**（不改写用户配置，面板仍回显用户填的值），并在
// 启动/热更新时记一行日志说明补了哪些小时。补齐过程是确定性的——同一份配置
// 每次得到同一结果，重启不会漂移。
//
// 轮次的两种语义（见 checkin_window.go 的 checkinPlan）：
//
//	普通轮：只处理「今日未签」的账号；
//	复核轮：最后六小时的核验轮次，对「本地已记为已签」的账号也向上游确认一次，
//	        用于发现「本地记了已签、上游其实没记账」这类失真（例如签到被网关
//	        401 打回却被误标为成功）。
package scheduler

import (
	"sort"
	"time"
)

const (
	// checkinFirstHalfNeed 前十二小时需要的轮次数。
	checkinFirstHalfNeed = 2
	// checkinLastHalfNeed 后十二小时需要的轮次数。
	checkinLastHalfNeed = 2
	// checkinLastSixNeed 最后六小时需要的复核轮次数。
	checkinLastSixNeed = 2
	// checkinFirstHalfEnd 前十二小时的上界（不含）。
	checkinFirstHalfEnd = 12
	// checkinLastSixStart 最后六小时的起点（含）。
	checkinLastSixStart = 18
	// checkinVerifyRoundsPerDay 每日复核轮上限。
	//
	// 覆盖要求是 2 次；配置里若在 18 点之后排了更多时点，超出部分按普通补签轮
	// 处理——复核要给每个已签号多打一次上游，轮次不限会让冗余调用随配置线性膨胀。
	checkinVerifyRoundsPerDay = 2
)

// defaultCheckinHours 默认签到时点。
//
// 4 轮同时满足三条覆盖要求（见文件头）：02/10 覆盖前十二小时，20/23 同时充当
// 后十二小时的两轮与最后六小时的两轮复核。
var defaultCheckinHours = []int{2, 10, 20, 23}

// 补齐锚点：按顺序取第一个尚未占用的小时。
//
//	前十二小时优先 02/10：02 避开零点整的每日重置竞态，10 给上午留一次兜底；
//	最后六小时优先 20/23：20 在末班前留出重试余量，23 是当日最后一趟。
var (
	checkinFirstHalfAnchors = []int{2, 10, 5, 7}
	checkinLastSixAnchors   = []int{20, 23, 19, 22}
)

// checkinCoverage 一份时点表对三条要求的覆盖度。
type checkinCoverage struct {
	FirstHalf int // 落在 [0,12) 的轮次数
	LastHalf  int // 落在 [12,24) 的轮次数
	LastSix   int // 落在 [18,24) 的复核轮次数
}

// satisfied 三条要求是否全部达成。
func (c checkinCoverage) satisfied() bool {
	return c.FirstHalf >= checkinFirstHalfNeed &&
		c.LastHalf >= checkinLastHalfNeed &&
		c.LastSix >= checkinLastSixNeed
}

// measureCheckinCoverage 统计覆盖度。非法小时（<0 或 >23）忽略。
//
// 关系：LastSix ⊆ LastHalf ⊆ 全部，所以 LastSix 达标即蕴含 LastHalf 达标；
// 两条仍分开统计，便于日志与测试直接对照业务口径。
func measureCheckinCoverage(hours []int) checkinCoverage {
	var c checkinCoverage
	for _, h := range hours {
		if h < 0 || h > 23 {
			continue
		}
		if h < checkinFirstHalfEnd {
			c.FirstHalf++
		} else {
			c.LastHalf++
		}
		if h >= checkinLastSixStart {
			c.LastSix++
		}
	}
	return c
}

// normalizeCheckinHours 去重、滤掉非法值、升序。
func normalizeCheckinHours(hours []int) []int {
	seen := make(map[int]bool, len(hours))
	out := make([]int, 0, len(hours))
	for _, h := range hours {
		if h < 0 || h > 23 || seen[h] {
			continue
		}
		seen[h] = true
		out = append(out, h)
	}
	sort.Ints(out)
	return out
}

// EnsureCheckinCoverage 返回满足三条覆盖要求的实际执行时点。
//
// added 是为补齐而新增的小时（升序），供调用方记日志；输入已达标时 added 为空，
// 返回值只是规范化（去重/过滤/排序）后的副本。空输入按默认配置处理。
func EnsureCheckinCoverage(hours []int) (effective []int, added []int) {
	eff := normalizeCheckinHours(hours)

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

	// ① 前十二小时：按锚点补到 2 轮。
	for _, anchor := range checkinFirstHalfAnchors {
		if measureCheckinCoverage(eff).FirstHalf >= checkinFirstHalfNeed {
			break
		}
		if !has(anchor) {
			add(anchor)
		}
	}
	// 兜底：锚点用尽仍未达标时按小时顺序补，保证函数永不返回未达标结果。
	for h := 0; h < checkinFirstHalfEnd; h++ {
		if measureCheckinCoverage(eff).FirstHalf >= checkinFirstHalfNeed {
			break
		}
		if !has(h) {
			add(h)
		}
	}

	// ③ 最后六小时：按锚点补到 2 轮（②后十二小时随之达标，见 measureCheckinCoverage 注释）。
	for _, anchor := range checkinLastSixAnchors {
		if measureCheckinCoverage(eff).LastSix >= checkinLastSixNeed {
			break
		}
		if !has(anchor) {
			add(anchor)
		}
	}
	for h := checkinLastSixStart; h < 24; h++ {
		if measureCheckinCoverage(eff).LastSix >= checkinLastSixNeed {
			break
		}
		if !has(h) {
			add(h)
		}
	}

	return eff, added
}

// checkinVerifyHours 当日复核轮的小时列表。
//
// 取实际执行时点中落在最后六小时的那些，按升序取前 checkinVerifyRoundsPerDay 个。
// effective 必须是升序（EnsureCheckinCoverage 的返回值满足）。
func checkinVerifyHours(effective []int) []int {
	out := make([]int, 0, checkinVerifyRoundsPerDay)
	for _, h := range effective {
		if h < checkinLastSixStart {
			continue
		}
		out = append(out, h)
		if len(out) >= checkinVerifyRoundsPerDay {
			break
		}
	}
	return out
}

// isCheckinVerifyHour 该小时是否为当日复核轮。
func isCheckinVerifyHour(hour int, effective []int) bool {
	for _, h := range checkinVerifyHours(effective) {
		if h == hour {
			return true
		}
	}
	return false
}

// verifyQuotaLeft 当日还剩几轮复核没做（用于补签循环补做漏掉的复核轮）。
func (s *Scheduler) verifyQuotaLeft(now time.Time) int {
	s.verifyMu.Lock()
	defer s.verifyMu.Unlock()
	day := now.Format("2006-01-02")
	if s.verifyDay != day {
		s.verifyDay, s.verifyCount = day, 0
	}
	left := checkinVerifyRoundsPerDay - s.verifyCount
	if left < 0 {
		return 0
	}
	return left
}

// noteVerifyRound 记一轮已完成的复核，返回累计轮数。
func (s *Scheduler) noteVerifyRound(now time.Time) int {
	s.verifyMu.Lock()
	defer s.verifyMu.Unlock()
	day := now.Format("2006-01-02")
	if s.verifyDay != day {
		s.verifyDay, s.verifyCount = day, 0
	}
	s.verifyCount++
	return s.verifyCount
}
