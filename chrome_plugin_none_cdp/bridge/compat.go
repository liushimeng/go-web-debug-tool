package bridge

import (
	"fmt"
	"strconv"
	"strings"
)

// ProtocolVersion 是扩展 ↔ 桥接 WebSocket 报文的协议版本。只有出现不兼容的报文变更时才递增；
// 扩展在 hello 里上报 protocol_version，两者不一致时除清理类命令外一律拒绝（2105）。
// chrome_plugin_none_cdp/version.js 的 EXTENSION_PROTOCOL_VERSION 必须与此一致（manifest_test 断言）。
const ProtocolVersion = 1

// MinExtensionVersion 是桥接愿意协作的最低扩展版本：低于它的扩展连 extension_reload 都不认识，
// 无法自愈，只能提示人工到 chrome://extensions 重载 / 重装。
const MinExtensionVersion = "0.5.0"

// 匹配结果（VersionMatch.Match），/v1/status 的 version_match.match 与 hello_ok 的 version_match 同名。
const (
	MatchOK                = "ok"
	MatchExtensionOutdated = "extension_outdated" // min <= ext < bridge：可协作，但缺少新命令
	MatchExtensionTooOld   = "extension_too_old"  // ext < min：无法协作
	MatchBridgeOutdated    = "bridge_outdated"    // ext > bridge：桥接二进制落后
	MatchProtocolMismatch  = "protocol_mismatch"  // 协议版本不一致
	MatchUnknown           = "unknown"            // 扩展未上报版本
	MatchDisconnected      = "disconnected"       // 扩展未连接
)

// commandMinVersion 列出每条命令需要的最低扩展版本：低于它的扩展不认识该命令，桥接直接拒绝并提示
// 升级，不再把命令发给扩展去撞「unsupported non-CDP action」。扩展上报 capabilities 时以清单为准。
// 键是 action 名，或 look 命令的 "look:<info>"。
var commandMinVersion = map[string]string{
	"extension_reload": "0.5.0",
	"look:fetch":       "0.5.1",
	"look:fetch_chunk": "0.5.1",
	"look:fetch_clear": "0.5.1",
	// 同源 fetch 的请求体 / 自定义请求头 / 响应头回传是 0.6.0 才有的
	"look:fetch:body":  "0.6.0",
	"start_recording":  "0.7.0",
	"stop_recording":   "0.7.0",
	"recording_status": "0.7.0",
	"record":           "0.7.0",
	// 0.9.0 起的录制增强参数（前台保持 / 采集降级 / 标点停顿）旧扩展会静默忽略，
	// 按参数门禁要求扩展升级，避免「参数写了但没生效」。
	"record:anti_bot": "0.9.0",
	// wait_for 的挑战页就绪等新条件是 0.8.3 才有的：旧扩展会忽略未知条件立即返回 matched，
	// 把「等挑战过去」静默变成「不等」，所以按参数门禁而不只看 wait_for 能力本身。
	"wait_for:advanced": "0.8.3",
}

// fetchBodyParams 里有任何一个出现，同源 fetch 就需要 0.6.0 的扩展。
var fetchBodyParams = []string{"method", "body", "headers", "response_headers"}

// waitAdvancedParams 是 wait_for 里 0.8.3 才认识的条件字段（可平铺在 params 或 params.ready）。
var waitAdvancedParams = []string{"title_contains", "title_not_match", "selector_absent", "challenge"}

// cleanupCommands 在任何匹配结果下都放行：调用方永远能列出与关闭受管 Tab。
var cleanupCommands = map[string]bool{"list": true, "close": true, "close_tab": true, "close_all": true}

// VersionMatch 是一次 hello 之后桥接对「扩展 / 桥接 / 协议」三方版本的判定，随 /v1/status 与 hello_ok 下发。
type VersionMatch struct {
	Match               string   `json:"match"`
	Compatible          bool     `json:"compatible"`
	ReloadAdvised       bool     `json:"reload_advised"`
	BridgeVersion       string   `json:"bridge_version"`
	ProtocolVersion     int      `json:"protocol_version"`
	MinExtensionVersion string   `json:"min_extension_version"`
	ExtensionVersion    string   `json:"extension_version,omitempty"`
	ExtensionProtocol   int      `json:"extension_protocol_version,omitempty"`
	Capabilities        []string `json:"extension_capabilities,omitempty"`
	Hint                string   `json:"hint"`
}

// MismatchError 说明一条命令为什么被版本门禁拒绝；字段原样进入 2105 信封的 data。
type MismatchError struct {
	Reason              string `json:"reason"`
	Action              string `json:"action"`
	RequiredVersion     string `json:"required_version,omitempty"`
	Match               string `json:"match"`
	ExtensionVersion    string `json:"extension_version,omitempty"`
	BridgeVersion       string `json:"bridge_version"`
	MinExtensionVersion string `json:"min_extension_version"`
	ProtocolVersion     int    `json:"protocol_version,omitempty"`
	Hint                string `json:"hint"`
}

// Error 是给 Agent 看的英文说明；Hint 是给用户看的中文处理步骤。
func (e *MismatchError) Error() string {
	switch e.Reason {
	case MatchExtensionTooOld:
		return fmt.Sprintf("Chrome extension %s is too old for bridge %s (minimum %s): reload the extension at chrome://extensions, or reinstall chrome_plugin_none_cdp",
			e.ExtensionVersion, e.BridgeVersion, e.MinExtensionVersion)
	case MatchProtocolMismatch:
		return fmt.Sprintf("Chrome extension protocol %d does not match bridge protocol %d (extension %s, bridge %s): update both to the same version",
			e.ProtocolVersion, ProtocolVersion, e.ExtensionVersion, e.BridgeVersion)
	case MatchUnknown:
		return fmt.Sprintf("Chrome extension did not report a version (bridge %s): reload or reinstall chrome_plugin_none_cdp at chrome://extensions", e.BridgeVersion)
	case "not_in_capabilities":
		return fmt.Sprintf("The connected Chrome extension %s does not support %q (bridge %s): update the bridge or the extension so both come from the same version",
			e.ExtensionVersion, e.Action, e.BridgeVersion)
	default: // action_unsupported
		return fmt.Sprintf("Chrome extension %s does not support %q (requires extension %s, bridge %s): reload the extension at chrome://extensions or POST /v1/extension/reload",
			e.ExtensionVersion, e.Action, e.RequiredVersion, e.BridgeVersion)
	}
}

// DisconnectedMatch 是扩展未连接时的判定：没有扩展版本，只有桥接自身信息。
func DisconnectedMatch() VersionMatch {
	m := VersionMatch{
		Match:               MatchDisconnected,
		BridgeVersion:       ExtensionVersion,
		ProtocolVersion:     ProtocolVersion,
		MinExtensionVersion: MinExtensionVersion,
	}
	m.Hint = versionHint(m)
	return m
}

// MatchVersion 按扩展上报的版本、协议与能力清单判定匹配结果。extensionProtocol 为 0 表示扩展
// 没有上报协议版本（早期扩展），按协议 1 处理：报文格式自首发以来没有不兼容变更。
func MatchVersion(extensionVersion string, extensionProtocol int, capabilities []string) VersionMatch {
	if extensionProtocol <= 0 {
		extensionProtocol = ProtocolVersion
	}
	m := VersionMatch{
		BridgeVersion:       ExtensionVersion,
		ProtocolVersion:     ProtocolVersion,
		MinExtensionVersion: MinExtensionVersion,
		ExtensionVersion:    extensionVersion,
		ExtensionProtocol:   extensionProtocol,
		Capabilities:        capabilities,
	}
	switch {
	case extensionVersion == "":
		m.Match = MatchUnknown
	case extensionProtocol != ProtocolVersion:
		m.Match = MatchProtocolMismatch
	case versionLess(extensionVersion, MinExtensionVersion):
		m.Match = MatchExtensionTooOld
	case versionLess(extensionVersion, ExtensionVersion):
		m.Match = MatchExtensionOutdated
		m.Compatible = true
		// 只有认识 extension_reload 的扩展才能被桥接自动拉起来
		m.ReloadAdvised = versionAtLeast(extensionVersion, commandMinVersion["extension_reload"])
	case versionLess(ExtensionVersion, extensionVersion):
		// 扩展比桥接新：扩展向后兼容旧桥接的命令，不拦截，只提示重建桥接
		m.Match = MatchBridgeOutdated
		m.Compatible = true
	default:
		m.Match = MatchOK
		m.Compatible = true
	}
	m.Hint = versionHint(m)
	return m
}

// versionHint 是给用户看的中文处理步骤（Agent 原文转告）。match=ok 时为空串。
func versionHint(m VersionMatch) string {
	switch m.Match {
	case MatchExtensionOutdated:
		return fmt.Sprintf("Chrome 插件版本过旧：浏览器里运行的扩展 %s 低于桥接 %s。桥接会自动让扩展重载一次；若仍不一致，请在 Chrome 打开 chrome://extensions，找到「GoWebDebugTool Non-CDP Bridge」点「重新加载」，或调用 POST /v1/extension/reload。",
			m.ExtensionVersion, m.BridgeVersion)
	case MatchExtensionTooOld:
		return fmt.Sprintf("Chrome 插件版本过旧：扩展 %s 低于桥接要求的最低版本 %s（桥接 %s）。请在 Chrome 打开 chrome://extensions，开启开发者模式，找到「GoWebDebugTool Non-CDP Bridge」点「重新加载」；仍提示过旧就先移除，再「加载已解压的扩展程序」选择 chrome_plugin_none_cdp 目录。",
			m.ExtensionVersion, m.MinExtensionVersion, m.BridgeVersion)
	case MatchBridgeOutdated:
		return fmt.Sprintf("桥接版本过旧：扩展 %s 比桥接 %s 新。请重新编译并重启桥接：go build -o /tmp/gowebplugin ./chrome_plugin_none_cdp/cmd/gowebplugin。",
			m.ExtensionVersion, m.BridgeVersion)
	case MatchProtocolMismatch:
		return fmt.Sprintf("扩展与桥接的协议版本不一致（扩展协议 %d，桥接协议 %d）：请把扩展与桥接更新到同一版本——重载扩展、重建并重启桥接后再试。",
			m.ExtensionProtocol, m.ProtocolVersion)
	case MatchUnknown:
		return "扩展没有上报版本（过旧）：请在 Chrome 打开 chrome://extensions，重新加载或重新安装 chrome_plugin_none_cdp 扩展。"
	case MatchDisconnected:
		return "Chrome 扩展未连接：请确认已在 chrome://extensions 加载 chrome_plugin_none_cdp，并打开一次扩展选项页（chrome-extension://<扩展 ID>/options.html）唤醒 Service Worker。"
	}
	return ""
}

// commandKey 把一条命令归一化成能力键：look 命令按 info 细分（look:fetch），其余就是 action 名。
func commandKey(action string, params map[string]any) string {
	if action != "look" {
		return action
	}
	info, _ := params["info"].(string)
	return "look:" + info
}

// fetchBodyRequested 报告同源 fetch 是否用到了 0.6.0 才有的参数。
func fetchBodyRequested(params map[string]any) bool {
	for _, key := range fetchBodyParams {
		if value, ok := params[key]; ok && value != nil {
			switch v := value.(type) {
			case string:
				if v != "" && !(key == "method" && strings.EqualFold(v, "GET")) {
					return true
				}
			case bool:
				if v {
					return true
				}
			default:
				return true
			}
		}
	}
	return false
}

// waitAdvancedRequested 报告 wait_for 是否用到了 0.8.3 才有的条件（params 顶层或 params.ready）。
func waitAdvancedRequested(params map[string]any) bool {
	scopes := []map[string]any{params}
	if nested, ok := params["ready"].(map[string]any); ok {
		scopes = append(scopes, nested)
	}
	for _, scope := range scopes {
		for _, key := range waitAdvancedParams {
			switch v := scope[key].(type) {
			case string:
				if v != "" {
					return true
				}
			case bool:
				if v {
					return true
				}
			case map[string]any, []any, float64:
				if v != nil {
					return true
				}
			}
		}
	}
	return false
}

// CheckCommand 判断当前匹配结果下这条命令能否发给扩展。返回 nil 表示放行。
//
//   - match=ok：全部放行。
//   - 清理类命令（list / close / close_tab / close_all）在任何结果下都放行，调用方永远能收尾。
//   - compatible=false（扩展过旧 / 协议不一致 / 未上报版本）：其余命令一律拒绝。
//   - compatible=true：按扩展上报的能力清单，或（旧扩展不上报时）内置的最低版本表逐条判断。
func (m VersionMatch) CheckCommand(action string, params map[string]any) *MismatchError {
	if m.Match == MatchOK || cleanupCommands[action] {
		return nil
	}
	mismatch := &MismatchError{
		Reason: m.Match, Action: action, Match: m.Match,
		ExtensionVersion: m.ExtensionVersion, BridgeVersion: m.BridgeVersion,
		MinExtensionVersion: m.MinExtensionVersion, ProtocolVersion: m.ExtensionProtocol, Hint: m.Hint,
	}
	if !m.Compatible {
		return mismatch
	}
	if action == "extension_reload" {
		// 兼容的旧扩展：自愈的入口本身永远放行
		return nil
	}
	base := commandKey(action, params)
	mismatch.Action = base
	// 参数级门禁优先于能力清单：扩展上报了 wait_for 能力，不代表它认识 0.8.3 的新条件。
	// wait_human 与 wait_for 在扩展里走同一个 waitForCondition/check，新条件一并门禁。
	if (base == "wait_for" || base == "wait_human") && waitAdvancedRequested(params) && !versionAtLeast(m.ExtensionVersion, commandMinVersion["wait_for:advanced"]) {
		mismatch.Reason = "action_unsupported"
		mismatch.RequiredVersion = commandMinVersion["wait_for:advanced"]
		mismatch.Hint = fmt.Sprintf("Chrome 插件版本过旧：扩展 %s 不认识 wait_for 的 title_contains / title_not_match / selector_absent / challenge 条件（需要 %s）。请重载扩展（chrome://extensions → GoWebDebugTool Non-CDP Bridge → 重新加载），或去掉这些条件改用 selector / text 等待。",
			m.ExtensionVersion, mismatch.RequiredVersion)
		return mismatch
	}
	if m.Capabilities != nil {
		if !containsString(m.Capabilities, base) {
			mismatch.Reason = "not_in_capabilities"
			return mismatch
		}
		return nil
	}
	required := commandMinVersion[base]
	if base == "look:fetch" && fetchBodyRequested(params) {
		required = commandMinVersion["look:fetch:body"]
	}
	if required != "" && !versionAtLeast(m.ExtensionVersion, required) {
		mismatch.Reason = "action_unsupported"
		mismatch.RequiredVersion = required
		return mismatch
	}
	return nil
}

func containsString(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}

// versionAtLeast 报告 a >= b。
func versionAtLeast(a, b string) bool {
	return !versionLess(a, b)
}

// versionLess 按点分数字逐段比较，a 低于 b 时为 true；空串与无法解析的段按 0 计。
func versionLess(a, b string) bool {
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(as) || i < len(bs); i++ {
		var x, y int
		if i < len(as) {
			x, _ = strconv.Atoi(as[i])
		}
		if i < len(bs) {
			y, _ = strconv.Atoi(bs[i])
		}
		if x != y {
			return x < y
		}
	}
	return false
}
