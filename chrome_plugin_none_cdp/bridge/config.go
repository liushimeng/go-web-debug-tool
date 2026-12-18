package bridge

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

const DefaultExtensionOrigin = "chrome-extension://dmjbeokdnjmfaijgcalbplhceclaepgd"

// Config contains only local bridge settings. The token is never sent to a web page.
type Config struct {
	ListenHost       string `json:"listen_host"`
	ListenPort       int    `json:"listen_port"`
	AuthToken        string `json:"auth_token"`
	ExtensionOrigin  string `json:"extension_origin"`
	CommandTimeoutMS int    `json:"command_timeout_ms"`
	MaxHumanWaitMS   int    `json:"max_human_wait_ms"`
	// ManagedIdleCloseMS is how long a managed tab may stay untouched before
	// the extension closes it on its own (0 disables the idle sweep). Commands
	// addressed to a tab reset its timer, so an active pipeline never loses
	// a tab it is still working on.
	ManagedIdleCloseMS int `json:"managed_idle_close_ms"`
	// RecordingDir 是网页录制的默认输出目录（start_recording/record），
	// 空值 = 配置文件所在目录下的 recordings/。可用 output_path 逐次覆盖。
	RecordingDir string `json:"recording_dir"`
	// AutoReloadOutdatedExtension：浏览器里的扩展落后于桥接（>= MinExtensionVersion）时，桥接在它
	// 连上后自动发一次 extension_reload（每个扩展版本只发一次，磁盘源码仍是旧版时不会循环）。
	// 重载期间在途命令以 2100 失败；需要绝对安静的共享桥接可以关掉，改为提示人工重载。
	AutoReloadOutdatedExtension bool `json:"auto_reload_outdated_extension"`
}

func DefaultConfig() *Config {
	return &Config{
		ListenHost:       "127.0.0.1",
		ListenPort:       29100,
		ExtensionOrigin:  DefaultExtensionOrigin,
		CommandTimeoutMS: 60000,
		MaxHumanWaitMS:   3600000,
		// 15 minutes: generous for human-in-the-loop flows, still guarantees
		// that tabs forgotten by a crashed pipeline are eventually released.
		ManagedIdleCloseMS:          DefaultManagedIdleCloseMS,
		AutoReloadOutdatedExtension: true,
	}
}

const DefaultManagedIdleCloseMS = 15 * 60 * 1000

// LoadConfig creates a random token on first run and repairs an empty token in
// an existing config. Invalid JSON is never overwritten.
func LoadConfig(path string) (*Config, error) {
	cfg := DefaultConfig()
	raw, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			return nil, fmt.Errorf("read config: %w", err)
		}
	} else {
		if err := json.Unmarshal(raw, cfg); err != nil {
			return nil, fmt.Errorf("parse config %s: %w", path, err)
		}
	}
	if cfg.RecordingDir == "" {
		cfg.RecordingDir = filepath.Join(filepath.Dir(path), "recordings")
	}
	if cfg.AuthToken == "" {
		token, err := randomToken(32)
		if err != nil {
			return nil, fmt.Errorf("generate auth token: %w", err)
		}
		cfg.AuthToken = token
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if err := writeConfig(path, cfg); err != nil {
		return nil, fmt.Errorf("write config: %w", err)
	}
	return cfg, nil
}

func (c *Config) Validate() error {
	if c.ListenHost != "localhost" {
		ip := net.ParseIP(c.ListenHost)
		if ip == nil || !ip.IsLoopback() {
			return fmt.Errorf("listen_host must be a loopback address (got %q)", c.ListenHost)
		}
	}
	if c.ListenPort < 1 || c.ListenPort > 65535 {
		return fmt.Errorf("listen_port must be in 1..65535")
	}
	if len(c.AuthToken) < 32 {
		return fmt.Errorf("auth_token must contain at least 32 characters")
	}
	u, err := url.Parse(c.ExtensionOrigin)
	if err != nil || u.Scheme != "chrome-extension" || u.Host == "" || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("extension_origin must be a chrome-extension origin without a path")
	}
	if c.CommandTimeoutMS < 1000 || c.CommandTimeoutMS > c.MaxHumanWaitMS {
		return fmt.Errorf("command_timeout_ms must be in 1000..max_human_wait_ms")
	}
	if c.MaxHumanWaitMS < 1000 || c.MaxHumanWaitMS > 3600000 {
		return fmt.Errorf("max_human_wait_ms must be in 1000..3600000")
	}
	if c.ManagedIdleCloseMS < 0 || c.ManagedIdleCloseMS > 24*60*60*1000 {
		return fmt.Errorf("managed_idle_close_ms must be in 0..86400000 (0 disables)")
	}
	return nil
}

func (c *Config) HTTPBaseURL() string {
	return fmt.Sprintf("http://%s", net.JoinHostPort(c.ListenHost, fmt.Sprintf("%d", c.ListenPort)))
}

func (c *Config) WebSocketURL() string {
	return "ws" + strings.TrimPrefix(c.HTTPBaseURL(), "http") + "/v1/extension/ws"
}

func writeConfig(path string, cfg *Config) error {
	if dir := filepath.Dir(path); dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func randomToken(size int) (string, error) {
	buf := make([]byte, size)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}
