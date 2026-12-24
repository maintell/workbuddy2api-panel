package main

import (
	"slices"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

// 老配置（无 cn 段）必须保留内置 CN base（2026-12-24 起为官方桌面端主入口
// www.workbuddy.cn；copilot.tencent.com 只是备选入口）。
func TestCNChatBaseDefaultKeepsBuiltin(t *testing.T) {
	cfg, err := ParseConfig([]byte(`{}`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	up := upstream.New()
	want := "https://www.workbuddy.cn"
	applyCNChatBase(up, cfg)
	if up.ChatBaseCN != want {
		t.Fatalf("ChatBaseCN=%q want builtin %q", up.ChatBaseCN, want)
	}
}

func TestCNChatBaseOverride(t *testing.T) {
	cfg, err := ParseConfig([]byte(`{"cn":{"chat_base":"https://copilot.tencent.com"}}`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	up := upstream.New()
	applyCNChatBase(up, cfg)
	if up.ChatBaseCN != "https://copilot.tencent.com" {
		t.Fatalf("ChatBaseCN=%q want override", up.ChatBaseCN)
	}
	// global base 不受 cn 覆盖影响。
	if up.ChatBaseGlobal != "" {
		t.Fatalf("ChatBaseGlobal=%q want untouched", up.ChatBaseGlobal)
	}
}

// cn.chat_base 只在装配期生效，面板保存后须提示重启。
func TestCNChatBaseRequiresRestart(t *testing.T) {
	cfg := Default()
	if !slices.Contains(restartRequiredFields(cfg), "cn.chat_base") {
		t.Fatal("cn.chat_base missing from restart-required fields")
	}
}
