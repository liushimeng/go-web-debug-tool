package bridge

import (
	"html/template"
	"net/http"
	"strconv"
)

// statusPageTemplate 是 GET / 的桥接诊断页：给人在 Chrome 里直接打开看版本匹配结果与处理步骤。
// 它是唯一不依赖扩展的提示面（扩展过旧 / 没装 / 没连上时仍可用），所以不带任何脚本，靠 meta refresh 刷新。
const statusPageTemplate = `<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta http-equiv="refresh" content="5">
<title>GoWebDebugTool 插件桥接 · 版本匹配诊断</title>
<style>
  body { font: 14px/1.7 system-ui, -apple-system, "PingFang SC", "Microsoft YaHei", sans-serif; max-width: 760px; margin: 40px auto; padding: 0 20px; color: #202124; }
  h1 { font-size: 22px; margin-bottom: 4px; }
  .sub { color: #5f6368; margin-top: 0; }
  .banner { padding: 14px 16px; border-radius: 8px; margin: 18px 0; border: 1px solid; }
  .banner.ok { background: #e6f4ea; border-color: #34a853; }
  .banner.warn { background: #fef7e0; border-color: #f9ab00; }
  .banner.err { background: #fce8e6; border-color: #d93025; }
  .banner b { display: block; margin-bottom: 6px; }
  table { border-collapse: collapse; width: 100%; margin: 12px 0; }
  th, td { text-align: left; padding: 6px 10px; border-bottom: 1px solid #e0e0e0; vertical-align: top; }
  th { width: 36%; color: #5f6368; font-weight: 600; }
  ol { margin: 8px 0 0 0; padding-left: 22px; }
  li { margin: 2px 0; }
  code { background: #f1f3f4; padding: 1px 5px; border-radius: 4px; }
  .note { color: #5f6368; font-size: 13px; }
</style>
</head>
<body>
<h1>GoWebDebugTool 插件桥接 · 版本匹配诊断</h1>
<p class="sub">非 CDP 插件模式（chrome_plugin_none_cdp）。本页每 5 秒自动刷新，不含 Token 与受管页地址。</p>
<div class="banner {{.Level}}">
  <b>{{.Headline}}</b>
  {{if .Hint}}{{.Hint}}{{end}}
  {{if .Steps}}<ol>{{range .Steps}}<li>{{.}}</li>{{end}}</ol>{{end}}
</div>
<table>
  <tr><th>匹配结果</th><td><code>{{.Match}}</code>（compatible={{.Compatible}}）</td></tr>
  <tr><th>桥接版本</th><td><code>{{.BridgeVersion}}</code>（协议 {{.ProtocolVersion}}，最低扩展版本 {{.MinExtensionVersion}}）</td></tr>
  <tr><th>自动重载过旧扩展</th><td>{{if .AutoReload}}开启{{else}}关闭{{end}}</td></tr>
  <tr><th>扩展连接</th><td>{{if .Connected}}已连接（{{.ExtensionID}}）{{else}}未连接{{end}}</td></tr>
  {{if .Connected}}
  <tr><th>扩展版本</th><td><code>{{.ExtensionVersion}}</code>（协议 {{.ExtensionProtocol}}{{if .Capabilities}}，上报能力 {{.Capabilities}} 项{{end}}）</td></tr>
  <tr><th>在线扩展实例</th><td>{{if .InstanceID}}<code>{{.InstanceID}}</code>{{else}}早期扩展，未上报实例 ID{{end}}{{if .PreferredInstance}}；首选 <code>{{.PreferredInstance}}</code>{{if .PreferredPending}}（尚未连上）{{end}}{{else}}；未指定首选，先到先得{{end}}</td></tr>
  {{end}}
  {{if .Waiting}}
  <tr><th>等待中的扩展实例</th><td>{{range .Waiting}}<code>{{.ID}}</code>（扩展 {{.Version}}）{{end}}<br>它们在其它 Chrome 配置文件里，每 15 秒重试一次。需要某个实例时调用 <code>POST /v1/extension/prefer</code>，或在那个配置文件的扩展选项页点「设为首选」。</td></tr>
  {{end}}
</table>
<p class="note">Agent 请用 <code>POST /v1/status</code>（Bearer Token）读取 JSON 的 <code>version_match</code>；版本不匹配时命令返回
<code>2105</code>，<code>data.hint</code> 与本页提示相同。文档：<code>go-web-debug-tool/docs/EXTENSION_VERSION_MATCH.md</code>。</p>
</body>
</html>`

type statusPageView struct {
	Level               string
	Headline            string
	Hint                string
	Steps               []string
	Match               string
	Compatible          bool
	BridgeVersion       string
	ProtocolVersion     int
	MinExtensionVersion string
	AutoReload          bool
	Connected           bool
	ExtensionID         string
	ExtensionVersion    string
	ExtensionProtocol   int
	Capabilities        int
	InstanceID          string
	PreferredInstance   string
	PreferredPending    bool
	Waiting             []extensionInstance
}

var statusPage = template.Must(template.New("status").Parse(statusPageTemplate))

// statusPageSteps 按匹配结果给出人工处理步骤（与 hint 互补：hint 说明原因，这里是操作顺序）。
func statusPageSteps(match string) []string {
	switch match {
	case MatchExtensionOutdated:
		return []string{
			"桥接会自动让扩展重载一次（重新读取磁盘上的脚本），等几秒后刷新本页。",
			"仍不一致：在 Chrome 地址栏打开 chrome://extensions，开启开发者模式，找到「GoWebDebugTool Non-CDP Bridge」点「重新加载」。",
			"磁盘源码还没有更新：git pull 后重复上一步；脚本里也可调用 POST /v1/extension/reload。",
		}
	case MatchExtensionTooOld:
		return []string{
			"在 Chrome 地址栏打开 chrome://extensions，开启开发者模式。",
			"找到「GoWebDebugTool Non-CDP Bridge」点「重新加载」。",
			"仍提示过旧：先「移除」，再「加载已解压的扩展程序」，选择仓库里的 chrome_plugin_none_cdp 目录。",
		}
	case MatchBridgeOutdated:
		return []string{
			"重新编译桥接：go build -o /tmp/gowebplugin ./chrome_plugin_none_cdp/cmd/gowebplugin。",
			"重启桥接进程；共享桥接重启前先查 /v1/pages/list，确认没有别的会话在用。",
			"MCP 二进制（gowebplugin -mcp）也要替换，并重启 Agent / MCP 客户端。",
		}
	case MatchProtocolMismatch:
		return []string{
			"把扩展与桥接更新到同一版本：git pull。",
			"重载扩展（chrome://extensions），重建并重启桥接。",
		}
	case MatchUnknown:
		return []string{
			"在 chrome://extensions 重新加载扩展；仍不行就移除后重新「加载已解压的扩展程序」。",
		}
	case MatchDisconnected:
		return []string{
			"确认已按 README 在 chrome://extensions 加载 chrome_plugin_none_cdp。",
			"打开一次扩展选项页 chrome-extension://<扩展 ID>/options.html 唤醒 Service Worker，扩展会自动重连。",
			"同一份扩展加载在多个 Chrome 配置文件里时，等待中的实例 15 秒左右会自动接上；要指定某个配置文件，调用 POST /v1/extension/prefer。",
			"等 20~60 秒后刷新本页。",
		}
	}
	return nil
}

func statusPageHeadline(m VersionMatch) (level, headline string) {
	switch m.Match {
	case MatchOK:
		return "ok", "版本匹配：扩展 " + m.ExtensionVersion + " = 桥接 " + m.BridgeVersion
	case MatchExtensionOutdated:
		return "warn", "Chrome 插件版本过旧：扩展 " + m.ExtensionVersion + " < 桥接 " + m.BridgeVersion
	case MatchExtensionTooOld:
		return "err", "Chrome 插件版本过旧：扩展 " + m.ExtensionVersion + " < 最低要求 " + m.MinExtensionVersion + "（桥接 " + m.BridgeVersion + "）"
	case MatchBridgeOutdated:
		return "warn", "桥接版本过旧：扩展 " + m.ExtensionVersion + " > 桥接 " + m.BridgeVersion
	case MatchProtocolMismatch:
		return "err", "协议版本不一致：扩展协议 " + strconv.Itoa(m.ExtensionProtocol) + " ≠ 桥接协议 " + strconv.Itoa(m.ProtocolVersion)
	case MatchUnknown:
		return "err", "扩展未上报版本（过旧）"
	default:
		return "warn", "扩展未连接"
	}
}

// handleStatusPage 渲染 GET /。不需要 Token：页面只展示版本与连接状态，不含 Token、受管页地址；
// 仍受 hostGuard 的 Host 校验与 loopback 监听约束，不发 CORS 头，第三方网页读不到内容。
func (s *Server) handleStatusPage(w http.ResponseWriter, _ *http.Request) {
	status := s.hub.Status()
	match, _ := status["version_match"].(VersionMatch)
	level, headline := statusPageHeadline(match)
	view := statusPageView{
		Level:               level,
		Headline:            headline,
		Hint:                match.Hint,
		Steps:               statusPageSteps(match.Match),
		Match:               match.Match,
		Compatible:          match.Compatible,
		BridgeVersion:       match.BridgeVersion,
		ProtocolVersion:     match.ProtocolVersion,
		MinExtensionVersion: match.MinExtensionVersion,
		AutoReload:          status["auto_reload_outdated_extension"] == true,
		Connected:           status["extension_connected"] == true,
		ExtensionVersion:    match.ExtensionVersion,
		ExtensionProtocol:   match.ExtensionProtocol,
		Capabilities:        len(match.Capabilities),
	}
	if id, ok := status["extension_id"].(string); ok {
		view.ExtensionID = id
	}
	// 多实例：在线实例、首选实例与等待中的其它配置文件里的实例
	view.InstanceID, _ = status["extension_instance_id"].(string)
	view.PreferredInstance, _ = status["preferred_instance_id"].(string)
	view.PreferredPending = status["preferred_instance_pending"] == true
	if instances, ok := status["extension_instances"].([]extensionInstance); ok {
		for _, instance := range instances {
			if instance.State != "active" {
				view.Waiting = append(view.Waiting, instance)
			}
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
	_ = statusPage.Execute(w, view)
}
