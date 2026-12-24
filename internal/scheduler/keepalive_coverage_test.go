// keepalive_coverage_test.go 钉住保活检查窗口的覆盖保证（2026-12-20 业务要求）：
//
//	① 每日至少 4 个检查窗口；
//	② 每天最后一小时（23 点）追加一次复核轮；
//	③ 配置不足时按锚点补齐实际执行时点，用户配置本身不改写（面板回显原值）。
//
// 2026-12-24 起窗口内每个账号按约 24h 到期节奏才真正续期（keepaliveDue）。
package scheduler

import (
	"reflect"
	"testing"
	"time"
)

// TestEnsureKeepaliveCoverageDefaultSatisfied 默认五轮（4 次保活 + 23 点检查）已达标。
func TestEnsureKeepaliveCoverageDefaultSatisfied(t *testing.T) {
	eff, added := EnsureKeepaliveCoverage(defaultKeepaliveHours)
	if len(added) != 0 {
		t.Errorf("默认配置不应需要补齐，added=%v", added)
	}
	if want := []int{2, 10, 16, 20, 23}; !reflect.DeepEqual(eff, want) {
		t.Errorf("effective=%v want %v", eff, want)
	}
	if c := measureKeepaliveCoverage(eff); !c.satisfied() {
		t.Errorf("覆盖未达标：%+v", c)
	}
}

// TestEnsureKeepaliveCoverageFillsLegacySingleRound 旧配置 [22]（每天一轮）
// 补到 4 轮并按最后一小时追加 23 点检查。
func TestEnsureKeepaliveCoverageFillsLegacySingleRound(t *testing.T) {
	eff, added := EnsureKeepaliveCoverage([]int{22})
	if want := []int{2, 10, 16, 22, 23}; !reflect.DeepEqual(eff, want) {
		t.Errorf("effective=%v want %v（added=%v）", eff, want, added)
	}
	if len(added) == 0 {
		t.Error("未达标的配置必须报告补齐了哪些小时")
	}
	if c := measureKeepaliveCoverage(eff); !c.satisfied() {
		t.Errorf("覆盖未达标：%+v", c)
	}
}

// TestEnsureKeepaliveCoverageAddsLastHourCheck 已有 4 轮但不含 23 点 → 追加 23 点检查。
func TestEnsureKeepaliveCoverageAddsLastHourCheck(t *testing.T) {
	eff, added := EnsureKeepaliveCoverage([]int{2, 8, 14, 20})
	if want := []int{23}; !reflect.DeepEqual(added, want) {
		t.Errorf("added=%v want %v", added, want)
	}
	if want := []int{2, 8, 14, 20, 23}; !reflect.DeepEqual(eff, want) {
		t.Errorf("effective=%v want %v", eff, want)
	}
}

// TestEnsureKeepaliveCoverageKeepsSatisfyingConfig 已达标（4 轮且含 23）原样保留。
func TestEnsureKeepaliveCoverageKeepsSatisfyingConfig(t *testing.T) {
	in := []int{2, 10, 20, 23}
	eff, added := EnsureKeepaliveCoverage(in)
	if len(added) != 0 {
		t.Errorf("已达标配置不应被补齐，added=%v", added)
	}
	if !reflect.DeepEqual(eff, in) {
		t.Errorf("effective=%v want %v", eff, in)
	}
}

// TestEnsureKeepaliveCoverageNormalizesAndAlwaysSatisfies 去重/过滤/排序，
// 任意输入都返回达标结果。
func TestEnsureKeepaliveCoverageNormalizesAndAlwaysSatisfies(t *testing.T) {
	if eff, _ := EnsureKeepaliveCoverage([]int{22, 22, 25, -1}); !reflect.DeepEqual(eff, []int{2, 10, 16, 22, 23}) {
		t.Errorf("dedupe/filter effective=%v", eff)
	}
	for _, in := range [][]int{nil, {}, {0}, {1}, {5}, {23}, {12, 13}, {18, 19, 20, 21}, {2, 8, 14, 20}} {
		eff, _ := EnsureKeepaliveCoverage(in)
		if c := measureKeepaliveCoverage(eff); !c.satisfied() {
			t.Errorf("输入 %v → effective %v 覆盖未达标：%+v", in, eff, c)
		}
	}
}

// TestSchedulerExposesEffectiveKeepaliveHours New 后能读到补齐后的实际时点，
// 用户配置保持原样；nextWake 按实际时点排程。
func TestSchedulerExposesEffectiveKeepaliveHours(t *testing.T) {
	s := New(Config{CheckinHours: []int{9}, KeepaliveHours: []int{22},
		TravelDisabled: true, ActivityDisabled: true, BlackcatDisabled: true, GrowthDisabled: true})
	want := []int{2, 10, 16, 22, 23}
	if got := s.EffectiveKeepaliveHours(); !reflect.DeepEqual(got, want) {
		t.Errorf("effective=%v want %v", got, want)
	}
	if !reflect.DeepEqual(s.cfg.KeepaliveHours, []int{22}) {
		t.Errorf("用户配置被改写：%v", s.cfg.KeepaliveHours)
	}
	// 00:10 唤醒：签到禁用 → 下一个保活是补齐后的锚点 02:00（不是等 22:00）
	s2 := New(Config{CheckinDisabled: true, KeepaliveHours: []int{22},
		TravelDisabled: true, ActivityDisabled: true, BlackcatDisabled: true, GrowthDisabled: true})
	at, kinds := s2.nextWake(time.Date(2026, 12, 20, 0, 10, 0, 0, time.Local))
	if wantAt := time.Date(2026, 12, 20, 2, 0, 0, 0, time.Local); !at.Equal(wantAt) {
		t.Errorf("next=%v want %v（补齐后的保活锚点 02:00）", at, wantAt)
	}
	if len(kinds) != 1 || kinds[0] != taskKeepalive {
		t.Errorf("kinds=%v want [keepalive]", kinds)
	}
}

// TestReconfigureRefreshesKeepaliveCoverage 热改 keepalive_hours 后实际时点同步补齐。
func TestReconfigureRefreshesKeepaliveCoverage(t *testing.T) {
	s := New(Config{})
	s.Reconfigure(nil, nil, nil, []int{5}, nil, nil,
		false, false, false, false, false, false)
	if got, want := s.EffectiveKeepaliveHours(), []int{2, 5, 10, 16, 23}; !reflect.DeepEqual(got, want) {
		t.Errorf("effective=%v want %v", got, want)
	}
}

// TestKeepaliveCheckHour 23 点是最后一小时检查轮；其余小时不是。
func TestKeepaliveCheckHour(t *testing.T) {
	s := New(Config{})
	if !s.isKeepaliveCheckHour(23) {
		t.Error("23 点应为最后一小时检查轮")
	}
	if s.isKeepaliveCheckHour(22) || s.isKeepaliveCheckHour(2) {
		t.Error("非 23 点不应标记为检查轮")
	}
}
