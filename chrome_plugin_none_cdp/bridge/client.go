package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"
)

// versionCacheTTL 是 MCP 进程复查桥接版本的间隔：每次工具调用最多多一次回环 HTTP（约 1 ms），
// 不匹配时每次结果都带警告，匹配时调用方感知不到。
const versionCacheTTL = 10 * time.Second

// StatusData 是 /v1/status 里与版本匹配相关的字段的类型化视图（其余字段忽略）。
type StatusData struct {
	ExtensionConnected bool          `json:"extension_connected"`
	ExtensionVersion   string        `json:"extension_version"`
	BridgeVersion      string        `json:"bridge_version"`
	StatusPage         string        `json:"status_page"`
	VersionMatch       *VersionMatch `json:"version_match"`
}

// Client is used by the independent stdio MCP process.
type Client struct {
	baseURL string
	token   string
	http    *http.Client
	// Version 是 MCP 二进制自身的版本：与桥接不一致说明 Agent 里跑的还是旧二进制
	Version string

	statusMu   sync.Mutex
	lastStatus StatusData
	checkedAt  time.Time
}

func NewClient(baseURL, token string) *Client {
	return &Client{baseURL: baseURL, token: token, http: &http.Client{}, Version: ExtensionVersion}
}

func (c *Client) Call(ctx context.Context, path string, payload any) (Envelope, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return Envelope{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, bytes.NewReader(raw))
	if err != nil {
		return Envelope{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := c.http.Do(req)
	if err != nil {
		return Envelope{}, err
	}
	defer resp.Body.Close()
	// A full-page screenshot answers with one stitched PNG in base64, so the
	// response body can be much larger than a normal command result.
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxExtensionMessageBytes))
	if err != nil {
		return Envelope{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return Envelope{}, fmt.Errorf("bridge returned HTTP %s", resp.Status)
	}
	var envelope Envelope
	if err := json.Unmarshal(body, &envelope); err != nil {
		return Envelope{}, fmt.Errorf("decode bridge response: %w", err)
	}
	return envelope, nil
}

// Status 读取桥接的 /v1/status 并缓存结果（供 VersionWarning 复用）。
func (c *Client) Status(ctx context.Context) (StatusData, error) {
	envelope, err := c.Call(ctx, "/v1/status", map[string]any{})
	if err != nil {
		return StatusData{}, err
	}
	if envelope.Code != CodeOK {
		return StatusData{}, fmt.Errorf("bridge status code %d: %s", envelope.Code, envelope.Message)
	}
	raw, err := json.Marshal(envelope.Data)
	if err != nil {
		return StatusData{}, err
	}
	var status StatusData
	if err := json.Unmarshal(raw, &status); err != nil {
		return StatusData{}, fmt.Errorf("decode bridge status: %w", err)
	}
	c.statusMu.Lock()
	c.lastStatus, c.checkedAt = status, time.Now()
	c.statusMu.Unlock()
	return status, nil
}

// VersionReport 是 plugin_check_version 工具的结构化结果：MCP / 桥接 / 扩展三方版本与匹配结论。
func (c *Client) VersionReport(ctx context.Context) map[string]any {
	report := map[string]any{
		"mcp_version": c.Version, "bridge_reachable": false, "match": "bridge_unreachable",
	}
	status, err := c.Status(ctx)
	if err != nil {
		report["error"] = err.Error()
		report["hint"] = "桥接不可达：先启动 gowebplugin 桥接（/tmp/gowebplugin -c /tmp/gowebplugin-bridge.conf），再查版本。"
		return report
	}
	report["bridge_reachable"] = true
	report["bridge_version"] = status.BridgeVersion
	report["mcp_matches_bridge"] = status.BridgeVersion == c.Version
	report["extension_connected"] = status.ExtensionConnected
	report["extension_version"] = status.ExtensionVersion
	report["status_page"] = status.StatusPage
	switch {
	case status.VersionMatch != nil:
		report["match"] = status.VersionMatch.Match
		report["compatible"] = status.VersionMatch.Compatible
		report["protocol_version"] = status.VersionMatch.ProtocolVersion
		report["min_extension_version"] = status.VersionMatch.MinExtensionVersion
		report["extension_protocol_version"] = status.VersionMatch.ExtensionProtocol
		report["hint"] = status.VersionMatch.Hint
	case status.BridgeVersion == "":
		// 0.4.x 之前的桥接连 bridge_version 都不上报
		report["match"] = MatchBridgeOutdated
		report["compatible"] = false
		report["hint"] = legacyBridgeHint
	default:
		// 有 bridge_version 但没有 version_match：桥接低于 0.8.0，不认识版本匹配
		report["match"] = MatchBridgeOutdated
		report["compatible"] = true
		report["hint"] = legacyBridgeHint
	}
	if warning := versionWarning(c.Version, status); warning != "" {
		report["warning"] = warning
	}
	return report
}

const legacyBridgeHint = "桥接版本过旧：运行中的桥接低于 0.8.0，不支持版本匹配。请重新编译并重启桥接：go build -o /tmp/gowebplugin ./chrome_plugin_none_cdp/cmd/gowebplugin。"

// VersionWarning 在已知版本不匹配时返回给 Agent 看的警告（MCP 与桥接不一致，或扩展与桥接不一致），
// 匹配时返回空串。maxAge 内复查过就直接用缓存；桥接不可达时返回空串，交给真正的调用去报错。
func (c *Client) VersionWarning(ctx context.Context, maxAge time.Duration) string {
	c.statusMu.Lock()
	fresh := time.Since(c.checkedAt) < maxAge
	status := c.lastStatus
	c.statusMu.Unlock()
	if !fresh {
		checkCtx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		updated, err := c.Status(checkCtx)
		if err != nil {
			return ""
		}
		status = updated
	}
	return versionWarning(c.Version, status)
}

// versionWarning 把三方版本差异写进一句话；扩展未连接不算版本问题（由 2100 / plugin_status 表达）。
func versionWarning(mcpVersion string, status StatusData) string {
	switch {
	case status.BridgeVersion != "" && status.BridgeVersion != mcpVersion:
		return fmt.Sprintf("⚠ 版本警告：MCP 进程 %s 与桥接 %s 版本不一致——请替换 gowebplugin 二进制并重启 Agent / MCP 客户端。", mcpVersion, status.BridgeVersion)
	case status.VersionMatch == nil:
		return "⚠ 版本警告：" + legacyBridgeHint
	case status.VersionMatch.Match != MatchOK && status.VersionMatch.Match != MatchDisconnected:
		return "⚠ 版本警告：" + status.VersionMatch.Hint
	}
	return ""
}

func ToolTimeout(tool string, args map[string]any) time.Duration {
	timeout := 90 * time.Second
	if tool == "plugin_wait_human" {
		timeout = time.Hour + 20*time.Second
		if value, ok := numberParam(args, "timeout_ms"); ok && value > 0 {
			timeout = time.Duration(value)*time.Millisecond + 20*time.Second
		}
	}
	if tool == "plugin_look_page" && args["info"] == "screenshot" && fullPageRequested(args) {
		// The bridge scrolls the tab and captures every segment before it
		// answers, which takes longer than a single visible-window capture.
		timeout = 200 * time.Second
	}
	if tool == "plugin_look_page" && args["info"] == "fetch" {
		// The fetch waits for its own params.timeout_ms in the page, so the
		// MCP round trip has to outlast it.
		if params, ok := args["params"].(map[string]any); ok {
			if value, ok := numberParam(params, "timeout_ms"); ok && value > 0 {
				if wanted := time.Duration(value)*time.Millisecond + 20*time.Second; wanted > timeout {
					timeout = wanted
				}
			}
			// A challenge warm-up (challenge_status) adds one navigation before
			// the fetch is retried; the bridge budgets the same amount.
			if fetchChallengeRequested(params) {
				timeout += time.Duration(navigateBudgetMS(params)) * time.Millisecond
			}
		}
	}
	return timeout
}

// fullPageRequested reports whether a look request asks for a full-page
// screenshot.
func fullPageRequested(args map[string]any) bool {
	params, ok := args["params"].(map[string]any)
	if !ok {
		return false
	}
	full, ok := params["full_page"].(bool)
	return ok && full
}
