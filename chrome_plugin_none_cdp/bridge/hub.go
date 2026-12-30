package bridge

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sort"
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

// busyProbeTimeout 是新实例来连接时，桥接探测在线实例是否还活着的时限：发一条 ping，这段时间内
// 没有任何回包（Service Worker 被冻结、连接半死）就把在线连接当作失效，允许新实例顶替。
const busyProbeTimeout = 2 * time.Second

// busyRetryMS 随 hello_busy 下发：被劝退的实例等这么久再来试，在线实例消失后至多这么久完成切换。
const busyRetryMS = 15000

// maxTrackedInstances 是 /v1/status 里最多列出的扩展实例数（每个 Chrome 配置文件一个）。
const maxTrackedInstances = 32

// errExtensionBusy：新来的实例被劝退（另一个实例在线），连接已关闭。
var errExtensionBusy = errors.New("extension instance asked to wait: another extension instance is active")

// extensionInstance 是 /v1/status 里列出的一个扩展实例（一个 Chrome 配置文件里的 Service Worker）。
type extensionInstance struct {
	ID         string    `json:"instance_id"`
	Version    string    `json:"extension_version"`
	State      string    `json:"state"` // active：在线；waiting：已见过、正在退避等待
	LastSeen   time.Time `json:"-"`
	LastSeenAt string    `json:"last_seen"`
}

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

	// 多实例：同一份解压扩展可以同时加载在多个 Chrome 配置文件里（扩展 ID 相同），每个配置文件的
	// Service Worker 都会来连桥接。hello 里的 instance_id 区分它们；同一时刻只有一个实例在线，
	// 其余实例收到 hello_busy 后退避等待，不再互相顶替（否则每秒互换一次，在途命令全部 2100）。
	instanceID        string // 在线实例的 instance_id；早期扩展不上报时为空
	preferredInstance string // /v1/extension/prefer 或选项页「设为首选」指定的实例，空串表示不指定
	// activity 是在线连接收到的报文数，probeActive 据此判断它是否还活着。不用时间戳：Windows 上时钟粒度约 15 毫秒，
	// 回包可能与探测落在同一刻，比较时间会把它当成没有回包。
	activity    uint64
	instances   map[string]*extensionInstance
	busyRejects int // 本次运行以来被劝退的 hello 次数
	// newcomerReloaded 记录已经劝退并重载过的扩展版本：被劝退的过旧实例也各有一次自愈机会，
	// 磁盘源码仍是旧版时不会循环（与 autoReloaded 分开计数，两条路径互不占用对方的机会）。
	newcomerReloaded map[string]bool
	// busyLogged 记录已经写过日志的「被劝退的实例 → 在线实例」组合：等待中的实例每 15 秒来一次，
	// 只在组合第一次出现时记一条，不按次数刷屏。
	busyLogged   map[string]bool
	probeTimeout time.Duration

	// 录制帧 / 光标 / 采集结束回调（由 Server 注入录制管理器）
	onFrame        func(FrameMessage)
	onCursor       func(CursorMessage)
	onRecordingEnd func(RecordingEndMessage)
	onDisconnect   func()
}

func NewHub() *Hub {
	return &Hub{pending: make(map[string]chan CommandResult), match: DisconnectedMatch(), autoReloaded: make(map[string]bool),
		instances: make(map[string]*extensionInstance), newcomerReloaded: make(map[string]bool),
		busyLogged: make(map[string]bool), probeTimeout: busyProbeTimeout}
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
	// InstanceID 区分加载了同一份扩展的多个 Chrome 配置文件（扩展存 chrome.storage.local 的随机 ID）；
	// 早期扩展不上报。Prefer 为 true 表示这是人在该配置文件的选项页点了「设为首选」。
	InstanceID string `json:"instance_id"`
	Prefer     bool   `json:"prefer"`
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
	// 多实例仲裁：已有健康实例在线时，别的配置文件来的连接被劝退（hello_busy），不顶替在线连接。
	if err := h.admit(conn, &hello, match); err != nil {
		return err
	}
	// Publish the connection before announcing it. A caller that reacts to
	// hello_ok by sending a command must never be told the extension is not
	// connected, so the swap happens first and hello_ok goes out afterwards.
	h.mu.Lock()
	old := h.conn
	replacedInstance := h.instanceID
	h.conn = conn
	h.extensionID = hello.ExtensionID
	h.extensionVersion = hello.ExtensionVersion
	h.remoteAddr = conn.RemoteAddr().String()
	h.match = match
	h.instanceID = hello.InstanceID
	h.setInstanceStateLocked(replacedInstance, "", "waiting")
	h.setInstanceStateLocked(hello.InstanceID, hello.ExtensionVersion, "active")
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
	// 日志带上实例 ID 与被顶替的实例：多配置文件时据此分清「同一实例重连 / 重载」与「另一个配置文件顶上来」。
	replaced := ""
	if replacedInstance != "" {
		replaced = " replaced=" + replacedInstance
	}
	if match.Match == MatchOK {
		h.logf("extension connected: instance=%s version=%s protocol=%d capabilities=%d match=ok%s",
			hello.InstanceID, hello.ExtensionVersion, match.ExtensionProtocol, len(match.Capabilities), replaced)
	} else {
		h.logf("extension connected: instance=%s version=%s protocol=%d capabilities=%d match=%s: %s",
			hello.InstanceID, hello.ExtensionVersion, match.ExtensionProtocol, len(match.Capabilities), match.Match, match.Hint)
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
			h.logf("extension link lost: instance=%s (in-flight commands failed with 2100)", hello.InstanceID)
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
		h.touch(conn)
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
		h.setInstanceStateLocked(h.instanceID, "", "waiting")
		h.instanceID = ""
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

// CheckCommand 暴露版本门禁给「组合命令」使用（例如 record 的参数级门禁）。
// 未连接时返回 disconnected 判定，调用方应把它交给正常的 Call 处理（2100）。
func (h *Hub) CheckCommand(action string, params map[string]any) *MismatchError {
	h.mu.RLock()
	match := h.match
	h.mu.RUnlock()
	return match.CheckCommand(action, params)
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

// setInstanceStateLocked 更新某个实例在 /v1/status 里的状态；空 ID（早期扩展不上报）不记录，空版本保留已知版本。
func (h *Hub) setInstanceStateLocked(instanceID, version, state string) {
	if instanceID == "" {
		return
	}
	now := time.Now()
	instance := h.instances[instanceID]
	if instance == nil {
		if len(h.instances) >= maxTrackedInstances {
			return
		}
		instance = &extensionInstance{ID: instanceID}
		h.instances[instanceID] = instance
	}
	if version != "" {
		instance.Version = version
	}
	instance.State = state
	instance.LastSeen = now
	instance.LastSeenAt = now.UTC().Format(time.RFC3339)
}

// touch 记录在线连接又收到了一条报文：probeActive 据此判断在线实例是否还活着。
func (h *Hub) touch(conn *websocket.Conn) {
	h.mu.Lock()
	if h.conn == conn {
		h.activity++
		if instance := h.instances[h.instanceID]; instance != nil {
			instance.LastSeen = time.Now()
			instance.LastSeenAt = instance.LastSeen.UTC().Format(time.RFC3339)
		}
	}
	h.mu.Unlock()
}

// probeActive 向在线连接发一条 ping，probeTimeout 内有任何回包就算活着。
func (h *Hub) probeActive(active *websocket.Conn) bool {
	h.mu.RLock()
	timeout, before := h.probeTimeout, h.activity
	h.mu.RUnlock()
	h.writeMu.Lock()
	_ = active.SetWriteDeadline(time.Now().Add(timeout))
	err := active.WriteJSON(map[string]any{"type": "ping"})
	h.writeMu.Unlock()
	if err != nil {
		return false
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		h.mu.RLock()
		current, activity := h.conn, h.activity
		h.mu.RUnlock()
		if current != active {
			return false
		}
		if activity != before {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

// Prefer 指定首选实例：它下次来连接时顶替当前在线的实例，其它实例一律等待；空串取消指定（先到先得）。
func (h *Hub) Prefer(instanceID string) {
	h.mu.Lock()
	h.preferredInstance = instanceID
	h.mu.Unlock()
}

// admit 决定一条新连接能否接管桥接：
//   - 没有实例在线，或来的是在线实例自己的重连：接管；
//   - 来的是首选实例（REST /v1/extension/prefer，或它在选项页点了「设为首选」）：接管；
//   - 在线实例还活着（ping 有回包）：新连接被劝退，在线连接与在途命令不受影响；
//   - 在线实例没有回包（Service Worker 被冻结、连接半死）：当作失效，允许接管。
//
// 早期扩展不上报 instance_id，按「另一实例」处理：它们每秒重连一次也不再有互换风暴。
func (h *Hub) admit(conn *websocket.Conn, hello *extensionHello, match VersionMatch) error {
	h.mu.Lock()
	h.setInstanceStateLocked(hello.InstanceID, hello.ExtensionVersion, "waiting")
	active := h.conn
	activeInstance := h.instanceID
	if hello.InstanceID != "" && (hello.Prefer || hello.InstanceID == h.preferredInstance) {
		if hello.Prefer {
			h.preferredInstance = hello.InstanceID
		}
		h.mu.Unlock()
		return nil
	}
	if active == nil {
		h.mu.Unlock()
		return nil
	}
	sameInstance := hello.InstanceID != "" && hello.InstanceID == activeInstance
	preferred := h.preferredInstance
	h.mu.Unlock()
	if sameInstance || !h.probeActive(active) {
		return nil
	}
	reason := "another_instance_active"
	if preferred != "" && hello.InstanceID != "" && hello.InstanceID != preferred {
		reason = "not_preferred"
	}
	h.rejectBusy(conn, hello, match, activeInstance, reason)
	return errExtensionBusy
}

// rejectBusy 劝退一条新连接：告诉它在线实例是谁、过多久再试，然后关闭；在线连接不受影响。
// 被劝退的过旧实例（认识 extension_reload）各有一次自动重载机会，加载到磁盘上的新版后带 instance_id 重连。
func (h *Hub) rejectBusy(conn *websocket.Conn, hello *extensionHello, match VersionMatch, activeInstance, reason string) {
	h.mu.Lock()
	rejects := h.busyRejects + 1
	h.busyRejects = rejects
	reload := h.autoReload && match.ReloadAdvised && !h.newcomerReloaded[hello.ExtensionVersion]
	if reload {
		h.newcomerReloaded[hello.ExtensionVersion] = true
	}
	// 每个「被劝退的实例 → 在线实例」组合只记一条日志（等待中的实例每 15 秒就来一次）
	logKey := hello.InstanceID + "|" + activeInstance
	logNow := !h.busyLogged[logKey]
	h.busyLogged[logKey] = true
	h.mu.Unlock()
	_ = h.writeJSON(conn, map[string]any{
		"type": "hello_busy", "reason": reason, "retry_after_ms": busyRetryMS,
		"active_instance_id": activeInstance,
		"hint":               fmt.Sprintf("另一个 Chrome 配置文件里的扩展实例正在使用桥接，本实例 %d 秒后重试。需要本配置文件时，在本扩展的选项页点「设为首选」，或调用 POST /v1/extension/prefer {\"instance_id\": \"<本实例 ID>\"}。", busyRetryMS/1000),
	})
	if reload {
		h.reloadNewcomer(conn)
	}
	_ = conn.Close()
	if logNow {
		h.logf("extension instance waiting: instance=%q version=%s reason=%s; active instance=%q; rejected hellos since start=%d",
			hello.InstanceID, hello.ExtensionVersion, reason, activeInstance, rejects)
	}
}

// reloadNewcomer 给被劝退的过旧扩展发一条 extension_reload 并等它回执（扩展先回结果、稍后才重载）。
func (h *Hub) reloadNewcomer(conn *websocket.Conn) {
	id, err := commandID()
	if err != nil {
		return
	}
	_ = conn.SetWriteDeadline(time.Now().Add(busyProbeTimeout))
	if err := conn.WriteJSON(Command{Type: "command", ID: id, Action: "extension_reload"}); err != nil {
		return
	}
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	for {
		var result CommandResult
		if err := conn.ReadJSON(&result); err != nil {
			return
		}
		if result.Type == "result" && result.ID == id {
			time.Sleep(autoReloadDelay)
			return
		}
	}
}

// instanceList 是 /v1/status 的 extension_instances：按最近出现时间倒序。
func (h *Hub) instanceList() []extensionInstance {
	list := make([]extensionInstance, 0, len(h.instances))
	for _, instance := range h.instances {
		list = append(list, *instance)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].LastSeen.After(list[j].LastSeen) })
	return list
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
	// 多实例：在线实例、首选实例与见过的各实例（每个 Chrome 配置文件一个）；早期扩展不上报 instance_id
	status["extension_instance_id"] = h.instanceID
	status["extension_instances"] = h.instanceList()
	status["extension_busy_rejects"] = h.busyRejects
	if h.preferredInstance != "" {
		status["preferred_instance_id"] = h.preferredInstance
	}
	if connected && h.preferredInstance != "" && h.preferredInstance != h.instanceID {
		status["preferred_instance_pending"] = true
	}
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
		h.setInstanceStateLocked(h.instanceID, "", "waiting")
		h.instanceID = ""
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
