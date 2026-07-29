package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestDefaultConfigRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.conf")

	cfg, err := LoadOrCreateConfig(path)
	if err != nil {
		t.Fatalf("first load: %v", err)
	}
	if cfg.ListenPort != 28999 {
		t.Errorf("listen_port: want 28999, got %d", cfg.ListenPort)
	}
	if cfg.ListenHost != "localhost" {
		t.Errorf("listen_host: want localhost, got %q", cfg.ListenHost)
	}
	if cfg.MaxPages != 32 {
		t.Errorf("max_pages: want 32, got %d", cfg.MaxPages)
	}
	if cfg.LogLevel != "info" {
		t.Errorf("log_level: want info, got %q", cfg.LogLevel)
	}

	// Confirm file was written and is valid JSON.
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("written config not valid JSON: %v", err)
	}
	if _, ok := m["listen_port"]; !ok {
		t.Error("expected listen_port key in written config")
	}

	// Second load should succeed with same values.
	cfg2, err := LoadOrCreateConfig(path)
	if err != nil {
		t.Fatalf("second load: %v", err)
	}
	if cfg2.ListenPort != cfg.ListenPort {
		t.Errorf("port drifted: %d vs %d", cfg.ListenPort, cfg2.ListenPort)
	}
}

func TestInvalidJSONRejected(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "broken.conf")
	if err := os.WriteFile(path, []byte("{ this is not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := LoadOrCreateConfig(path)
	if err == nil {
		t.Fatal("expected error for malformed JSON, got nil")
	}
}

func TestPartialKeysFilledWithDefaults(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "partial.conf")
	// Only set listen_port; everything else must fill in.
	if err := os.WriteFile(path, []byte(`{"listen_port": 12345}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadOrCreateConfig(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.ListenPort != 12345 {
		t.Errorf("listen_port: want 12345, got %d", cfg.ListenPort)
	}
	if cfg.MaxPages != 32 {
		t.Errorf("max_pages default not filled: %d", cfg.MaxPages)
	}
	if cfg.LogLevel != "info" {
		t.Errorf("log_level default not filled: %q", cfg.LogLevel)
	}
}

func TestValidateRejectsBadPort(t *testing.T) {
	c := DefaultConfig()
	c.ListenPort = 0
	if err := c.Validate(); err == nil {
		t.Error("expected error for port 0")
	}
	c = DefaultConfig()
	c.LogLevel = "trace"
	if err := c.Validate(); err == nil {
		t.Error("expected error for bad log level")
	}
}

func TestValidateRejectsBadWindowSize(t *testing.T) {
	c := DefaultConfig()
	c.ChromeWidth = 0
	if err := c.Validate(); err == nil {
		t.Error("expected error for chrome_width 0")
	}
	c = DefaultConfig()
	c.ChromeHeight = -1
	if err := c.Validate(); err == nil {
		t.Error("expected error for chrome_height -1")
	}
}

func TestAntiDetectDefault(t *testing.T) {
	// DefaultConfig must have AntiDetect=true so a fresh install immediately
	// benefits from the webdriver shim without manual .conf editing.
	c := DefaultConfig()
	if !c.AntiDetect {
		t.Fatalf("DefaultConfig.AntiDetect should be true, got %v", c.AntiDetect)
	}

	// Round-trip through disk to confirm the JSON key is honored.
	dir := t.TempDir()
	path := filepath.Join(dir, "anti.conf")
	cfg, err := LoadOrCreateConfig(path)
	if err != nil {
		t.Fatalf("load default: %v", err)
	}
	if !cfg.AntiDetect {
		t.Fatalf("loaded cfg.AntiDetect should be true, got %v", cfg.AntiDetect)
	}

	// User can override to false via JSON.
	if err := os.WriteFile(path, []byte(`{"anti_detect": false}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg2, err := LoadOrCreateConfig(path)
	if err != nil {
		t.Fatalf("load with override: %v", err)
	}
	if cfg2.AntiDetect {
		t.Fatalf("override to false failed: got %v", cfg2.AntiDetect)
	}
}

// TestChromeMaxLifetimeDefault14400 锁定 ChromeMaxLifetimeSeconds 默认值为 14400（4h）。
// 历史背景：原默认 3600（1h）在 R6 §3.1 报告中被验证为不足以覆盖狼人杀 13 人局 +
// 主持人 + 道具系统等全 AI 长对局的端到端回归（跨 cron 触发时会在 1h 处被强制
// 中断，导致 R5/R6 衔接时房间客户端意外断线）。本测试用于防止该默认值在未来被
// 无意改回 3600 而再次引发同一类故障。如确有改动需求，请同步更新 MCP_Proc_Def.md
// 配置表与本测试。
func TestChromeMaxLifetimeDefault14400(t *testing.T) {
	const want = 14400
	c := DefaultConfig()
	if c.ChromeMaxLifetimeSeconds != want {
		t.Fatalf("DefaultConfig.ChromeMaxLifetimeSeconds = %d, want %d (4h; R6 §3.1)",
			c.ChromeMaxLifetimeSeconds, want)
	}

	// Round-trip through disk to confirm a fresh-install conf also lands on 14400.
	dir := t.TempDir()
	path := filepath.Join(dir, "lifetime.conf")
	cfg, err := LoadOrCreateConfig(path)
	if err != nil {
		t.Fatalf("load default: %v", err)
	}
	if cfg.ChromeMaxLifetimeSeconds != want {
		t.Fatalf("fresh-install chrome_max_lifetime_seconds = %d, want %d",
			cfg.ChromeMaxLifetimeSeconds, want)
	}
}
