package bridge

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// maxExtensionMessageBytes is the websocket read limit for one extension
// message. A full-page screenshot answers with one base64 PNG per viewport
// slice, so the limit is far above the size of a normal command result.
const maxExtensionMessageBytes = 64 << 20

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

	// 录制帧 / 光标 / 采集结束回调（由 Server 注入录制管理器）
	onFrame        func(FrameMessage)
	onCursor       func(CursorMessage)
	onRecordingEnd func(RecordingEndMessage)
	onDisconnect   func()
}

func NewHub() *Hub {
	return &Hub{pending: make(map[string]chan CommandResult)}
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
	// Publish the connection before announcing it. A caller that reacts to
	// hello_ok by sending a command must never be told the extension is not
	// connected, so the swap happens first and hello_ok goes out afterwards.
	h.mu.Lock()
	old := h.conn
	h.conn = conn
	h.extensionID = hello.ExtensionID
	h.extensionVersion = hello.ExtensionVersion
	h.remoteAddr = conn.RemoteAddr().String()
	// Every waiter registered so far was bound to the connection being replaced
	// and can never be answered, so take them over together with the swap.
	var stale map[string]chan CommandResult
	if old != nil {
		stale, h.pending = h.pending, make(map[string]chan CommandResult)
	}
	h.mu.Unlock()
	if old != nil {
		_ = old.Close()
		for _, ch := range stale {
			complete(ch, CommandResult{OK: false, Code: CodeExtensionDisconnected,
				Message: "extension reconnected while the command was in flight"})
		}
	}
	if err := h.writeJSON(conn, map[string]any{"type": "hello_ok", "extension_id": hello.ExtensionID}); err != nil {
		return err
	}
	// Push the managed-tab idle policy right after authentication so a
	// Service Worker that restarted after memory eviction gets it again.
	_ = h.writeJSON(conn, h.configMessage())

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

func (h *Hub) Status() map[string]any {
	h.mu.RLock()
	defer h.mu.RUnlock()
	connected := h.conn != nil
	status := map[string]any{"extension_connected": connected, "mode": "chrome_extension_none_cdp"}
	if connected {
		status["extension_id"] = h.extensionID
		status["extension_version"] = h.extensionVersion
		status["extension_remote_addr"] = h.remoteAddr
		// 浏览器里加载的扩展可能落后于桥接（改了源码没在 chrome://extensions 重新加载）：
		// 旧扩展没有的新 info / 错误码不会出现，明确标出来，免得被当成站点问题排查
		status["bridge_version"] = ExtensionVersion
		if versionLess(h.extensionVersion, ExtensionVersion) {
			status["extension_outdated"] = true
		}
	}
	return status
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

func (h *Hub) Close() {
	h.closeOnce.Do(func() {
		h.mu.Lock()
		conn := h.conn
		h.conn = nil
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
