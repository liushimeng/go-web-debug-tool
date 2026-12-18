package bridge

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// 多实例：同一份解压扩展加载在多个 Chrome 配置文件里（扩展 ID 相同），每个配置文件的 Service Worker
// 都会来连桥接。同一时刻只有一个实例在线，其余实例被劝退（hello_busy）后退避等待，不再互相顶替。

const (
	instanceA = "aaaaaaaaaaaaaaaa"
	instanceB = "bbbbbbbbbbbbbbbb"
	instanceC = "cccccccccccccccc"
)

func instanceHello(id, version string) extensionHello {
	return extensionHello{Type: "hello", ExtensionVersion: version, InstanceID: id}
}

// dialHello 用给定的 hello 配对，返回桥接的第一条回复：hello_ok（接管）或 hello_busy（被劝退）。
func dialHello(t *testing.T, s *Server, ts *httptest.Server, hello extensionHello) (*websocket.Conn, map[string]any) {
	t.Helper()
	if hello.Type == "" {
		hello.Type = "hello"
	}
	if hello.Token == "" {
		hello.Token = s.cfg.AuthToken
	}
	if hello.ExtensionID == "" {
		hello.ExtensionID = strings.TrimPrefix(s.cfg.ExtensionOrigin, "chrome-extension://")
	}
	url := "ws" + strings.TrimPrefix(ts.URL, "http") + "/v1/extension/ws"
	conn, _, err := websocket.DefaultDialer.Dial(url, http.Header{"Origin": []string{s.cfg.ExtensionOrigin}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := conn.WriteJSON(hello); err != nil {
		t.Fatal(err)
	}
	var reply map[string]any
	if err := conn.ReadJSON(&reply); err != nil {
		t.Fatalf("read hello reply: %v", err)
	}
	return conn, reply
}

// fakeExtension 让测试连接像 Service Worker 一样工作：回应桥接的 JSON ping（证明自己活着），
// 把命令送进通道。不调用 serve 的连接不回应 ping，相当于已经失效的实例。
type fakeExtension struct {
	conn     *websocket.Conn
	commands chan Command
	mu       sync.Mutex
}

func (f *fakeExtension) send(value any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.conn.WriteJSON(value)
}

func (f *fakeExtension) serve() <-chan Command {
	go func() {
		defer close(f.commands)
		for {
			var msg Command
			if err := f.conn.ReadJSON(&msg); err != nil {
				return
			}
			switch msg.Type {
			case "ping":
				if f.send(map[string]any{"type": "pong"}) != nil {
					return
				}
			case "command":
				if msg.ID != "" {
					f.commands <- msg
				}
			}
		}
	}()
	return f.commands
}

func (f *fakeExtension) answer(command Command, data map[string]any) {
	_ = f.send(CommandResult{Type: "result", ID: command.ID, OK: true, Data: data})
}

func activeInstance(t *testing.T, s *Server, ts *httptest.Server, id string) (*fakeExtension, <-chan Command) {
	t.Helper()
	conn, reply := dialHello(t, s, ts, instanceHello(id, ExtensionVersion))
	if reply["type"] != "hello_ok" {
		t.Fatalf("the first instance must be admitted, got %#v", reply)
	}
	extension := &fakeExtension{conn: conn, commands: make(chan Command, 32)}
	return extension, extension.serve()
}

// statusData 直接取桥接的状态（不经 JSON 往返），实例列表保持类型化，便于断言。
func statusData(t *testing.T, s *Server, _ *httptest.Server) map[string]any {
	t.Helper()
	return s.hub.Status()
}

// expectClosed 断言连接已被桥接关闭：先读完对端已经发来的报文，之后的读取必须以错误结束。
func expectClosed(t *testing.T, conn *websocket.Conn) {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	for i := 0; i < 10; i++ {
		var msg map[string]any
		if err := conn.ReadJSON(&msg); err != nil {
			return
		}
	}
	t.Fatal("the connection is still open")
}

func instanceStates(data map[string]any) map[string]string {
	states := make(map[string]string)
	instances, _ := data["extension_instances"].([]extensionInstance)
	for _, instance := range instances {
		states[instance.ID] = instance.State
	}
	return states
}

func TestHealthyInstanceIsNotSupersededByAnotherInstance(t *testing.T) {
	s, ts := testHTTPServer(t)
	active, commands := activeInstance(t, s, ts, instanceA)

	// 在途命令：另一个实例来连接时不能被 2100 打断
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	resultCh := make(chan CommandResult, 1)
	go func() { resultCh <- s.hub.Call(ctx, "list", "", nil) }()
	var inFlight Command
	select {
	case inFlight = <-commands:
	case <-time.After(2 * time.Second):
		t.Fatal("the command did not reach the active instance")
	}

	second, reply := dialHello(t, s, ts, instanceHello(instanceB, ExtensionVersion))
	if reply["type"] != "hello_busy" {
		t.Fatalf("a healthy instance must not be superseded by another one: %#v", reply)
	}
	if reply["active_instance_id"] != instanceA || reply["retry_after_ms"] != float64(busyRetryMS) {
		t.Fatalf("hello_busy must name the active instance and the retry delay: %#v", reply)
	}
	// 被劝退的连接随即关闭
	expectClosed(t, second)

	active.answer(inFlight, map[string]any{"pages": []any{}})
	if result := <-resultCh; !result.OK {
		t.Fatalf("the in-flight command was interrupted by another instance: %#v", result)
	}

	data := statusData(t, s, ts)
	if data["extension_connected"] != true || data["extension_instance_id"] != instanceA || data["extension_busy_rejects"] != 1 {
		t.Fatalf("status after a rejected hello = %#v", data)
	}
	if states := instanceStates(data); states[instanceA] != "active" || states[instanceB] != "waiting" {
		t.Fatalf("instance states = %#v", states)
	}
	// 诊断页列出等待中的实例与处理办法，且不含 Token
	resp, err := http.Get(ts.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	page, _ := io.ReadAll(resp.Body)
	for _, required := range []string{"在线扩展实例", instanceA, "等待中的扩展实例", instanceB, "/v1/extension/prefer", "先到先得"} {
		if !strings.Contains(string(page), required) {
			t.Fatalf("status page misses %q:\n%s", required, page)
		}
	}
	if strings.Contains(string(page), s.cfg.AuthToken) {
		t.Fatal("status page leaked the token")
	}
}

func TestSilentActiveInstanceIsTreatedAsStaleAndReplaced(t *testing.T) {
	s, ts := testHTTPServer(t)
	// 第一个连接不回应 ping：相当于 Service Worker 被冻结、连接半死
	dialHello(t, s, ts, instanceHello(instanceA, ExtensionVersion))
	started := time.Now()
	_, reply := dialHello(t, s, ts, instanceHello(instanceB, ExtensionVersion))
	if reply["type"] != "hello_ok" {
		t.Fatalf("an instance that no longer answers must be replaced: %#v", reply)
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("replacing a silent instance took %v, the probe must be bounded", elapsed)
	}
	if data := statusData(t, s, ts); data["extension_instance_id"] != instanceB || data["extension_busy_rejects"] != 0 {
		t.Fatalf("status after replacing a silent instance = %#v", data)
	}
}

func TestSameInstanceReconnectSupersedesItsOldConnection(t *testing.T) {
	s, ts := testHTTPServer(t)
	first, _ := dialHello(t, s, ts, instanceHello(instanceA, ExtensionVersion))
	_, reply := dialHello(t, s, ts, instanceHello(instanceA, ExtensionVersion))
	if reply["type"] != "hello_ok" {
		t.Fatalf("a reconnect of the active instance must be admitted at once: %#v", reply)
	}
	// 旧连接被关闭（先收完它还没读的 config 推送）；没有发生劝退
	expectClosed(t, first)
	data := statusData(t, s, ts)
	if data["extension_busy_rejects"] != 0 || data["extension_instance_id"] != instanceA {
		t.Fatalf("status after a same-instance reconnect = %#v", data)
	}
	if states := instanceStates(data); states[instanceA] != "active" {
		t.Fatalf("instance states = %#v", states)
	}
}

// 早期扩展不上报 instance_id：它们每秒重连一次，以前会与在线连接无限互换；现在在线连接健康时一律劝退。
func TestLegacyExtensionWithoutInstanceIDCannotStormTheBridge(t *testing.T) {
	s, ts := testHTTPServer(t)
	active, _ := activeInstance(t, s, ts, instanceA)
	for i := 1; i <= 3; i++ {
		_, reply := dialHello(t, s, ts, extensionHello{ExtensionVersion: ExtensionVersion})
		if reply["type"] != "hello_busy" {
			t.Fatalf("hello without instance_id superseded a healthy instance: %#v", reply)
		}
		if data := statusData(t, s, ts); data["extension_busy_rejects"] != i || data["extension_instance_id"] != instanceA {
			t.Fatalf("status after rejected hello %d = %#v", i, data)
		}
	}
	// 在线连接自始至终可用
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	resultCh := make(chan CommandResult, 1)
	go func() { resultCh <- s.hub.Call(ctx, "list", "", nil) }()
	select {
	case command := <-active.commands:
		active.answer(command, map[string]any{"pages": []any{}})
	case <-time.After(2 * time.Second):
		t.Fatal("the active instance stopped receiving commands")
	}
	if result := <-resultCh; !result.OK {
		t.Fatalf("command on the active instance = %#v", result)
	}
}

func TestPreferredInstanceTakesOverAndOthersWait(t *testing.T) {
	s, ts := testHTTPServer(t)
	activeInstance(t, s, ts, instanceA)
	prefer := func(payload any) Envelope {
		return requestEnvelope(t, ts, "/v1/extension/prefer", s.cfg.AuthToken, payload, "")
	}
	// 字段必须出现；实例 ID 只接受同类字符
	for _, payload := range []any{map[string]any{}, map[string]any{"instance_id": "not allowed!"}, map[string]any{"instance_id": strings.Repeat("x", 65)}} {
		if envelope := prefer(payload); envelope.Code != CodeInvalidParam {
			t.Fatalf("invalid preference %v accepted: %#v", payload, envelope)
		}
	}
	envelope := prefer(map[string]any{"instance_id": instanceB})
	data, _ := envelope.Data.(map[string]any)
	if envelope.Code != CodeOK || data["preferred_instance_id"] != instanceB || data["active_instance_id"] != instanceA {
		t.Fatalf("set preference = %#v", envelope)
	}
	if status := statusData(t, s, ts); status["preferred_instance_pending"] != true || status["extension_instance_id"] != instanceA {
		t.Fatalf("status with a pending preference = %#v", status)
	}
	// 非首选实例仍被劝退，原因写明是「不是首选」
	third, reply := dialHello(t, s, ts, instanceHello(instanceC, ExtensionVersion))
	if reply["type"] != "hello_busy" || reply["reason"] != "not_preferred" {
		t.Fatalf("a non-preferred instance must wait: %#v", reply)
	}
	_ = third.Close()
	// 首选实例来连接：顶替当前在线的实例
	_, reply = dialHello(t, s, ts, instanceHello(instanceB, ExtensionVersion))
	if reply["type"] != "hello_ok" {
		t.Fatalf("the preferred instance must take over: %#v", reply)
	}
	status := statusData(t, s, ts)
	if status["extension_instance_id"] != instanceB || status["preferred_instance_id"] != instanceB {
		t.Fatalf("status after the preferred instance connected = %#v", status)
	}
	if _, pending := status["preferred_instance_pending"]; pending {
		t.Fatalf("the preference is satisfied, status = %#v", status)
	}
	// 空串取消首选：恢复先到先得
	envelope = prefer(map[string]any{"instance_id": ""})
	if status := statusData(t, s, ts); envelope.Code != CodeOK || status["preferred_instance_id"] != nil {
		t.Fatalf("clearing the preference = %#v, status = %#v", envelope, status)
	}
}

func TestHelloPreferFlagMakesTheInstancePreferred(t *testing.T) {
	s, ts := testHTTPServer(t)
	activeInstance(t, s, ts, instanceA)
	hello := instanceHello(instanceB, ExtensionVersion)
	hello.Prefer = true
	if _, reply := dialHello(t, s, ts, hello); reply["type"] != "hello_ok" {
		t.Fatalf("an instance that asked to be preferred must take over: %#v", reply)
	}
	status := statusData(t, s, ts)
	if status["extension_instance_id"] != instanceB || status["preferred_instance_id"] != instanceB {
		t.Fatalf("status after a prefer hello = %#v", status)
	}
}

// 被劝退的过旧实例认识 extension_reload：也得到一次自动重载，加载到磁盘上的新版后带 instance_id 重连；
// 磁盘源码仍是旧版时不会循环。
func TestRejectedOutdatedNewcomerIsReloadedOncePerVersion(t *testing.T) {
	s, ts := testHTTPServer(t)
	activeInstance(t, s, ts, instanceA)
	second, reply := dialHello(t, s, ts, instanceHello(instanceB, "0.7.0"))
	if reply["type"] != "hello_busy" {
		t.Fatalf("an outdated newcomer must wait: %#v", reply)
	}
	_ = second.SetReadDeadline(time.Now().Add(2 * time.Second))
	var command Command
	if err := second.ReadJSON(&command); err != nil || command.Type != "command" || command.Action != "extension_reload" {
		t.Fatalf("the rejected outdated instance must be reloaded once, got %#v (%v)", command, err)
	}
	_ = second.WriteJSON(CommandResult{Type: "result", ID: command.ID, OK: true, Data: map[string]any{"reloading": true}})

	again, reply := dialHello(t, s, ts, instanceHello(instanceB, "0.7.0"))
	if reply["type"] != "hello_busy" {
		t.Fatalf("still outdated after the reload: %#v", reply)
	}
	// 磁盘源码仍是旧版：再被劝退时不重复发 extension_reload，hello_busy 之后直接关闭
	_ = again.SetReadDeadline(time.Now().Add(2 * time.Second))
	var extra map[string]any
	if err := again.ReadJSON(&extra); err == nil {
		t.Fatalf("a rejected outdated version must not be reloaded twice, got %#v", extra)
	}
	if data := statusData(t, s, ts); data["extension_busy_rejects"] != 2 {
		t.Fatalf("status = %#v", data)
	}
}

func TestWaitingInstanceTakesOverWhenActiveInstanceGoesAway(t *testing.T) {
	s, ts := testHTTPServer(t)
	active, _ := activeInstance(t, s, ts, instanceA)
	if _, reply := dialHello(t, s, ts, instanceHello(instanceB, ExtensionVersion)); reply["type"] != "hello_busy" {
		t.Fatalf("a second instance must wait while the first one is active: %#v", reply)
	}
	_ = active.conn.Close()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && statusData(t, s, ts)["extension_connected"] == true {
		time.Sleep(10 * time.Millisecond)
	}
	if _, reply := dialHello(t, s, ts, instanceHello(instanceB, ExtensionVersion)); reply["type"] != "hello_ok" {
		t.Fatalf("the waiting instance must be admitted once the active one is gone: %#v", reply)
	}
	if states := instanceStates(statusData(t, s, ts)); states[instanceB] != "active" || states[instanceA] != "waiting" {
		t.Fatalf("instance states after failover = %#v", states)
	}
}

// MCP 侧：plugin_status 原样带回实例信息，plugin_prefer_extension 走同一个 REST 接口。
func TestMCPExposesPreferExtensionTool(t *testing.T) {
	if toolPaths["plugin_prefer_extension"] != "/v1/extension/prefer" {
		t.Fatalf("plugin_prefer_extension path = %q", toolPaths["plugin_prefer_extension"])
	}
	found := false
	for _, tool := range toolDefinitions() {
		if tool["name"] != "plugin_prefer_extension" {
			continue
		}
		found = true
		schema := tool["inputSchema"].(map[string]any)
		properties := schema["properties"].(map[string]any)
		required, _ := schema["required"].([]string)
		if _, ok := properties["instance_id"]; !ok || len(required) != 1 || required[0] != "instance_id" {
			t.Fatalf("plugin_prefer_extension schema = %#v", schema)
		}
	}
	if !found {
		t.Fatal("plugin_prefer_extension is not listed in the MCP tools")
	}
}
