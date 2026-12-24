// keepalive_window.go 保活（token 刷新）错峰 + 到期判断 + 失败重试。
//
// 背景（2026-12 线上实测）：原 RunKeepaliveNow 在整点把池内账号按 UID 序在
// 同一秒内逐个请求 /v2/plugin/auth/token/refresh，上游按 IP 限流立刻回
// 429 Too Many Requests；而保活一天只有这一轮、失败后不重试——每天约一半
// 账号续不上，access token 约 28 天自然过期后账号直接失效。
//
// 续期节奏对齐官方客户端（5.13.1 main/common2.js scheduleRefreshSession）：
// 距上次成功刷新 / 登录约 24h（±5min）才真正续期一次；access token 剩余不足
// 24h 或 refresh token 临近到期时提前刷。上游 refresh token 一次性轮换 + 重用
// 检测，同一个 token family 只要有一方拿旧 RT 去刷就整族吊销（12153）；网关
// 每天多轮无条件轮换只会放大撞车/被风控概率，所以保留多轮检查窗口，但未到期
// 的账号只检查不刷新。
//
// 本文件做四件事（与签到窗口同套错峰思路，见 checkin_window.go）：
//
//	① 窗口内每号一个偏移：由 (uid, 日期, 窗口小时) 哈希派生、重启不重抽，
//	   跨天必变；顺序同样由哈希决定，不跟 UID 序；
//	② 账号间随机节流 2–9s，任一时刻只有一个 refresh 在途；
//	③ 每号只在到期时 refresh（约 24h 一次，见 keepaliveDue）；未到期跳过；
//	④ 瞬时错误（429 / 5xx / 网络）在窗口内按退避重试（上限见
//	   keepaliveRetryDelays）；12153 等终态错误不重试，只计一次 session dead。
package scheduler

import (
	"context"
	"errors"
	"log"
	"math/rand"
	"sort"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/logfmt"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

// 账号间节流下限/上限：与签到窗口同风格，随机间隔本身就是去指纹的一层。
// 变量而非常量：测试置 0 避免白等。
var (
	keepaliveAccountGapMin = 2 * time.Second
	keepaliveAccountGapMax = 9 * time.Second
)

// keepaliveRetryDelays 瞬时失败后的重试等待（索引 = 该账号已失败次数，超出取末项）。
// 2 次重试（3 次尝试）足以穿过限流窗口；变量供测试压到毫秒级。
var keepaliveRetryDelays = []time.Duration{3 * time.Minute, 12 * time.Minute}

// 保活续期节奏（对齐官方客户端 5.13.1）：
//   - 官方定时刷新 = lastRefreshTime + 24h ± 5min（实测 864e5ms + rand(0..10min) - 5min）；
//   - access token 剩余不足 24h 时改为立即刷新（5-6 分钟内的快路径）。
//
// 本网关的定时点是整点窗口（默认 5 个）且窗口内每号有 0–57 分钟的确定性偏移，
// 同一窗口次日同小时的偏移可能比前一天早最多 ~57 分钟（间隔最短 ~23h03m）。若把
// 到期阈值照字面定在 24h±5m，会有约 1/4 的号随机错过当天同小时窗口、把间隔拉到
// 28–32h；阈值取 22h50m + 0..10m 抖动（≤23h00m），保证每个号每天稳定命中窗口，
// 实际间隔约 23–25h，节奏与官方「约 24h 一次」一致；28 天 access / 30 天 refresh
// 寿命下提前几十分钟续期无副作用。
var (
	keepaliveRefreshBase   = 23*time.Hour - 10*time.Minute // 最早到期点：22h50m
	keepaliveRefreshJitter = 10 * time.Minute              // 0..10m 确定性抖动 → 22h50m–23h00m
	keepaliveNearExpiry    = 24 * time.Hour                // 剩余不足 24h：立即续期
)

// keepaliveDue 报告账号在 now 是否到达续期时点（官方客户端节奏）。
//   - access token 剩余 <= 24h（或已过期）→ 到期；
//   - refresh token 剩余 <= 24h → 到期（否则错过窗口会导致整号失效）；
//   - 上次刷新时间未知（<=0，且 JWT 回填失败）→ 视为到期（首次刷过后即进入 24h 节奏）；
//   - 其他：距上次刷新 >= 22h50m + (uid, 上次刷新时刻) 哈希派生的 0..10m 抖动 → 到期。
//
// 抖动按 (uid, 上次刷新时刻) 确定性派生：同一天多个窗口反复判断结果一致、重启不重抽，
// 又不会让全池账号在 24h 整点同一秒集中续期。
func keepaliveDue(a *auth.Auth, now time.Time) bool {
	if a == nil {
		return false
	}
	if exp := a.ExpiresAtValue(); exp > 0 && time.Unix(exp, 0).Sub(now) <= keepaliveNearExpiry {
		return true
	}
	if exp := a.RefreshExpiresAtValue(); exp > 0 && time.Unix(exp, 0).Sub(now) <= keepaliveNearExpiry {
		return true
	}
	last := a.LastRefreshTimeValue()
	if last <= 0 {
		return true
	}
	due := keepaliveRefreshBase
	if sec := keepaliveRefreshJitter / time.Second; sec > 0 {
		off, _ := spreadKey("wb2api/keepalive-due", a.UID, time.Unix(last, 0), 0)
		due += time.Duration(off%uint64(sec)) * time.Second
	}
	return now.Sub(time.Unix(last, 0)) >= due
}

// keepaliveSlot 单账号一次保活尝试（首轮或重试）的计划项。
type keepaliveSlot struct {
	uid     string
	nick    string
	at      time.Time
	attempt int    // 0 = 首轮；>0 = 第 attempt 次重试
	order   uint64 // 同时刻破平局键：哈希序，不是 UID 序
}

// keepaliveGap 下一次发送前应等待的随机间隔。
func keepaliveGap() time.Duration {
	if keepaliveAccountGapMax <= keepaliveAccountGapMin {
		return keepaliveAccountGapMin
	}
	return keepaliveAccountGapMin + time.Duration(rand.Int63n(int64(keepaliveAccountGapMax-keepaliveAccountGapMin)))
}

// keepaliveKey 由 (uid, 日期, 窗口小时) 派生两个确定性数值：偏移与排序键。
// 前缀与签到不同：两个任务即使同一小时触发也不该得到同一洗牌顺序。
func keepaliveKey(uid string, day time.Time, hour int) (off, ord uint64) {
	return spreadKey("wb2api/keepalive-spread", uid, day, hour)
}

// keepaliveSpread 当前保活窗口分散时长（热配置读，下一窗口生效）。
func (s *Scheduler) keepaliveSpread() time.Duration {
	s.schedMu.Lock()
	defer s.schedMu.Unlock()
	return s.cfg.KeepaliveSpread
}

// SetKeepaliveSpread 热更新保活窗口分散时长（面板保存 schedule.keepalive_spread_minutes）。
// 只影响下一个窗口：正在执行的窗口按已算好的计划跑完。
func (s *Scheduler) SetKeepaliveSpread(d time.Duration) {
	if d < 0 {
		d = 0
	}
	s.schedMu.Lock()
	s.cfg.KeepaliveSpread = d
	s.schedMu.Unlock()
}

// keepaliveBackoff 第 failed 次失败后应等待多久（failed 从 0 起，末尾复用）。
func keepaliveBackoff(failed int) time.Duration {
	if len(keepaliveRetryDelays) == 0 {
		return 0
	}
	if failed < 0 {
		failed = 0
	}
	if failed >= len(keepaliveRetryDelays) {
		failed = len(keepaliveRetryDelays) - 1
	}
	return keepaliveRetryDelays[failed]
}

// keepaliveRetryable 报告该错误是否值得在窗口内重试。
//
// 瞬时错误：429（ErrSoftRate）、5xx（ErrServer）、上游满载（ErrUpstreamBusy）
// 以及任何非 *upstream.Error（网络层/超时，传输失败几乎都是抖动）。
// 12153（ErrSessionDead）是终态——重试只会白白累计连续计数、一次窗口就能把
// 账号误杀；其余 4xx/业务错误重试无意义。
func keepaliveRetryable(err error) bool {
	var ue *upstream.Error
	if !errors.As(err, &ue) {
		return true
	}
	switch ue.Kind {
	case upstream.ErrSoftRate, upstream.ErrServer, upstream.ErrUpstreamBusy, upstream.ErrWafBlock:
		return true
	}
	return false
}

// keepaliveWindowPlan 计算某保活窗口的账号计划（按计划时点升序）。
// 门控与 RunKeepaliveNow 一致：禁用号（除非 include_disabled_in_tasks）、
// 无 refresh token 的跳号。
//
// 错峰规则（2026-12-20 业务要求「错峰要大于一分钟」）：
//   - 顺序由哈希决定（不跟 UID 序）；
//   - 相邻两个账号的计划时点间隔 > 1 分钟（keepaliveMinSlotGap = 61s），
//     用「等距骨架 + 每格内哈希抖动」保证——抖动上限 = 步长 − 61s，所以任意
//     相邻间隔 ≥ 61s；
//   - 账号数装不下时（n × 61s > 配置窗口）自动把实际跨度撑到 n × 61s，
//     而不是把间隔压回 1 分钟内；
//   - 0 = 不分散（全部落在窗口起点，顺序仍由哈希决定）。
func (s *Scheduler) keepaliveWindowPlan(start time.Time) []keepaliveSlot {
	if s.cfg.Pool == nil {
		return nil
	}
	spread := s.keepaliveSpread()
	includeDisabled := s.includeDisabledInTasks()
	type cand struct {
		uid  string
		nick string
		off  uint64
		ord  uint64
	}
	var cands []cand
	for _, st := range s.cfg.Pool.List() {
		if st.Disabled && !includeDisabled {
			continue
		}
		a := s.cfg.Pool.AuthByUID(st.UID)
		if a == nil || a.RefreshTokenValue() == "" {
			continue
		}
		off, ord := keepaliveKey(st.UID, start, start.Hour())
		cands = append(cands, cand{uid: st.UID, nick: st.Nickname, off: off, ord: ord})
	}
	if len(cands) == 0 {
		return nil
	}
	// 顺序：哈希序（每天每窗口不同），不是 UID 序。
	sort.SliceStable(cands, func(i, j int) bool { return cands[i].ord < cands[j].ord })

	out := make([]keepaliveSlot, len(cands))
	if spread <= 0 {
		for i, c := range cands {
			out[i] = keepaliveSlot{uid: c.uid, nick: c.nick, at: start, order: c.ord}
		}
		return out
	}

	n := len(cands)
	span := spread
	if need := time.Duration(n) * keepaliveMinSlotGap; span < need {
		span = need // 账号太密：撑开实际跨度，保证每号间隔仍 > 1 分钟
	}
	step := span / time.Duration(n)
	jitterSpan := step - keepaliveMinSlotGap // ≥ 0，因为 span ≥ n×keepaliveMinSlotGap
	for i, c := range cands {
		offset := time.Duration(i) * step
		if jitterSpan > 0 {
			offset += time.Duration(c.off % uint64(jitterSpan))
		}
		out[i] = keepaliveSlot{uid: c.uid, nick: c.nick, at: start.Add(offset), order: c.ord}
	}
	return out
}

// runKeepaliveWindow 执行一个保活窗口：先按到期节奏筛出需要续期的账号，
// 再按计划时点逐个刷新，瞬时失败按退避重试。
// 同一时刻只允许一个窗口在跑（TryLock）——重叠窗口直接跳过。
func (s *Scheduler) runKeepaliveWindow(ctx context.Context, start time.Time) {
	if s.cfg.Pool == nil || s.cfg.Upstream == nil {
		return
	}
	if !s.keepaliveRun.TryLock() {
		log.Printf("keepalive 窗口 %s: 上一轮仍在执行，跳过本轮", start.Format("15:04"))
		return
	}
	defer s.keepaliveRun.Unlock()

	all := s.keepaliveWindowPlan(start)
	if len(all) == 0 {
		return
	}
	tag := "keepalive 窗口"
	if s.isKeepaliveCheckHour(start.Hour()) {
		tag = "keepalive 检查轮" // 每天最后一小时（23 点）的追加检查
	}
	// 到期筛选：窗口仍逐号「检查」，但只有到达约 24h 续期时点的账号才真正 refresh。
	// 未到期账号保持原 token（不轮换、不消耗 RT），下一窗口到期后再刷。
	now := time.Now()
	queue := make([]keepaliveSlot, 0, len(all))
	for _, sl := range all {
		if a := s.cfg.Pool.AuthByUID(sl.uid); a != nil && keepaliveDue(a, now) {
			queue = append(queue, sl)
		}
	}
	if len(queue) == 0 {
		log.Printf("%s %s: %d 个账号均未到 24h 续期时点，本轮只检查不刷新",
			tag, start.Format("15:04"), len(all))
		return
	}
	log.Printf("%s %s: %d/%d 个账号到期错峰刷新，最晚 %s",
		tag, start.Format("15:04"), len(queue), len(all), queue[len(queue)-1].at.Format("15:04"))

	var last time.Time
	for len(queue) > 0 {
		sort.SliceStable(queue, func(i, j int) bool {
			if !queue[i].at.Equal(queue[j].at) {
				return queue[i].at.Before(queue[j].at)
			}
			return queue[i].order < queue[j].order
		})
		sl := queue[0]
		queue = queue[1:]

		if !waitUntil(ctx, sl.at) {
			return
		}
		if !last.IsZero() {
			if !waitUntil(ctx, last.Add(keepaliveGap())) {
				return
			}
		}
		st, ok := s.cfg.Pool.Status(sl.uid)
		if !ok {
			continue
		}
		// 执行前复核到期：计划生成到本槽位之间可能已被手动「全部保活」刷新过
		// （或窗口跨度数十分钟），已到期的才刷，避免短时间内重复轮换 RT。
		if a := s.cfg.Pool.AuthByUID(sl.uid); a == nil || !keepaliveDue(a, time.Now()) {
			continue
		}
		last = time.Now()
		err := s.keepaliveOne(st)
		if err == nil {
			continue
		}
		label := logfmt.Label(sl.uid, sl.nick)
		// 预算：已失败 attempt 次，还可重试 len(keepaliveRetryDelays)-attempt 次。
		if !keepaliveRetryable(err) || sl.attempt >= len(keepaliveRetryDelays) {
			log.Printf("keepalive %s: %v", label, err)
			continue
		}
		delay := keepaliveBackoff(sl.attempt)
		var ue *upstream.Error
		if errors.As(err, &ue) && ue.RetryAfter > delay {
			// 上游明示等待时长（Retry-After）优先，长于本地退避时照它等。
			delay = ue.RetryAfter
		}
		next := time.Now().Add(delay)
		log.Printf("keepalive %s: %v（%s 后重试）", label, err, delay.Round(time.Second))
		queue = append(queue, keepaliveSlot{uid: sl.uid, nick: sl.nick, at: next, attempt: sl.attempt + 1, order: sl.order})
	}
}

// keepaliveOne 单账号刷新 token + 落盘 + 12153 连续计数。
// RunKeepaliveNow（手动全量）与保活窗口共用，避免两条路径门控/计数漂移。
func (s *Scheduler) keepaliveOne(st pool.Status) error {
	a := s.cfg.Pool.AuthByUID(st.UID)
	if a == nil || a.RefreshTokenValue() == "" {
		return nil
	}
	if err := s.cfg.Upstream.RefreshToken(a); err != nil {
		var ue *upstream.Error
		if errors.As(err, &ue) && ue.Kind == upstream.ErrSessionDead && !st.Disabled {
			if s.cfg.Pool.NoteSessionDead(st.UID) {
				log.Printf("keepalive %s: 连续 %d 次 12153 session dead — 禁用",
					logfmt.Label(st.UID, st.Nickname), pool.SessionDeadThreshold())
			}
		}
		return err
	}
	s.cfg.Pool.ClearSessionDead(st.UID) // 刷新成功清误判计数，失败不该累计
	if err := a.SaveAtomic(); err != nil {
		log.Printf("keepalive %s save: %v", logfmt.Label(st.UID, st.Nickname), err)
	}
	return nil
}
