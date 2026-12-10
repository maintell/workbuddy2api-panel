// checkin_coverage_test.go 钉住签到轮次的覆盖保证（2026-12-10 业务要求）：
//
//	① 前十二小时（00:00–12:00）至少 2 次签到；
//	② 后十二小时（12:00–24:00）至少 2 次签到；
//	③ 最后六小时（18:00–24:00）至少 2 次「检查是否已签到」（复核轮）。
//
// 覆盖不足时按锚点补齐实际执行时点，用户配置本身不改写（面板回显用原值）。
package scheduler

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

// TestEnsureCheckinCoverageDefaultSatisfied 默认四轮本身已达标，不补任何时点。
func TestEnsureCheckinCoverageDefaultSatisfied(t *testing.T) {
	eff, added := EnsureCheckinCoverage(defaultCheckinHours)
	if len(added) != 0 {
		t.Errorf("默认配置不应需要补齐，added=%v", added)
	}
	if !reflect.DeepEqual(eff, []int{2, 10, 20, 23}) {
		t.Errorf("effective=%v want [2 10 20 23]", eff)
	}
	c := measureCheckinCoverage(eff)
	if !c.satisfied() {
		t.Errorf("覆盖未达标：%+v", c)
	}
}

// TestEnsureCheckinCoverageFillsLegacyTwoRounds 旧的 [9 21] 配置：
// 前十二小时只有 1 轮、最后六小时只有 1 轮 → 各补 1 轮。
func TestEnsureCheckinCoverageFillsLegacyTwoRounds(t *testing.T) {
	eff, added := EnsureCheckinCoverage([]int{9, 21})
	if want := []int{2, 20}; !reflect.DeepEqual(added, want) {
		t.Errorf("added=%v want %v", added, want)
	}
	if want := []int{2, 9, 20, 21}; !reflect.DeepEqual(eff, want) {
		t.Errorf("effective=%v want %v", eff, want)
	}
}

// TestEnsureCheckinCoverageFillsEmptyFirstHalf 只配一个后半天时点：
// 前十二小时 0 轮要补 2 轮，最后六小时补 1 轮。
func TestEnsureCheckinCoverageFillsEmptyFirstHalf(t *testing.T) {
	eff, _ := EnsureCheckinCoverage([]int{21})
	c := measureCheckinCoverage(eff)
	if !c.satisfied() {
		t.Errorf("覆盖未达标：%+v（effective=%v）", c, eff)
	}
	if c.FirstHalf < checkinFirstHalfNeed || c.LastSix < checkinLastSixNeed {
		t.Errorf("覆盖不足：%+v effective=%v", c, eff)
	}
}

// TestEnsureCheckinCoverageKeepsSatisfyingConfig 已达标配置原样保留（只做规范化）。
func TestEnsureCheckinCoverageKeepsSatisfyingConfig(t *testing.T) {
	in := []int{1, 3, 18, 19}
	eff, added := EnsureCheckinCoverage(in)
	if len(added) != 0 {
		t.Errorf("已达标配置不应被补齐，added=%v", added)
	}
	if !reflect.DeepEqual(eff, in) {
		t.Errorf("effective=%v want %v", eff, in)
	}
}

// TestEnsureCheckinCoverageNormalizes 去重 + 滤非法值 + 排序。
func TestEnsureCheckinCoverageNormalizes(t *testing.T) {
	eff, _ := EnsureCheckinCoverage([]int{21, 9, 9, 25, -1})
	if want := []int{2, 9, 20, 21}; !reflect.DeepEqual(eff, want) {
		t.Errorf("effective=%v want %v", eff, want)
	}
}

// TestEnsureCheckinCoverageAlwaysSatisfies 任意输入都必须返回达标结果。
func TestEnsureCheckinCoverageAlwaysSatisfies(t *testing.T) {
	cases := [][]int{
		nil, {}, {0}, {23}, {12}, {12, 13}, {18}, {19, 20, 21},
		{9, 21}, {9}, {21}, {0, 1, 2, 3}, {13, 14, 15, 16, 17},
	}
	for _, in := range cases {
		eff, _ := EnsureCheckinCoverage(in)
		if c := measureCheckinCoverage(eff); !c.satisfied() {
			t.Errorf("输入 %v → effective %v 覆盖未达标：%+v", in, eff, c)
		}
	}
}

// TestCheckinVerifyHours 复核轮 = 最后六小时时点里按升序的前 2 个。
func TestCheckinVerifyHours(t *testing.T) {
	cases := []struct {
		eff  []int
		want []int
	}{
		{[]int{2, 10, 20, 23}, []int{20, 23}},
		{[]int{2, 9, 20, 21}, []int{20, 21}},
		{[]int{2, 10, 13, 14, 19, 22}, []int{19, 22}},
		{[]int{2, 10, 18, 19, 20, 21}, []int{18, 19}}, // 限 2 轮，不给每个后半天时点都做复核
		{[]int{2, 10}, nil},                           // 没有最后六小时的轮次
	}
	for _, tc := range cases {
		got := checkinVerifyHours(tc.eff)
		if len(got) == 0 && len(tc.want) == 0 {
			continue
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("checkinVerifyHours(%v)=%v want %v", tc.eff, got, tc.want)
		}
	}
}

// TestSchedulerExposesEffectiveHours New 后能读到补齐后的实际时点，用户配置保持原样。
func TestSchedulerExposesEffectiveHours(t *testing.T) {
	s := New(Config{CheckinHours: []int{9, 21}})
	if got := s.EffectiveCheckinHours(); !reflect.DeepEqual(got, []int{2, 9, 20, 21}) {
		t.Errorf("effective=%v want [2 9 20 21]", got)
	}
	if !reflect.DeepEqual(s.cfg.CheckinHours, []int{9, 21}) {
		t.Errorf("用户配置被改写：%v", s.cfg.CheckinHours)
	}
}

// TestCheckinPlanVerifyRoundIncludesDoneAccounts 复核轮把「本地已签」的账号也带进
// 计划（标 verify），普通轮仍然跳过——这是「最后六小时两次检查是否已签到」的落点。
func TestCheckinPlanVerifyRoundIncludesDoneAccounts(t *testing.T) {
	p := pool.New("")
	addCheckinAuth(p, "u1")
	addCheckinAuth(p, "u2")
	p.NoteCheckinDone("u1")
	s := New(Config{Pool: p}) // 默认 [2 10 20 23]，复核轮是 20/23

	// 普通轮（10:00）：已签号不进计划。
	plan := s.checkinPlan(time.Date(2026, 12, 10, 10, 0, 0, 0, time.Local))
	if len(plan) != 1 || plan[0].uid != "u2" {
		t.Fatalf("普通轮 plan=%v want 仅 u2", plan)
	}
	if plan[0].verify {
		t.Error("普通轮的槽位不应带 verify")
	}

	// 复核轮（20:00）：已签号以 verify 形式进计划。
	plan = s.checkinPlan(time.Date(2026, 12, 10, 20, 0, 0, 0, time.Local))
	byUID := map[string]checkinSlot{}
	for _, sl := range plan {
		byUID[sl.uid] = sl
	}
	if len(plan) != 2 {
		t.Fatalf("复核轮 plan=%v want 2 个账号", plan)
	}
	if sl, ok := byUID["u1"]; !ok || !sl.verify {
		t.Errorf("已签号 u1 应进复核轮且 verify=true，实际 %+v", byUID["u1"])
	}
	if sl, ok := byUID["u2"]; !ok || sl.verify {
		t.Errorf("未签号 u2 应是普通槽位，实际 %+v", byUID["u2"])
	}
}

// stubVerifyClient 构造只处理 daily-checkin 的假上游，按 uid 决定响应形态。
func stubVerifyClient(t *testing.T, status int, body string, hits *int32) *upstream.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/daily-checkin") {
			atomic.AddInt32(hits, 1)
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
			return
		}
		_, _ = w.Write([]byte(`{"code":0,"data":{}}`))
	}))
	t.Cleanup(srv.Close)
	return &upstream.Client{HTTP: srv.Client(), ChatBaseCN: srv.URL, BillingBaseCN: srv.URL}
}

// TestVerifyCheckinOneKeepsDoneOnError 复核失败（401）不得清掉已签标记：
// 核验失败不等于没签上，清标记会让当天再签一遍。
func TestVerifyCheckinOneKeepsDoneOnError(t *testing.T) {
	var hits int32
	up := stubVerifyClient(t, http.StatusUnauthorized, `<html><center>openresty</center>`, &hits)
	p := pool.New("")
	p.Add(&auth.Auth{UID: "u1", AccessToken: "at", RefreshToken: "rt", ExpiresAt: 9999999999})
	p.NoteCheckinDone("u1")
	s := New(Config{Pool: p, Upstream: up})

	s.verifyCheckinOne(mustStatus(t, p, "u1"))

	if atomic.LoadInt32(&hits) != 1 {
		t.Fatalf("应发起一次核验调用，hits=%d", hits)
	}
	if st := mustStatus(t, p, "u1"); !st.CheckinDone {
		t.Error("核验失败不得清除已签标记")
	}
}

// TestVerifyCheckinOneSilentWhenAlready 上游幂等拒绝（今天已签到）→ 状态一致。
func TestVerifyCheckinOneSilentWhenAlready(t *testing.T) {
	var hits int32
	up := stubVerifyClient(t, http.StatusBadRequest, `{"code":10001,"msg":"今天已签到，请明天再来"}`, &hits)
	p := pool.New("")
	p.Add(&auth.Auth{UID: "u1", AccessToken: "at", RefreshToken: "rt", ExpiresAt: 9999999999})
	p.NoteCheckinDone("u1")
	s := New(Config{Pool: p, Upstream: up})

	s.verifyCheckinOne(mustStatus(t, p, "u1"))

	if atomic.LoadInt32(&hits) != 1 {
		t.Fatalf("hits=%d want 1", hits)
	}
	if st := mustStatus(t, p, "u1"); !st.CheckinDone {
		t.Error("一致场景仍应保持已签")
	}
}

func mustStatus(t *testing.T, p *pool.Pool, uid string) pool.Status {
	t.Helper()
	st, ok := p.Status(uid)
	if !ok {
		t.Fatalf("账号 %s 不在池中", uid)
	}
	return st
}

// TestVerifyQuotaResetsDaily 复核配额每日 2 轮，跨零点重置。
func TestVerifyQuotaResetsDaily(t *testing.T) {
	s := New(Config{})
	day1 := time.Date(2026, 12, 10, 20, 0, 0, 0, time.Local)
	if left := s.verifyQuotaLeft(day1); left != checkinVerifyRoundsPerDay {
		t.Fatalf("初始配额=%d want %d", left, checkinVerifyRoundsPerDay)
	}
	s.noteVerifyRound(day1)
	if left := s.verifyQuotaLeft(day1); left != 1 {
		t.Fatalf("一轮后配额=%d want 1", left)
	}
	s.noteVerifyRound(day1)
	if left := s.verifyQuotaLeft(day1); left != 0 {
		t.Fatalf("两轮后配额=%d want 0", left)
	}
	day2 := day1.AddDate(0, 0, 1)
	if left := s.verifyQuotaLeft(day2); left != checkinVerifyRoundsPerDay {
		t.Fatalf("次日配额=%d want %d", left, checkinVerifyRoundsPerDay)
	}
}

// TestCatchupVerifiesDoneAccountsInLastSixHours 最后六小时配额未满时，
// 补签计划要把「本地已签」的账号带上（verify 槽），白天不这么做。
func TestCatchupVerifiesDoneAccountsInLastSixHours(t *testing.T) {
	p := pool.New("")
	addCheckinAuth(p, "u1")
	p.NoteCheckinDone("u1")
	s := New(Config{Pool: p})

	// 白天（10:00）：已签号不进补签计划。
	if plan := s.catchupPlan(time.Date(2026, 12, 10, 10, 0, 0, 0, time.Local), false); len(plan) != 0 {
		t.Fatalf("白天不应复核已签号：%v", plan)
	}

	// 最后六小时（20:00）：配额未满 → 带上做复核。
	at := time.Date(2026, 12, 10, 20, 0, 0, 0, time.Local)
	plan := s.catchupPlan(at, false)
	if len(plan) != 1 || plan[0].uid != "u1" || !plan[0].verify {
		t.Fatalf("复核轮 plan=%v want 1 个 verify 槽（u1）", plan)
	}

	// 配额用尽后不再复核。
	s.noteVerifyRound(at)
	s.noteVerifyRound(at)
	if plan := s.catchupPlan(at, false); len(plan) != 0 {
		t.Fatalf("配额用尽仍复核：%v", plan)
	}
}

// TestCatchupLastCallStillVerifiesLastCall=true（23 点末班车）同样受最后六小时约束。
func TestCatchupLastCallStillVerifies(t *testing.T) {
	p := pool.New("")
	addCheckinAuth(p, "u1")
	p.NoteCheckinDone("u1")
	s := New(Config{Pool: p})

	at := time.Date(2026, 12, 10, 23, 5, 0, 0, time.Local)
	plan := s.catchupPlan(at, true)
	if len(plan) != 1 || !plan[0].verify {
		t.Fatalf("末班车应带复核槽：%v", plan)
	}
}