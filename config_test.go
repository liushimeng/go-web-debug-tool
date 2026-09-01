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

// TestEmptyConfigFileTreatedAsMissing 验证空文件（0 字节）被当作"文件缺失"处理，
// 直接写入默认配置而非报错。这是修复 rebase 冲突后空 conf 文件导致启动失败的
// 回归场景：git rebase 冲突解决时可能留下空文件，程序应能自愈。
func TestEmptyConfigFileTreatedAsMissing(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "empty.conf")

	// 创建空文件（模拟 rebase 冲突后的状态）
	if err := os.WriteFile(path, []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := LoadOrCreateConfig(path)
	if err != nil {
		t.Fatalf("LoadOrCreateConfig(empty file) = %v, want nil", err)
	}

	// 验证返回了默认值
	if cfg.ListenPort != 28999 {
		t.Errorf("listen_port = %d, want 28999 (default)", cfg.ListenPort)
	}

	// 验证文件已被写入默认配置
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	if len(raw) == 0 {
		t.Fatal("config file still empty after LoadOrCreateConfig")
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("written config not valid JSON: %v", err)
	}
	if _, ok := m["listen_port"]; !ok {
		t.Error("expected listen_port key in written config")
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
// 历史背景：原默认 3600（1h）已被验证不足以覆盖超长会话的端到端回归
// （跨 cron 触发时会在 1h 处被强制中断）。本测试用于防止该默认值在未来被
// 无意改回 3600 而再次引发同一类故障。如确有改动需求，请同步更新 MCP_Proc_Def.md
// 配置表与本测试。
func TestChromeMaxLifetimeDefault14400(t *testing.T) {
	const want = 14400
	c := DefaultConfig()
	if c.ChromeMaxLifetimeSeconds != want {
		t.Fatalf("DefaultConfig.ChromeMaxLifetimeSeconds = %d, want %d (4h default)",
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

// TestEffectiveLogFilePortSuffix 锁定多实例日志文件名端口隔离契约:
//   1) 用户保留默认值且 port>0 → 派生 ./GoWebDebugTool.<port>.log
//   2) 用户保留默认值且 port==0 → 返回默认值(前台跑常见)
//   3) 用户显式写了非默认路径 → 原样返回,即使 port>0 也不追加端口
// 同时验证 EffectivePIDFile 三个分支口径一致,以及 conf 不会被写回:
// 这个契约是 rebuild_restart_app.sh 修复的根基——脚本若再把运行时
// 文件名写回 conf,该测试加上 Effective* 只读派生两点即可同时拦截。
func TestEffectiveLogFilePortSuffix(t *testing.T) {
	cfg := DefaultConfig() // LogFile/PIDFile = 默认值

	if got, want := cfg.EffectiveLogFile(29004), "./GoWebDebugTool.29004.log"; got != want {
		t.Errorf("EffectiveLogFile(29004) = %q, want %q (默认 + 端口应派生)", got, want)
	}
	if got, want := cfg.EffectiveLogFile(0), DefaultLogFile; got != want {
		t.Errorf("EffectiveLogFile(0) = %q, want %q (默认 + 无端口应回退默认)", got, want)
	}
	cfg.LogFile = "/var/log/gwdt.log"
	if got, want := cfg.EffectiveLogFile(29004), "/var/log/gwdt.log"; got != want {
		t.Errorf("EffectiveLogFile(自定义路径) = %q, want %q (用户配置应原样透传)", got, want)
	}

	if got, want := cfg.EffectivePIDFile(29004), "./GoWebDebugTool.29004.pid"; got != want {
		t.Errorf("EffectivePIDFile(29004) = %q, want %q", got, want)
	}
	if got, want := cfg.EffectivePIDFile(0), DefaultPIDFile; got != want {
		t.Errorf("EffectivePIDFile(0) = %q, want %q", got, want)
	}
	cfg.PIDFile = "/var/run/gwdt.pid"
	if got, want := cfg.EffectivePIDFile(29004), "/var/run/gwdt.pid"; got != want {
		t.Errorf("EffectivePIDFile(自定义路径) = %q, want %q", got, want)
	}

	// Effective* 是只读派生,不应回写 cfg 字段:
	if cfg.LogFile != "/var/log/gwdt.log" || cfg.PIDFile != "/var/run/gwdt.pid" {
		t.Errorf("Effective* must NOT mutate cfg fields, got LogFile=%q PIDFile=%q",
			cfg.LogFile, cfg.PIDFile)
	}
}
