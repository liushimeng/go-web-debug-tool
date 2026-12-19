package bridge

// ExtensionVersion 是插件模式的版本号：桥接、MCP 进程与 MV3 扩展（manifest.json）三方必须一致。
// 运行期由 compat.go 的 MatchVersion 比对浏览器里实际加载的扩展版本，不一致时命令被拒（2105）
// 并在所有提示面上给出处理步骤；bridge/manifest_test.go 断言磁盘上的 manifest 与此一致。
const ExtensionVersion = "0.8.2"

const (
	CodeOK                    = 0
	CodeInvalidJSON           = 1000
	CodeInvalidParam          = 1001
	CodeUnauthorized          = 1002
	CodePageNotFound          = 2000
	CodeActionFailed          = 2002
	CodeExtensionDisconnected = 2100
	CodeCommandTimeout        = 2101
	CodeHumanWaitTimeout      = 2102
	// CodeCaptureFailed reports a screenshot that could not be captured or
	// composed: the visible window capture failed or the stitched full-page
	// image exceeded the pixel budget.
	CodeCaptureFailed = 2103
	// CodeNavigationFailed is reported by the extension when a navigation ended
	// on Chrome's error page: DNS failure, unreachable host, a reset or timed
	// out connection, or a TLS error. Unlike 2101 it is final for that URL; the
	// page never finishes loading and no script can run on it.
	CodeNavigationFailed = 2004
	CodeInternal         = 3000
	// CodeRecordingFailed 录制专用失败：会话不存在/冲突、采集失败、合成失败、输出目录不可写。
	// 与根工程 CDP 模式同号，客户端可以共用一套错误处理。
	CodeRecordingFailed = 2104
	// CodeExtensionVersionMismatch 版本不匹配：浏览器里运行的扩展与桥接 / 协议不一致，或该扩展版本
	// 不认识这条命令。命令在桥接就被拒绝，不会发给扩展；data 带处理步骤（hint）与诊断页地址。
	CodeExtensionVersionMismatch = 2105
)

// Envelope is shared by the REST API and the MCP HTTP client.
type Envelope struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

// Command is the single request shape sent to the extension Service Worker.
type Command struct {
	Type   string         `json:"type"`
	ID     string         `json:"id"`
	Action string         `json:"action"`
	PageID string         `json:"page_id,omitempty"`
	Params map[string]any `json:"params,omitempty"`
}

// CommandResult correlates an extension response with its original request.
type CommandResult struct {
	Type    string `json:"type"`
	ID      string `json:"id"`
	OK      bool   `json:"ok"`
	Code    int    `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
	Data    any    `json:"data,omitempty"`
}

type pageRequest struct {
	PageID string         `json:"page_id"`
	Params map[string]any `json:"params,omitempty"`
}

type newPageRequest struct {
	URL       string `json:"url"`
	Active    *bool  `json:"active,omitempty"`
	TimeoutMS int    `json:"timeout_ms,omitempty"`
	// KeepFailed keeps a tab whose navigation ended on Chrome's error page
	// open for manual inspection; by default the extension closes it.
	KeepFailed *bool `json:"keep_failed,omitempty"`
}

type controlRequest struct {
	PageID string         `json:"page_id"`
	Action string         `json:"action"`
	Params map[string]any `json:"params,omitempty"`
}

type lookRequest struct {
	PageID string         `json:"page_id"`
	Info   string         `json:"info"`
	Params map[string]any `json:"params,omitempty"`
}

type configRequest struct {
	IdleCloseMS *int `json:"idle_close_ms,omitempty"`
}

// preferRequest 是 POST /v1/extension/prefer 的请求体；字段必须出现，空串表示取消首选。
type preferRequest struct {
	InstanceID *string `json:"instance_id"`
}

type waitHumanRequest struct {
	PageID    string         `json:"page_id"`
	TimeoutMS int            `json:"timeout_ms,omitempty"`
	Message   string         `json:"message,omitempty"`
	Ready     map[string]any `json:"ready"`
}

// FrameMessage 是扩展 Worker 逐帧回传的 JPEG 画面（base64）。
// t 为扩展侧录制起点以来的毫秒数；桥按到达时刻写入录制器时间轴。
type FrameMessage struct {
	Type        string `json:"type"`
	RecordingID string `json:"recording_id"`
	Seq         int    `json:"seq"`
	T           int64  `json:"t"`
	Width       int    `json:"width"`
	Height      int    `json:"height"`
	Data        string `json:"data"`
}

// CursorMessage 把动作的 CSS 坐标传给桥，供虚拟光标/点击涟漪叠层使用。
type CursorMessage struct {
	Type        string  `json:"type"`
	RecordingID string  `json:"recording_id"`
	Kind        string  `json:"kind"` // move | set | ripple
	X           float64 `json:"x"`
	Y           float64 `json:"y"`
}

// RecordingEndMessage 表示采集侧结束（正常停止、Tab 关闭、采集轨结束、错误）。
type RecordingEndMessage struct {
	Type          string `json:"type"`
	RecordingID   string `json:"recording_id"`
	Reason        string `json:"reason"`
	Frames        int    `json:"frames"`
	Dropped       int    `json:"dropped"`
	Hidden        int    `json:"hidden"`
	CaptureErrors int    `json:"capture_errors"`
}
