package main

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
)

// Config mirrors the JSON object stored in GoWebDebugTool.conf.
// Keys MUST match the shared spec exactly.
type Config struct {
	ListenHost         string   `json:"listen_host"`
	ListenPort         int      `json:"listen_port"`
	AutoConnect        bool     `json:"auto_connect"`
	RemoteDebugURL     string   `json:"remote_debug_url"`
	AuthToken          string   `json:"auth_token"`
	AllowOrigins       []string `json:"allow_origins"`
	LogFile            string   `json:"log_file"`
	LogLevel           string   `json:"log_level"`
	PIDFile            string   `json:"pid_file"`
	PageTimeoutSeconds int      `json:"page_timeout_seconds"`
	ChromeHeadless     bool     `json:"chrome_headless"`
	// ChromeNoSandbox 启动时给 Chrome 加 --no-sandbox。
	// 在沙箱受限环境（macOS 非 GUI 会话、Linux 容器、CI）中，Chrome 自身沙箱
	// 初始化失败会导致其 "DevTools listening on" 输出无法经 stdout pipe 传给
	// chromedp，表现为 NewChromePage 稳定 20s 超时 + 2001 context canceled。
	// 默认 true：--no-sandbox 对正常桌面环境无副作用，且能覆盖上述场景；
	// 需要恢复 Chrome 沙箱时显式设为 false。
	ChromeNoSandbox   bool   `json:"chrome_no_sandbox"`
	ChromeUserDataDir string `json:"chrome_user_data_dir"`
	ChromeWidth       int    `json:"chrome_width"`
	ChromeHeight      int    `json:"chrome_height"`
	// AntiDetect toggles the anti-bot flags + the navigator.webdriver shim
	// that defaultCreateCtx applies to every freshly-spawned Chrome. Default
	// true: most users want WAFs to see webdriver=false. Set false only when
	// you need the original chromedp behavior (e.g. testing the flags
	// themselves, or debugging a regression that the shim masks).
	AntiDetect bool `json:"anti_detect"`
	MaxPages   int  `json:"max_pages"`
	// BlockResources 全局默认要拦截的资源类型，如 ["image","stylesheet","font"]。
	// 空数组/nil 表示不拦截任何资源（默认行为）。可在 /NewChromePage 请求中逐页覆盖。
	BlockResources []string `json:"block_resources"`
	// DefaultUserAgent 全局默认 User-Agent 字符串。
	// 空字符串表示使用 Chrome 原生 UA（默认行为）。可在 /NewChromePage 请求中逐页覆盖。
	DefaultUserAgent string `json:"default_user_agent"`
	// HumanLike 启用人类行为模拟，包括后台鼠标抖动。
	// 默认 false。启用后每个页面会启动一个后台 goroutine 定期发送微小的鼠标移动事件。
	HumanLike bool `json:"human_like"`
	// ChromeIdleTimeoutSeconds 闲置超时：单个 entry 在 N 秒内无任何
	// HTTP 调用（NewChromePage / ControlChromePage / LookChromePageInfo）
	// 时被服务端 janitor 自动回收并 kill Chrome。<=0 表示禁用（永不因闲置关闭）。
	// 默认 300 秒。
	ChromeIdleTimeoutSeconds int `json:"chrome_idle_timeout_seconds"`
	// ChromeMaxLifetimeSeconds 单 Chrome 进程最长存活秒数（自 allocator
	// 创建起计）。到期后被 janitor 强制清理。<=0 禁用。默认 14400 秒（4h），
	// 对齐超长会话的端到端回归
	// 需求（旧 3600s 默认下跨 cron 触发的长测试会在 1h 处被强制中断）。
	// 闲置维度仍由
	// ChromeIdleTimeoutSeconds=300 单独保护，两类回收互相独立。Agent 在
	// 长对局期间仍可通过 ControlChromePage(action=heartbeat) 主动刷新
	// LastUsedAt；本字段仅兜底防 4h+ 极端情况下的资源泄漏。
	ChromeMaxLifetimeSeconds int `json:"chrome_max_lifetime_seconds"`
	// ChromeZombieScanIntervalSeconds 后台 janitor 扫描周期（秒）：
	// 同时驱动闲置 / 寿命 / 僵尸三类回收。<=0 禁用 janitor。默认 30 秒。
	ChromeZombieScanIntervalSeconds int `json:"chrome_zombie_scan_interval_seconds"`
	// KillStaleChromeOnStartup 启动时主动扫描并清理残留的 Chrome 子进程。
	// 配合外部脚本（rebuild_restart_app.sh）的 pkill 兜底使用，用于上一次
	// 服务进程被 SIGKILL 跳过 cleanup 后残留 Chrome 的兜底场景。默认 true。
	KillStaleChromeOnStartup bool `json:"kill_stale_chrome_on_startup"`
	// RecordingDir 是网页录制（start_recording/record）的默认输出目录，
	// 可用 params.output_path 逐次覆盖。默认 ./recordings（相对服务启动目录）。
	RecordingDir string `json:"recording_dir"`
}

// DefaultConfig returns a *Config with the spec's default values.
func DefaultConfig() *Config {
	return &Config{
		ListenHost:                      "localhost",
		ListenPort:                      28999,
		AutoConnect:                     false,
		RemoteDebugURL:                  "",
		AuthToken:                       "",
		AllowOrigins:                    []string{"*"},
		LogFile:                         "./GoWebDebugTool.log",
		LogLevel:                        "info",
		PIDFile:                         "./GoWebDebugTool.pid",
		PageTimeoutSeconds:              60,
		ChromeHeadless:                  false,
		ChromeNoSandbox:                 true,
		ChromeUserDataDir:               "",
		ChromeWidth:                     1920,
		ChromeHeight:                    1080,
		AntiDetect:                      true,
		MaxPages:                        32,
		BlockResources:                  nil,   // 默认不拦截任何资源
		DefaultUserAgent:                "",    // 默认使用 Chrome 原生 UA
		HumanLike:                       false, // 默认不启用人类行为模拟
		ChromeIdleTimeoutSeconds:        300,   // 5 分钟无活动自动关闭
		ChromeMaxLifetimeSeconds:        14400, // 单 Chrome 进程最多 4 小时(对齐超长会话端到端回归)
		ChromeZombieScanIntervalSeconds: 30,    // 30 秒扫描一次
		KillStaleChromeOnStartup:        true,  // 启动时清理残留 Chrome
		RecordingDir:                    "./recordings",
	}
}

// LoadOrCreateConfig loads the JSON config from path; if the file does not
// exist it is created with defaults. Missing keys in an existing file are
// filled with defaults and the file is re-written (pretty). Syntax errors
// abort with a clear message — never silently overwrite.
//
// 空文件（0 字节）视为"文件缺失"处理：直接写入默认配置。这覆盖了一种常见
// 的异常场景：git rebase 冲突解决时可能留下空文件、编辑器异常退出、或
// 用户手动清空了文件但不想删除它。
func LoadOrCreateConfig(path string) (*Config, error) {
	cfg := DefaultConfig()

	if path == "" {
		path = "./GoWebDebugTool.conf"
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			return nil, fmt.Errorf("read config %s: %w", path, err)
		}
		// File missing: write defaults.
		if err := writeConfig(path, cfg); err != nil {
			return nil, fmt.Errorf("write default config %s: %w", path, err)
		}
		return cfg, nil
	}

	// 空文件（0 字节）视为"文件缺失"：直接写入默认配置，而非报错。
	// 这避免了 git rebase 冲突、编辑器异常等场景下空文件导致启动失败。
	if len(raw) == 0 {
		if err := writeConfig(path, cfg); err != nil {
			return nil, fmt.Errorf("rewrite empty config %s with defaults: %w", path, err)
		}
		return cfg, nil
	}

	// Decode into a generic map first so we can detect which keys are present.
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(raw, &probe); err != nil {
		line := offendingLine(raw, err)
		return nil, fmt.Errorf("invalid JSON in config file %s (near line %d): %v", path, line, err)
	}

	if err := json.Unmarshal(raw, cfg); err != nil {
		line := offendingLine(raw, err)
		return nil, fmt.Errorf("invalid JSON in config file %s (near line %d): %v", path, line, err)
	}

	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("invalid config %s: %w", path, err)
	}

	// Round-trip: write back so missing keys appear with their defaults.
	if err := writeConfig(path, cfg); err != nil {
		return nil, fmt.Errorf("rewrite config %s: %w", path, err)
	}

	return cfg, nil
}

// Validate checks required invariants per the spec.
func (c *Config) Validate() error {
	if c.ListenPort < 1 || c.ListenPort > 65535 {
		return fmt.Errorf("listen_port must be in 1..65535 (got %d)", c.ListenPort)
	}
	switch c.LogLevel {
	case "debug", "info", "warn", "error":
	default:
		return fmt.Errorf("log_level must be one of debug|info|warn|error (got %q)", c.LogLevel)
	}
	if c.MaxPages < 1 {
		return fmt.Errorf("max_pages must be >= 1 (got %d)", c.MaxPages)
	}
	if c.PageTimeoutSeconds < 1 {
		return fmt.Errorf("page_timeout_seconds must be >= 1 (got %d)", c.PageTimeoutSeconds)
	}
	if c.ChromeWidth < 1 {
		return fmt.Errorf("chrome_width must be >= 1 (got %d)", c.ChromeWidth)
	}
	if c.ChromeHeight < 1 {
		return fmt.Errorf("chrome_height must be >= 1 (got %d)", c.ChromeHeight)
	}
	if c.AllowOrigins == nil {
		c.AllowOrigins = []string{"*"}
	}
	if c.LogFile == "" {
		c.LogFile = "./GoWebDebugTool.log"
	}
	if c.PIDFile == "" {
		c.PIDFile = "./GoWebDebugTool.pid"
	}
	if c.ListenHost == "" {
		c.ListenHost = "localhost"
	}
	if c.ChromeIdleTimeoutSeconds < 0 {
		return fmt.Errorf("chrome_idle_timeout_seconds must be >= 0 (got %d)", c.ChromeIdleTimeoutSeconds)
	}
	if c.ChromeMaxLifetimeSeconds < 0 {
		return fmt.Errorf("chrome_max_lifetime_seconds must be >= 0 (got %d)", c.ChromeMaxLifetimeSeconds)
	}
	if c.ChromeZombieScanIntervalSeconds < 0 {
		return fmt.Errorf("chrome_zombie_scan_interval_seconds must be >= 0 (got %d)", c.ChromeZombieScanIntervalSeconds)
	}
	if c.RecordingDir == "" {
		c.RecordingDir = "./recordings"
	}
	return nil
}

func writeConfig(path string, cfg *Config) error {
	if d := filepath.Dir(path); d != "" && d != "." {
		_ = os.MkdirAll(d, 0o755)
	}
	buf, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, buf, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// DefaultLogFile / DefaultPIDFile 是 DefaultConfig 使用的常量值。
// Effective* 方法把它们视为"未自定义"标记——只有用户显式配置的路径
// 才会原样返回，避免在多实例端口漂移时把运行时文件名误回写进 conf。
const (
	DefaultLogFile = "./GoWebDebugTool.log"
	DefaultPIDFile = "./GoWebDebugTool.pid"
)

// EffectiveLogFile 返回进程实际使用的日志文件路径。
//   - 用户在 conf 里显式写了 log_file（如 "/var/log/gwdt.log"）→ 原样返回
//   - 用户保留默认值且 port > 0 → 返回 "./GoWebDebugTool.<port>.log"（多实例隔离）
//   - 用户保留默认值且 port == 0 → 返回 DefaultLogFile（前台默认）
//
// 该方法只派生，不修改 cfg 字段，因此不会写回 conf；conf 始终是用户配置面。
func (c *Config) EffectiveLogFile(port int) string {
	if c.LogFile != "" && c.LogFile != DefaultLogFile {
		return c.LogFile
	}
	if port > 0 {
		return fmt.Sprintf("./GoWebDebugTool.%d.log", port)
	}
	return DefaultLogFile
}

// EffectivePIDFile 同 EffectiveLogFile，但作用于 pid_file。
func (c *Config) EffectivePIDFile(port int) string {
	if c.PIDFile != "" && c.PIDFile != DefaultPIDFile {
		return c.PIDFile
	}
	if port > 0 {
		return fmt.Sprintf("./GoWebDebugTool.%d.pid", port)
	}
	return DefaultPIDFile
}

// ProbePort 探测指定 host:port 是否可用（未被占用）。
// 返回 nil 表示端口可用；返回 error 表示端口被占用或权限不足。
// 实现方式：尝试 net.Listen("tcp", addr)，成功后立即关闭。
// 这是端口探测的核心原语，跨平台（Windows/macOS/Linux），无外部命令依赖。
func ProbePort(host string, port int) error {
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("port %d unavailable: %w", port, err)
	}
	// 立即关闭：这里只是探测，不需要持有监听器。
	// 关闭后到实际 ListenAndServe 之间存在极小的竞态窗口，
	// 但实践中脚本层已预探测 + 单台机器启动间隔通常 > 1s，概率极低。
	if err := ln.Close(); err != nil {
		return fmt.Errorf("close probe listener: %w", err)
	}
	return nil
}

// ResolveAvailablePort 从 startPort 开始递增探测，返回第一个可用端口。
// 参数：
//   - host: 监听主机（通常为 "localhost"）
//   - startPort: 起始探测端口（通常为配置文件中的 listen_port 或 --port 参数）
//   - maxRetries: 最大递增次数（不含 startPort 本身）
//
// 返回：
//   - 第一个可用的端口号（>= startPort）
//   - 错误（若 startPort 到 startPort+maxRetries 范围内无可用端口）
//
// 退出码约定：main.go 在 ResolveAvailablePort 失败时以 exit(3) 退出。
func ResolveAvailablePort(host string, startPort, maxRetries int) (int, error) {
	if startPort < 1 || startPort > 65535 {
		return 0, fmt.Errorf("startPort must be in 1..65535, got %d", startPort)
	}
	if maxRetries < 0 {
		maxRetries = 0
	}
	for i := 0; i <= maxRetries; i++ {
		port := startPort + i
		if port > 65535 {
			return 0, fmt.Errorf("port overflow: %d exceeds 65535", port)
		}
		if err := ProbePort(host, port); err == nil {
			return port, nil
		}
	}
	return 0, fmt.Errorf("no free port found in [%d, %d]", startPort, startPort+maxRetries)
}

// WriteBackPort 将探测到的端口写回配置文件。
// 仅在磁盘上的 listen_port 与 port 不一致时写入，避免无谓的磁盘 I/O。
// 使用 atomic write（先写 .tmp 再 rename）防止进程被 kill 时配置损坏。
func WriteBackPort(path string, port int) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			// 配置不存在时无需回写
			return nil
		}
		return fmt.Errorf("read config %s: %w", path, err)
	}

	// 解析为通用 map，保留其他字段顺序
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return fmt.Errorf("parse config %s: %w", path, err)
	}

	// 检查当前值是否一致
	if v, ok := m["listen_port"]; ok {
		var current int
		if err := json.Unmarshal(v, &current); err == nil && current == port {
			return nil // 一致，无需写入
		}
	}

	// 更新 listen_port
	m["listen_port"] = json.RawMessage(strconv.Itoa(port))

	buf, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}

	if d := filepath.Dir(path); d != "" && d != "." {
		_ = os.MkdirAll(d, 0o755)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, buf, 0o644); err != nil {
		return fmt.Errorf("write tmp config: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("rename tmp config: %w", err)
	}
	return nil
}

// offendingLine attempts to extract a line number from a json error.
func offendingLine(raw []byte, err error) int {
	var syn *json.SyntaxError
	var typ *json.UnmarshalTypeError
	var off int64
	if jsonErrAs(err, &syn) {
		off = syn.Offset
	} else if jsonErrAs(err, &typ) {
		off = typ.Offset
	} else {
		return 0
	}
	line := 1
	for i := int64(0); i < off && i < int64(len(raw)); i++ {
		if raw[i] == '\n' {
			line++
		}
	}
	return line
}

func jsonErrAs(err error, target any) bool {
	switch t := target.(type) {
	case **json.SyntaxError:
		if v, ok := err.(*json.SyntaxError); ok {
			*t = v
			return true
		}
	case **json.UnmarshalTypeError:
		if v, ok := err.(*json.UnmarshalTypeError); ok {
			*t = v
			return true
		}
	}
	return false
}
