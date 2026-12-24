// keepalive_window_test.go 钉住保活错峰 + 重试的行为（2026-12 线上大量 429）：
//
//	① 窗口内每号一个确定性偏移（同窗口重启不重抽、跨天必变），顺序不跟 UID 序；
//	② 瞬时错误（429/5xx/网络）窗口内按退避重试；12153 等终态错误不重试；
//	③ 账号门控与 RunKeepaliveNow 一致（禁用跳过、无 RT 跳过、include_disabled 覆盖）；
//	④ 保活窗口不阻塞主循环（与签到窗口同口径）。
package scheduler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

// fastKeepalive 关闭账号间节流并把重试退避压到毫秒级，测试不白等。
func fastKeepalive(t *testing.T) {
	t.Helper()
	oldMin, oldMax := keepaliveAccountGapMin, keepaliveAccountGapMax
	oldDelays := keepaliveRetryDelays
	keepaliveAccountGapMin, keepaliveAccountGapMax = 0, 0
	keepaliveRetryDelays = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}
	t.Cleanup(func() {
		keepaliveAccountGapMin, keepaliveAccountGapMax = oldMin, oldMax
		keepaliveRetryDelays = oldDelays
	})
}

func addKeepaliveAuth(p *pool.Pool, uid string) {
	p.Add(&auth.Auth{UID: uid, AccessToken: "at", RefreshToken: "rt", ExpiresAt: 9999999999})
}

// TestKeepaliveWindowPlanGates 门控与 RunKeepaliveNow 一致：禁用号默认跳过，
// include_disabled_in_tasks 打开后包含；无 RT 的号跳过；企业版/国际版照常续期。
func TestKeepaliveWindowPlanGates(t *testing.T) {
	p := pool.New("")
	addKeepaliveAuth(p, "u1")
	addKeepaliveAuth(p, "u2")
	p.Add(&auth.Auth{UID: "u3", AccessToken: "at", ExpiresAt: 9999999999}) // 无 RT
	p.Add(&auth.Auth{UID: "u4", AccessToken: "at", RefreshToken: "rt", ExpiresAt: 9999999999, EnterpriseID: "e1"})
	p.Add(&auth.Auth{UID: "u5", AccessToken: "at", RefreshToken: "rt", ExpiresAt: 9999999999, Domain: "www.workbuddy.ai"})
	p.Disable("u2", "manual")
	s := New(Config{Pool: p})

	uids := func(plan []keepaliveSlot) []string {
		var out []string
		for _, sl := range plan {
			out = append(out, sl.uid)
		}
		sort.Strings(out)
		return out
	}
	got := uids(s.keepaliveWindowPlan(time.Now()))
	if want := []string{"u1", "u4", "u5"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("plan uids=%v want %v", got, want)
	}
	s.SetIncludeDisabledInTasks(true)
	got = uids(s.keepaliveWindowPlan(time.Now()))
	if want := []string{"u1", "u2", "u4", "u5"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("include_disabled plan uids=%v want %v", got, want)
	}
}

// TestKeepaliveWindowPlanDeterministicPerDay 同一 (uid, 日期, 窗口) 偏移确定；
// 跨天必须变化（每天同一秒是机器指纹，也会固定撞同一个限流窗口）。
func TestKeepaliveWindowPlanDeterministicPerDay(t *testing.T) {
	p := pool.New("")
	for _, uid := range []string{"u1", "u2", "u3"} {
		addKeepaliveAuth(p, uid)
	}
	s := New(Config{Pool: p})
	s.SetKeepaliveSpread(30 * time.Minute)
	start := time.Date(2026, 12, 20, 22, 0, 0, 0, time.Local)

	a := s.keepaliveWindowPlan(start)
	b := s.keepaliveWindowPlan(start)
	if len(a) != 3 {
		t.Fatalf("plan len=%d want 3", len(a))
	}
	for i := range a {
		if a[i].uid != b[i].uid || !a[i].at.Equal(b[i].at) {
			t.Fatalf("重启后计划漂移：%v vs %v", a[i], b[i])
		}
		if a[i].at.Before(start) || !a[i].at.Before(start.Add(30*time.Minute)) {
			t.Fatalf("slot %v 越出窗口 [%v, %v)", a[i].at, start, start.Add(30*time.Minute))
		}
	}

	c := s.keepaliveWindowPlan(start.AddDate(0, 0, 1))
	same := len(c) == len(a)
	if same {
		for i := range c {
			if !c[i].at.Equal(a[i].at) {
				same = false
				break
			}
		}
	}
	if same {
		t.Fatalf("次日计划与当日完全相同，缺少日间抖动: %+v", c)
	}
}

// TestKeepaliveWindowPlanOrderNotUID 同一时点时顺序由哈希决定，不跟 UID 序。
func TestKeepaliveWindowPlanOrderNotUID(t *testing.T) {
	uids := []string{"u01", "u02", "u03", "u04", "u05", "u06", "u07", "u08"}
	p := pool.New("")
	for _, uid := range uids {
		addKeepaliveAuth(p, uid)
	}
	s := New(Config{Pool: p}) // spread=0：全部同一时刻，只剩排序可区分

	plan := s.keepaliveWindowPlan(time.Date(2026, 12, 20, 22, 0, 0, 0, time.Local))
	var got []string
	for _, sl := range plan {
		got = append(got, sl.uid)
	}
	want := append([]string(nil), uids...)
	sort.Strings(want)
	if reflect.DeepEqual(got, want) {
		t.Fatalf("保活顺序等于 UID 序: %v", got)
	}
}

// TestKeepaliveWindowRetriesSoftRate 429 是瞬时错误：窗口内按退避重试，
// 重试成功则账号拿到新 token、不被禁用、不累计 session dead。
func TestKeepaliveWindowRetriesSoftRate(t *testing.T) {
	fastKeepalive(t)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/v2/plugin/auth/token/refresh") {
			http.NotFound(w, r)
			return
		}
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			w.Write([]byte(`{"error_msg":"Too Many Requests"}`))
			return
		}
		w.Write([]byte(`{"code":0,"data":{"accessToken":"new-at","refreshToken":"new-rt","expiresIn":3600}}`))
	}))
	defer srv.Close()

	p := pool.New("")
	a := &auth.Auth{UID: "u1", AccessToken: "old", RefreshToken: "rt", ExpiresAt: 1}
	p.Add(a)
	up := &upstream.Client{HTTP: srv.Client(), ChatBaseCN: srv.URL, BillingBaseCN: srv.URL}
	s := New(Config{Pool: p, Upstream: up})

	s.runKeepaliveWindow(context.Background(), time.Now())

	if got := calls.Load(); got != 2 {
		t.Fatalf("refresh calls=%d want 2（首次 429 + 重试 1 次）", got)
	}
	if a.AccessToken != "new-at" || a.RefreshToken != "new-rt" {
		t.Fatalf("token 未更新: %+v", a)
	}
	st, _ := p.Status("u1")
	if st.Disabled {
		t.Fatalf("瞬时 429 不得禁用账号: %+v", st)
	}
}

// TestKeepaliveWindowRetryExhausted 连续瞬时错误重试到上限后停止，且不禁用账号。
func TestKeepaliveWindowRetryExhausted(t *testing.T) {
	fastKeepalive(t)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
		w.Write([]byte(`boom`))
	}))
	defer srv.Close()

	p := pool.New("")
	p.Add(&auth.Auth{UID: "u1", AccessToken: "old", RefreshToken: "rt", ExpiresAt: 1})
	up := &upstream.Client{HTTP: srv.Client(), ChatBaseCN: srv.URL, BillingBaseCN: srv.URL}
	s := New(Config{Pool: p, Upstream: up})

	s.runKeepaliveWindow(context.Background(), time.Now())

	if got, want := calls.Load(), int32(1+len(keepaliveRetryDelays)); got != want {
		t.Fatalf("refresh calls=%d want %d（1 次首试 + %d 次重试）", got, want, len(keepaliveRetryDelays))
	}
	if st, _ := p.Status("u1"); st.Disabled {
		t.Fatalf("5xx 不得禁用账号: %+v", st)
	}
}

// TestKeepaliveWindowSessionDeadNotRetried 12153 是终态错误：窗口内不重试
// （否则一次窗口就能凑满 3 次阈值把账号误杀），每个窗口只计 1 次。
func TestKeepaliveWindowSessionDeadNotRetried(t *testing.T) {
	fastKeepalive(t)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte(`{"code":12153,"msg":"Offline user session not found"}`))
	}))
	defer srv.Close()

	p := pool.New("")
	p.Add(&auth.Auth{UID: "u1", AccessToken: "old", RefreshToken: "rt", ExpiresAt: 1})
	up := &upstream.Client{HTTP: srv.Client(), ChatBaseCN: srv.URL, BillingBaseCN: srv.URL}
	s := New(Config{Pool: p, Upstream: up})

	s.runKeepaliveWindow(context.Background(), time.Now())
	if got := calls.Load(); got != 1 {
		t.Fatalf("12153 不应在窗口内重试: calls=%d want 1", got)
	}
	if st, _ := p.Status("u1"); st.Disabled {
		t.Fatalf("第 1 次 12153 不应禁用: %+v", st)
	}
	s.runKeepaliveWindow(context.Background(), time.Now())
	s.runKeepaliveWindow(context.Background(), time.Now())
	if calls.Load() != 3 {
		t.Fatalf("三次窗口 calls=%d want 3（每窗口恰好 1 次）", calls.Load())
	}
	if st, _ := p.Status("u1"); !st.Disabled {
		t.Fatalf("连续 3 个窗口 12153 应禁用: %+v", st)
	}
}

// TestKeepaliveWindowStopsOnCancel ctx 取消后不再发起刷新，不等错峰睡满。
func TestKeepaliveWindowStopsOnCancel(t *testing.T) {
	fastKeepalive(t)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Write([]byte(`{"code":0,"data":{"accessToken":"new","expiresIn":3600}}`))
	}))
	defer srv.Close()

	p := pool.New("")
	addKeepaliveAuth(p, "u1")
	up := &upstream.Client{HTTP: srv.Client(), ChatBaseCN: srv.URL, BillingBaseCN: srv.URL}
	s := New(Config{Pool: p, Upstream: up})
	s.SetKeepaliveSpread(time.Hour)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s.runKeepaliveWindow(ctx, time.Now())
	if calls.Load() != 0 {
		t.Fatalf("已取消窗口仍发起刷新: calls=%d", calls.Load())
	}
}

// TestRunBatchDoesNotWaitForKeepaliveWindow 保活窗口错峰到数十分钟，runBatch
// 不得等它——否则主循环算下一个唤醒时点，同日的其它整点会被整个放过。
func TestRunBatchDoesNotWaitForKeepaliveWindow(t *testing.T) {
	fastKeepalive(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"code":0,"data":{"accessToken":"new","expiresIn":3600}}`))
	}))
	defer srv.Close()

	p := pool.New("")
	addKeepaliveAuth(p, "u1")
	up := &upstream.Client{HTTP: srv.Client(), ChatBaseCN: srv.URL, BillingBaseCN: srv.URL}
	s := New(Config{Pool: p, Upstream: up})
	s.SetKeepaliveSpread(time.Hour)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		s.runBatch(ctx, time.Now(), []taskKind{taskKeepalive})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		cancel()
		t.Fatal("runBatch 被保活窗口阻塞（会把后续时点一起拖住）")
	}
	cancel()
	s.keepaliveWg.Wait()
}

// TestKeepaliveWindowPlanSpacingOverOneMinute 同一窗口内相邻两号的计划时点间隔
// 必须大于 1 分钟（「错峰要大于一分钟」），且仍落在配置窗口内。
func TestKeepaliveWindowPlanSpacingOverOneMinute(t *testing.T) {
	uids := []string{"u01", "u02", "u03", "u04", "u05", "u06", "u07", "u08"}
	p := pool.New("")
	for _, uid := range uids {
		addKeepaliveAuth(p, uid)
	}
	s := New(Config{Pool: p})
	s.SetKeepaliveSpread(60 * time.Minute)
	start := time.Date(2026, 12, 20, 22, 0, 0, 0, time.Local)

	plan := s.keepaliveWindowPlan(start)
	if len(plan) != 8 {
		t.Fatalf("plan len=%d want 8", len(plan))
	}
	for i := 1; i < len(plan); i++ {
		if gap := plan[i].at.Sub(plan[i-1].at); gap <= time.Minute {
			t.Fatalf("相邻间隔 %v 不大于 1 分钟（第 %d/%d 个：%v → %v）",
				gap, i, i+1, plan[i-1].at.Format("15:04:05"), plan[i].at.Format("15:04:05"))
		}
	}
	if last := plan[len(plan)-1].at; last.After(start.Add(60 * time.Minute)) {
		t.Fatalf("最晚 %v 超出 60 分钟窗口", last.Format("15:04:05"))
	}
}

// TestKeepaliveWindowPlanSpacingExtendsTinySpread 配置窗口装不下「每号 >1 分钟」时
// 自动把实际跨度撑开（宁可超过配置窗口，也不允许相邻间隔回落到 1 分钟内）。
func TestKeepaliveWindowPlanSpacingExtendsTinySpread(t *testing.T) {
	p := pool.New("")
	for _, uid := range []string{"u01", "u02", "u03", "u04", "u05"} {
		addKeepaliveAuth(p, uid)
	}
	s := New(Config{Pool: p})
	s.SetKeepaliveSpread(2 * time.Minute) // 5 号 × 61s = 5m5s > 2m
	start := time.Date(2026, 12, 20, 22, 0, 0, 0, time.Local)

	plan := s.keepaliveWindowPlan(start)
	if len(plan) != 5 {
		t.Fatalf("plan len=%d want 5", len(plan))
	}
	for i := 1; i < len(plan); i++ {
		if gap := plan[i].at.Sub(plan[i-1].at); gap <= time.Minute {
			t.Fatalf("相邻间隔 %v 不大于 1 分钟（第 %d/%d 个）", gap, i, i+1)
		}
	}
	if span := plan[len(plan)-1].at.Sub(start); span > 5*time.Minute+5*time.Second {
		t.Fatalf("跨度 %v 超出自适应上限（5×61s）", span)
	}
}

// TestKeepaliveDue 约 24h 官方节奏：22h50m–23h00m 后到期（保证每天命中窗口）；
// access/refresh token 剩余不足 24h 或上次刷新未知立即到期。
func TestKeepaliveDue(t *testing.T) {
	now := time.Now()
	far := now.Add(20 * 24 * time.Hour).Unix()
	cases := []struct {
		name string
		a    *auth.Auth
		want bool
	}{
		{"未到22h50m不刷", &auth.Auth{UID: "u1", ExpiresAt: far, RefreshExpiresAt: far, LastRefreshTime: now.Add(-22 * time.Hour).Unix()}, false},
		{"满23h+抖动后到期", &auth.Auth{UID: "u1", ExpiresAt: far, RefreshExpiresAt: far, LastRefreshTime: now.Add(-23*time.Hour - 10*time.Minute).Unix()}, true},
		{"access临期提前刷", &auth.Auth{UID: "u1", ExpiresAt: now.Add(23 * time.Hour).Unix(), RefreshExpiresAt: far, LastRefreshTime: now.Add(-time.Hour).Unix()}, true},
		{"refresh临期提前刷", &auth.Auth{UID: "u1", ExpiresAt: far, RefreshExpiresAt: now.Add(23 * time.Hour).Unix(), LastRefreshTime: now.Add(-time.Hour).Unix()}, true},
		{"上次刷新未知视为到期", &auth.Auth{UID: "u1", ExpiresAt: far, RefreshExpiresAt: far}, true},
	}
	for _, c := range cases {
		if got := keepaliveDue(c.a, now); got != c.want {
			t.Errorf("%s: keepaliveDue=%v want %v", c.name, got, c.want)
		}
	}
}

// TestKeepaliveWindowSkipsNotDue 窗口保留检查，但未到 24h 续期时点的账号不刷新；
// 到期刷过一次后，紧接着的下一窗口不再重复刷新（一天多轮窗口 ≠ 多轮续期）。
func TestKeepaliveWindowSkipsNotDue(t *testing.T) {
	fastKeepalive(t)
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Write([]byte(`{"code":0,"data":{"accessToken":"new-at","refreshToken":"new-rt","expiresIn":2419200,"refreshExpiresIn":2591999}}`))
	}))
	defer srv.Close()

	now := time.Now()
	p := pool.New("")
	a := &auth.Auth{
		UID:              "u1",
		AccessToken:      "old",
		RefreshToken:     "rt",
		ExpiresAt:        now.Add(20 * 24 * time.Hour).Unix(),
		RefreshExpiresAt: now.Add(25 * 24 * time.Hour).Unix(),
		LastRefreshTime:  now.Add(-2 * time.Hour).Unix(),
	}
	p.Add(a)
	up := &upstream.Client{HTTP: srv.Client(), ChatBaseCN: srv.URL, BillingBaseCN: srv.URL}
	s := New(Config{Pool: p, Upstream: up})

	// 未到期：只检查不刷新。
	s.runKeepaliveWindow(context.Background(), now)
	if got := calls.Load(); got != 0 {
		t.Fatalf("未到期不应刷新: calls=%d", got)
	}
	// 到期（距上次 25h）：刷新一次。
	a.LastRefreshTime = now.Add(-25 * time.Hour).Unix()
	s.runKeepaliveWindow(context.Background(), now)
	if got := calls.Load(); got != 1 {
		t.Fatalf("到期应刷新一次: calls=%d", got)
	}
	// 刚刷新成功 → 后续窗口（23 点/02 点等）不再重复轮换 RT。
	s.runKeepaliveWindow(context.Background(), now)
	s.runKeepaliveWindow(context.Background(), now)
	if got := calls.Load(); got != 1 {
		t.Fatalf("刚刷新成功后应跳过后续窗口: calls=%d", got)
	}
}

// TestRunKeepaliveNowForcesEvenWhenNotDue 手动「全部保活」仍强制刷新（不受到期判断限制）。
func TestRunKeepaliveNowForcesEvenWhenNotDue(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Write([]byte(`{"code":0,"data":{"accessToken":"new","refreshToken":"newrt","expiresIn":2419200,"refreshExpiresIn":2591999}}`))
	}))
	defer srv.Close()

	now := time.Now()
	p := pool.New("")
	p.Add(&auth.Auth{UID: "u1", AccessToken: "old", RefreshToken: "rt",
		ExpiresAt: now.Add(20 * 24 * time.Hour).Unix(), RefreshExpiresAt: now.Add(25 * 24 * time.Hour).Unix(),
		LastRefreshTime: now.Unix()})
	up := &upstream.Client{HTTP: srv.Client(), ChatBaseCN: srv.URL, BillingBaseCN: srv.URL}
	s := New(Config{Pool: p, Upstream: up})
	s.RunKeepaliveNow()
	if got := calls.Load(); got != 1 {
		t.Fatalf("手动全量保活应强制刷新: calls=%d", got)
	}
}
