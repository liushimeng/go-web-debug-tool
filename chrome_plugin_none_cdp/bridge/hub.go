package bridge

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// maxExtensionMessageBytes is the websocket read limit for one extension
// message. A full-page screenshot answers with one base64 PNG per viewport
// slice, so the limit is far above the size of a normal command result.
const maxExtensionMessageBytes = 64 << 20

// autoReloadDelay 是桥接在 hello_ok 之后等多久才让过旧的扩展自重载：给扩展留出处理
// hello_ok / config 推送的时间，此时连接刚建立、在途命令最少。
const autoReloadDelay = time.Second

// Hub owns the single controlling extension and all in-flight command waiters.
type Hub struct {
	mu               sync.RWMutex
	writeMu          sync.Mutex
	conn             *websocket.Conn
	extensionID      string
	extensionVersion string
	remoteAddr       string
	pending          map[string]chan CommandResult
	closeOnce        sync.Once
	idleCloseMS      int64

	// 版本匹配：hello 之后按扩展上报的版本 / 协议 / 能力判定；不匹配时 Call 在桥接就拒绝命令（2105）
	match         VersionMatch
	statusPageURL string
	autoReload    bool
	// autoReloaded 记录已经自动重载过的扩展版本：磁盘源码仍是旧版时重载后还是旧版，不会再触发第二次
	autoReloaded map[string]bool
	logger       *log.Logger

	// 录制帧 / 光标 / 采集结束回调（由 Server 注入录制管理器）
	onFrame        func(FrameMessage)
	onCursor       func(CursorMessage)
	onRecordingEnd func(RecordingEndMessage)
	onDisconnect   func()
}

func NewHub() *Hub {
	return &Hub{pending: make(map[string]chan CommandResult), match: DisconnectedMatch(), autoReloaded: make(map[string]bool)}
}

// SetAutoReload 决定桥接是否对落后于自己的扩展（>= MinExtensionVersion）自动发一次 extension_reload。
func (h *Hub) SetAutoReload(enabled bool) {
	h.mu.Lock()
	h.autoReload = enabled
	h.mu.Unlock()
}

// SetStatusPageURL 是写给用户的桥接诊断页地址，随 2105 与 /v1/status 下发。
func (h *Hub) SetStatusPageURL(url string) {
	h.mu.Lock()
	h.statusPageURL = url
	h.mu.Unlock()
}

// SetLogger 可选：记录扩展连接的版本匹配结果与自动重载动作。
func (h *Hub) SetLogger(logger *log.Logger) {
	h.mu.Lock()
	h.logger = logger
	h.mu.Unlock()
}

func (h *Hub) logf(format string, args ...any) {
	h.mu.RLock()
	logger := h.logger
	h.mu.RUnlock()
	if logger != nil {
		logger.Printf(format, args...)
	}
}

// SetIdleCloseMS stores the managed-tab idle timeout that is pushed to the
// extension on every (re)connect and whenever it changes at runtime.
func (h *Hub) SetIdleCloseMS(ms int) {
	h.mu.Lock()
	h.idleCloseMS = int64(ms)
	h.mu.Unlock()
}

func (h *Hub) IdleCloseMS() int64 {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.idleCloseMS
}

func (h *Hub) configMessage() map[string]any {
	return map[string]any{"type": "config", "idle_close_ms": h.IdleCloseMS()}
}

// Notify sends a non-command message to the connected extension. It is
// fire-and-forget: a disconnected extension simply misses it and receives
// the same configuration again after its next hello.
func (h *Hub) Notify(value any) error {
	h.mu.RLock()
	conn := h.conn
	h.mu.RUnlock()
	if conn == nil {
		return errors.New("extension disconnected")
	}
	return h.writeJSON(conn, value)
}

type extensionHello struct {
	Type             string `json:"type"`
	Token            string `json:"token"`
	ExtensionID      string `json:"extension_id"`
	ExtensionVersion string `json:"extension_version"`
	// ProtocolVersion / Capabilities 由 >= 0.8.0 的扩展上报；早期扩展留空，桥接按内置表判定。
	ProtocolVersion int      `json:"protocol_version"`
	Capabilities    []string `json:"capabilities"`
}

// Run performs post-upgrade authentication and owns the websocket read loop.
func (h *Hub) Run(conn *websocket.Conn, expectedToken string) error {
	conn.SetReadLimit(maxExtensionMessageBytes)
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	var hello extensionHello
	if err := conn.ReadJSON(&hello); err != nil {
		return fmt.Errorf("read extension hello: %w", err)
	}
	if hello.Type != "hello" || !tokenEqual(hello.Token, expectedToken) {
		return errors.New("extension authentication failed")
	}
	// 版本匹配在发布连接之前算好：发布之后到达的第一条命令就应当看到判定结果。
	match := MatchVersion(hello.ExtensionVersion, hello.ProtocolVersion, hello.Capabilities)
	// Publish the connection before announcing it. A caller that reacts to
	// hello_ok by sending a command must never be told the extension is not
	// connected, so the swap happens first and hello_ok goes out afterwards.
	h.mu.Lock()
	old := h.conn
	h.conn = conn
	h.extensionID = hello.ExtensionID
	h.extensionVersion = hello.ExtensionVersion
	h.remoteAddr = conn.RemoteAddr().String()
	h.match = match
	// Every waiter registered so far was bound to the connection being replaced
	// and can never be answered, so take them over together with the swap.
	var stale map[string]chan CommandResult
	if old != nil {
		stale, h.pending = h.pending, make(map[string]chan CommandResult)
	}
	autoReload, alreadyReloaded := h.autoReload, h.autoReloaded[hello.ExtensionVersion]
	if h.autoReload && match.ReloadAdvised && !alreadyReloaded {
		h.autoReloaded[hello.ExtensionVersion] = true
	}
	h.mu.Unlock()
	if old != nil {
		_ = old.Close()
		for _, ch := range stale {
			complete(ch, CommandResult{OK: false, Code: CodeExtensionDisconnected,
				Message: "extension reconnected while the command was in flight"})
		}
	}
	if match.Match == MatchOK {
		h.logf("extension connected: version=%s protocol=%d capabilities=%d match=ok", hello.ExtensionVersion, match.ExtensionProtocol, len(match.Capabilities))
	} else {
		h.logf("extension connected: version=%s protocol=%d capabilities=%d match=%s: %s", hello.ExtensionVersion, match.ExtensionProtocol, len(match.Capabilities), match.Match, match.Hint)
	}
	// hello_ok 把匹配结果带回给扩展（>= 0.8.0 的扩展据此在选项页、工具栏角标与受管 Tab 标题上提示；
	// 旧扩展忽略未知字段）。reload_advised 表示桥接随后会自动发一次 extension_reload。
	if err := h.writeJSON(conn, map[string]any{
		"type": "hello_ok", "extension_id": hello.ExtensionID,
		"bridge_version": match.BridgeVersion, "protocol_version": match.ProtocolVersion,
		"min_extension_version": match.MinExtensionVersion, "version_match": match.Match,
		"compatible": match.Compatible, "reload_advised": autoReload && match.ReloadAdvised,
		"hint": match.Hint,
	}); err != nil {
		return err
	}
	// Push the managed-tab idle policy right after authentication so a
	// Service Worker that restarted after memory eviction gets it again.
	_ = h.writeJSON(conn, h.configMessage())
	if autoReload && match.ReloadAdvised && !alreadyReloaded {
		go h.autoReloadExtension(hello.ExtensionVersion)
	}

	defer func() {
		if h.detach(conn) {
			h.failAll(CommandResult{OK: false, Code: CodeExtensionDisconnected, Message: "extension disconnected"})
		}
	}()

	_ = conn.SetReadDeadline(time.Now().Add(90 * time.Second))
	conn.SetPongHandler(func(string) error {
		return conn.SetReadDeadline(time.Now().Add(90 * time.Second))
	})
	pingDone := make(chan struct{})
	defer close(pingDone)
	go h.pingLoop(conn, pingDone)

	for {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			return err
		}
		_ = conn.SetReadDeadline(time.Now().Add(90 * time.Second))
		var head struct {
			Type string `json:"type"`
			ID   string `json:"id"`
		}
		if err := json.Unmarshal(raw, &head); err != nil {
			continue
		}
		switch head.Type {
		case "frame":
			var msg FrameMessage
			if err := json.Unmarshal(raw, &msg); err == nil && h.onFrame != nil {
				h.onFrame(msg)
			}
		case "cursor":
			var msg CursorMessage
			if err := json.Unmarshal(raw, &msg); err == nil && h.onCursor != nil {
				h.onCursor(msg)
			}
		case "recording_end":
			var msg RecordingEndMessage
			if err := json.Unmarshal(raw, &msg); err == nil && h.onRecordingEnd != nil {
				h.onRecordingEnd(msg)
			}
		case "result":
			if head.ID == "" {
				continue
			}
			var result CommandResult
			if err := json.Unmarshal(raw, &result); err != nil {
				continue
			}
			h.mu.RLock()
			ch := h.pending[result.ID]
			h.mu.RUnlock()
			if ch != nil {
				complete(ch, result)
			}
		default:
			// pong / hello 等其它消息沿用旧行为：忽略
		}
	}
}

func (h *Hub) pingLoop(conn *websocket.Conn, done <-chan struct{}) {
	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			// Application-level websocket traffic also wakes the MV3 Service Worker.
			err := h.writeJSON(conn, map[string]any{"type": "ping"})
			if err != nil {
				_ = conn.Close()
				return
			}
		case <-done:
			return
		}
	}
}

func (h *Hub) detach(conn *websocket.Conn) bool {
	h.mu.Lock()
	current := h.conn == conn
	if current {
		h.conn = nil
		h.extensionID = ""
		h.extensionVersion = ""
		h.remoteAddr = ""
		h.match = DisconnectedMatch()
	}
	onDisconnect := h.onDisconnect
	h.mu.Unlock()
	_ = conn.Close()
	if current && onDisconnect != nil {
		onDisconnect()
	}
	return current
}

func (h *Hub) failAll(result CommandResult) {
	h.mu.Lock()
	pending := h.pending
	h.pending = make(map[string]chan CommandResult)
	h.mu.Unlock()
	for _, ch := range pending {
		complete(ch, result)
	}
}

// currentMatch 返回当前连接的版本判定（未连接时为 disconnected）。
func (h *Hub) currentMatch() (VersionMatch, string) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.match, h.statusPageURL
}

// mismatchResult 把版本门禁的拒绝原因包成 2105 结果；data 原样进入 REST / MCP 信封。
func mismatchResult(err *MismatchError, statusPageURL, pageID string) CommandResult {
	data := map[string]any{
		"reason": err.Reason, "action": err.Action, "match": err.Match,
		"extension_version": err.ExtensionVersion, "bridge_version": err.BridgeVersion,
		"min_extension_version": err.MinExtensionVersion, "protocol_version": err.ProtocolVersion,
		"bridge_protocol_version": ProtocolVersion,
		"hint":                    err.Hint, "status_page": statusPageURL,
	}
	if err.RequiredVersion != "" {
		data["required_version"] = err.RequiredVersion
	}
	if pageID != "" {
		data["page_id"] = pageID
	}
	return CommandResult{OK: false, Code: CodeExtensionVersionMismatch, Message: err.Error(), Data: data}
}

// autoReloadExtension 让落后于桥接的扩展重载一次（重新读取磁盘上的脚本），随后它会以新版本重连。
// 调用方已按扩展版本做过一次性守卫；这里再核对一次当前判定，避免把重载发给中途换上来的新连接。
func (h *Hub) autoReloadExtension(version string) {
	time.Sleep(autoReloadDelay)
	if match, _ := h.currentMatch(); match.Match != MatchExtensionOutdated {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	result := h.Call(ctx, "extension_reload", "", nil)
	h.logf("auto reload of outdated extension %s: ok=%v code=%d %s", version, result.OK, result.Code, result.Message)
}

// Call sends one command and waits for its matching response or cancellation.
func (h *Hub) Call(ctx context.Context, action, pageID string, params map[string]any) CommandResult {
	id, err := commandID()
	if err != nil {
		return CommandResult{OK: false, Code: CodeInternal, Message: err.Error()}
	}
	ch := make(chan CommandResult, 1)
	h.mu.Lock()
	conn := h.conn
	if conn == nil {
		h.mu.Unlock()
		return CommandResult{OK: false, Code: CodeExtensionDisconnected, Message: "Chrome extension is not connected"}
	}
	// 版本门禁：当前扩展不认识的命令不出桥接，直接以 2105 说明原因与处理步骤
	if mismatch := h.match.CheckCommand(action, params); mismatch != nil {
		page := h.statusPageURL
		h.mu.Unlock()
		return mismatchResult(mismatch, page, pageID)
	}
	h.pending[id] = ch
	h.mu.Unlock()

	cmd := Command{Type: "command", ID: id, Action: action, PageID: pageID, Params: params}
	if err := h.writeJSON(conn, cmd); err != nil {
		h.removePending(id)
		_ = conn.Close()
		return CommandResult{OK: false, Code: CodeExtensionDisconnected, Message: "write to Chrome extension failed"}
	}
	defer h.removePending(id)

	select {
	case result := <-ch:
		return result
	case <-ctx.Done():
		// Best-effort cancellation prevents a disconnected MCP caller from leaving
		// a human-wait polling loop running in the extension. Non-idempotent page
		// actions are never replayed, so their outcome may be unknown after cancel.
		_ = h.writeJSON(conn, map[string]any{"type": "cancel", "id": id})
		code := CodeCommandTimeout
		message := "extension command timed out"
		if action == "wait_human" {
			code = CodeHumanWaitTimeout
			message = "human wait timed out; the page is still waiting for manual action"
		}
		if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
			code = CodeActionFailed
			message = "command canceled"
		}
		return CommandResult{OK: false, Code: code, Message: message}
	}
}

func (h *Hub) removePending(id string) {
	h.mu.Lock()
	delete(h.pending, id)
	h.mu.Unlock()
}

func (h *Hub) writeJSON(conn *websocket.Conn, value any) error {
	h.writeMu.Lock()
	defer h.writeMu.Unlock()
	_ = conn.SetWriteDeadline(time.Now().Add(15 * time.Second))
	return conn.WriteJSON(value)
}

// Status 汇总桥接与扩展的连接 / 版本状态。version_match 是权威判定（见 compat.go）；
// bridge_version / extension_outdated 为早期字段，保留给既有调用方。
func (h *Hub) Status() map[string]any {
	h.mu.RLock()
	defer h.mu.RUnlock()
	connected := h.conn != nil
	status := map[string]any{"extension_connected": connected, "mode": "chrome_extension_none_cdp"}
	status["bridge_version"] = ExtensionVersion
	status["version_match"] = h.match
	if h.statusPageURL != "" {
		status["status_page"] = h.statusPageURL
	}
	status["auto_reload_outdated_extension"] = h.autoReload
	if connected {
		status["extension_id"] = h.extensionID
		status["extension_version"] = h.extensionVersion
		status["extension_remote_addr"] = h.remoteAddr
		// 浏览器里加载的扩展可能落后于桥接（改了源码没在 chrome://extensions 重新加载）：
		// 旧扩展没有的新 info / 错误码不会出现，明确标出来，免得被当成站点问题排查
		if versionLess(h.extensionVersion, ExtensionVersion) {
			status["extension_outdated"] = true
		}
	}
	return status
}

func (h *Hub) Close() {
	h.closeOnce.Do(func() {
		h.mu.Lock()
		conn := h.conn
		h.conn = nil
		h.match = DisconnectedMatch()
		h.mu.Unlock()
		if conn != nil {
			h.writeMu.Lock()
			_ = conn.WriteControl(websocket.CloseMessage,
				websocket.FormatCloseMessage(websocket.CloseGoingAway, "bridge shutting down"), time.Now().Add(time.Second))
			h.writeMu.Unlock()
			_ = conn.Close()
		}
		h.failAll(CommandResult{OK: false, Code: CodeExtensionDisconnected, Message: "bridge shutting down"})
	})
}

func complete(ch chan CommandResult, result CommandResult) {
	select {
	case ch <- result:
	default:
	}
}

func commandID() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return "req_" + hex.EncodeToString(buf), nil
}

// Ensure the command payload stays JSON serializable before it reaches the wire.
func normalizeParams(params map[string]any) (map[string]any, error) {
	if params == nil {
		return map[string]any{}, nil
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	var normalized map[string]any
	if err := json.Unmarshal(raw, &normalized); err != nil {
		return nil, err
	}
	return normalized, nil
}

// SetRecordingHooks 注册录制帧、光标与采集结束的处理器。
func (h *Hub) SetRecordingHooks(onFrame func(FrameMessage), onCursor func(CursorMessage), onEnd func(RecordingEndMessage)) {
	h.mu.Lock()
	h.onFrame, h.onCursor, h.onRecordingEnd = onFrame, onCursor, onEnd
	h.mu.Unlock()
}

// SetDisconnectHook 注册扩展断连回调（用于把在录会话标记为中断并合成已收帧）。
func (h *Hub) SetDisconnectHook(fn func()) {
	h.mu.Lock()
	h.onDisconnect = fn
	h.mu.Unlock()
}
