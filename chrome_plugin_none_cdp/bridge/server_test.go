package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func testConfig() *Config {
	cfg := DefaultConfig()
	cfg.AuthToken = strings.Repeat("t", 64)
	cfg.CommandTimeoutMS = 1000
	return cfg
}

func testHTTPServer(t *testing.T) (*Server, *httptest.Server) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cfg := testConfig()
	cfg.ListenPort = listener.Addr().(*net.TCPAddr).Port
	s := NewServer(cfg, nil)
	// 新连接到来时桥接会探测在线连接是否还活着；测试里的连接不回应 JSON ping，缩短探测时限让用例不必等 2 秒
	s.hub.probeTimeout = 100 * time.Millisecond
	ts := httptest.NewUnstartedServer(s.http.Handler)
	ts.Listener = listener
	ts.Start()
	t.Cleanup(func() {
		s.hub.Close()
		ts.Close()
	})
	return s, ts
}

func requestEnvelope(t *testing.T, ts *httptest.Server, path, token string, payload any, origin string) Envelope {
	t.Helper()
	raw, _ := json.Marshal(payload)
	req, _ := http.NewRequest(http.MethodPost, ts.URL+path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var envelope Envelope
	if err := json.NewDecoder(resp.Body).Decode(&envelope); err != nil {
		t.Fatal(err)
	}
	return envelope
}

func TestRESTAuthenticationAndOrigin(t *testing.T) {
	s, ts := testHTTPServer(t)
	envelope := requestEnvelope(t, ts, "/v1/status", "", map[string]any{}, "")
	if envelope.Code != CodeUnauthorized {
		t.Fatalf("missing token code = %d", envelope.Code)
	}
	envelope = requestEnvelope(t, ts, "/v1/status", s.cfg.AuthToken, map[string]any{}, "https://attacker.example")
	if envelope.Code != CodeUnauthorized {
		t.Fatalf("hostile origin code = %d", envelope.Code)
	}
	envelope = requestEnvelope(t, ts, "/v1/status", s.cfg.AuthToken, map[string]any{}, "")
	if envelope.Code != CodeOK || envelope.Data.(map[string]any)["extension_connected"] != false {
		t.Fatalf("authenticated status = %#v", envelope)
	}
}

func TestBootstrapIsExtensionOnly(t *testing.T) {
	s, ts := testHTTPServer(t)
	for _, origin := range []string{"", "https://attacker.example", "chrome-extension://wrong"} {
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/extension/bootstrap", nil)
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var envelope Envelope
		_ = json.NewDecoder(resp.Body).Decode(&envelope)
		resp.Body.Close()
		if envelope.Code != CodeUnauthorized {
			t.Errorf("origin %q code = %d", origin, envelope.Code)
		}
	}
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/extension/bootstrap", nil)
	req.Header.Set("Origin", s.cfg.ExtensionOrigin)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var envelope Envelope
	if err := json.NewDecoder(resp.Body).Decode(&envelope); err != nil {
		t.Fatal(err)
	}
	data := envelope.Data.(map[string]any)
	if envelope.Code != CodeOK || data["token"] != s.cfg.AuthToken {
		t.Fatalf("bootstrap = %#v", envelope)
	}
}

// syncBuffer 让测试读取日志时与桥接后台 goroutine 的写入互斥（go test -race 会抓普通 bytes.Buffer）。
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func (s *syncBuffer) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.b.Reset()
}

// 连接日志带实例 ID：多个 Chrome 配置文件加载同一份扩展时，据此分清「同一实例重连 / 重载」与
// 「另一个配置文件顶上来」。在线连接断开时另记一条，标明是哪个实例掉线（在途命令已以 2100 失败）。
// 2026-12-27 采集途中扩展进程被重载，日志里只有一收一发两条不含实例的记录，事后分不清是谁重连。
func TestExtensionLogNamesTheInstance(t *testing.T) {
	s, ts := testHTTPServer(t)
	var logs syncBuffer
	s.hub.SetLogger(log.New(&logs, "", 0))
	hello := extensionHello{Token: s.cfg.AuthToken, ExtensionVersion: ExtensionVersion, InstanceID: "inst-a"}
	if _, reply := dialExtensionHello(t, s, ts, hello); reply["type"] != "hello_ok" {
		t.Fatalf("hello reply = %#v", reply)
	}
	if first := logs.String(); !strings.Contains(first, "extension connected: instance=inst-a version=") ||
		strings.Contains(first, "replaced=") {
		t.Fatalf("the first connect must be logged with its instance and without a replaced one: %s", first)
	}
	// 同一实例重连：顶替旧连接（旧连接不是掉线，不记 link lost）
	logs.Reset()
	dialExtensionHello(t, s, ts, hello)
	if again := logs.String(); !strings.Contains(again, "instance=inst-a version=") || !strings.Contains(again, "replaced=inst-a") ||
		strings.Contains(again, "link lost") {
		t.Fatalf("a reconnect must name the instance it replaced: %s", again)
	}
	// 在线连接断开：记下掉线的实例
	logs.Reset()
	last, _ := dialExtensionHello(t, s, ts, hello)
	last.Close()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && !strings.Contains(logs.String(), "extension link lost: instance=inst-a") {
		time.Sleep(10 * time.Millisecond)
	}
	if lost := logs.String(); !strings.Contains(lost, "extension link lost: instance=inst-a") {
		t.Fatalf("losing the active link must be logged with its instance: %s", lost)
	}
}

func dialExtension(t *testing.T, s *Server, ts *httptest.Server, token string) *websocket.Conn {
	t.Helper()
	return dialExtensionVersion(t, s, ts, token, ExtensionVersion)
}

// dialExtensionVersion 以指定的扩展版本配对；空串表示不上报版本（早期扩展）。
func dialExtensionVersion(t *testing.T, s *Server, ts *httptest.Server, token, version string) *websocket.Conn {
	t.Helper()
	conn, _ := dialExtensionHello(t, s, ts, extensionHello{Type: "hello", Token: token, ExtensionVersion: version})
	return conn
}

// dialExtensionHello 用完整的 hello 报文配对，并返回桥接的 hello_ok（含版本匹配结果）。
func dialExtensionHello(t *testing.T, s *Server, ts *httptest.Server, hello extensionHello) (*websocket.Conn, map[string]any) {
	t.Helper()
	if hello.Type == "" {
		hello.Type = "hello"
	}
	if hello.ExtensionID == "" {
		hello.ExtensionID = strings.TrimPrefix(s.cfg.ExtensionOrigin, "chrome-extension://")
	}
	url := "ws" + strings.TrimPrefix(ts.URL, "http") + "/v1/extension/ws"
	header := http.Header{"Origin": []string{s.cfg.ExtensionOrigin}}
	conn, _, err := websocket.DefaultDialer.Dial(url, header)
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.WriteJSON(hello); err != nil {
		t.Fatal(err)
	}
	var reply map[string]any
	if err := conn.ReadJSON(&reply); err != nil {
		t.Fatal(err)
	}
	if reply["type"] != "hello_ok" {
		t.Fatalf("hello reply = %#v", reply)
	}
	t.Cleanup(func() { conn.Close() })
	return conn, reply
}

// readCommand skips non-command traffic (hello_ok, config push, ping) so
// tests keep working as the bridge grows more notification messages.
func readCommand(t *testing.T, conn *websocket.Conn) Command {
	t.Helper()
	command, ok := readCommandWithin(t, conn, 5*time.Second)
	if !ok {
		t.Fatal("no command message received")
	}
	return command
}

// readCommandWithin 在 timeout 内等一条命令；没等到返回 false（用于断言命令没有发给扩展）。
func readCommandWithin(t *testing.T, conn *websocket.Conn, timeout time.Duration) (Command, bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for i := 0; i < 10; i++ {
		_ = conn.SetReadDeadline(deadline)
		var command Command
		if err := conn.ReadJSON(&command); err != nil {
			return Command{}, false
		}
		if command.Type == "command" && command.ID != "" {
			_ = conn.SetReadDeadline(time.Time{})
			return command, true
		}
	}
	return Command{}, false
}

func TestWebSocketCommandRoundTrip(t *testing.T) {
	s, ts := testHTTPServer(t)
	conn := dialExtension(t, s, ts, s.cfg.AuthToken)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	resultCh := make(chan CommandResult, 1)
	go func() { resultCh <- s.hub.Call(ctx, "list", "", nil) }()
	command := readCommand(t, conn)
	if command.Action != "list" || command.ID == "" {
		t.Fatalf("command = %#v", command)
	}
	if err := conn.WriteJSON(CommandResult{Type: "result", ID: command.ID, OK: true, Data: map[string]any{"pages": []any{}}}); err != nil {
		t.Fatal(err)
	}
	result := <-resultCh
	if !result.OK || result.Data.(map[string]any)["pages"] == nil {
		t.Fatalf("result = %#v", result)
	}
}

func TestWebSocketRejectsBadTokenAndOrigin(t *testing.T) {
	s, ts := testHTTPServer(t)
	url := "ws" + strings.TrimPrefix(ts.URL, "http") + "/v1/extension/ws"
	header := http.Header{"Origin": []string{"https://attacker.example"}}
	if _, _, err := websocket.DefaultDialer.Dial(url, header); err == nil {
		t.Fatal("hostile websocket origin was accepted")
	}
	header.Set("Origin", s.cfg.ExtensionOrigin)
	conn, _, err := websocket.DefaultDialer.Dial(url, header)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.WriteJSON(extensionHello{Type: "hello", Token: "wrong"})
	_ = conn.SetReadDeadline(time.Now().Add(time.Second))
	if _, _, err := conn.ReadMessage(); err == nil {
		t.Fatal("bad websocket token was accepted")
	} else if netErr, ok := err.(net.Error); ok && netErr.Timeout() {
		t.Fatal("server left the unauthenticated websocket open until the client deadline")
	}
}

func TestHostGuardAndNavigationURLValidation(t *testing.T) {
	s, ts := testHTTPServer(t)
	raw := []byte(`{"page_id":"ext_1","action":"navigate","params":{"url":"javascript:alert(1)"}}`)
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/pages/control", bytes.NewReader(raw))
	req.Header.Set("Authorization", "Bearer "+s.cfg.AuthToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var envelope Envelope
	_ = json.NewDecoder(resp.Body).Decode(&envelope)
	resp.Body.Close()
	if envelope.Code != CodeInvalidParam {
		t.Fatalf("unsafe navigation code = %d, response=%#v", envelope.Code, envelope)
	}

	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/v1/status", bytes.NewReader([]byte(`{}`)))
	req.Host = "attacker.example"
	req.Header.Set("Authorization", "Bearer "+s.cfg.AuthToken)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	envelope = Envelope{}
	if err := json.NewDecoder(resp.Body).Decode(&envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Code != CodeUnauthorized {
		t.Fatalf("hostile Host code = %d", envelope.Code)
	}
}

func TestOldConnectionCannotFailReplacementCommands(t *testing.T) {
	s, ts := testHTTPServer(t)
	oldConn := dialExtension(t, s, ts, s.cfg.AuthToken)
	newConn := dialExtension(t, s, ts, s.cfg.AuthToken)
	_ = oldConn.Close()
	time.Sleep(20 * time.Millisecond)

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	resultCh := make(chan CommandResult, 1)
	go func() { resultCh <- s.hub.Call(ctx, "list", "", nil) }()
	command := readCommand(t, newConn)
	_ = newConn.WriteJSON(CommandResult{Type: "result", ID: command.ID, OK: true, Data: map[string]any{"ok": true}})
	if result := <-resultCh; !result.OK {
		t.Fatalf("replacement command failed: %#v", result)
	}
}

func TestHubTimeoutAndDisconnected(t *testing.T) {
	h := NewHub()
	result := h.Call(context.Background(), "list", "", nil)
	if result.Code != CodeExtensionDisconnected {
		t.Fatalf("disconnected code = %d", result.Code)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
	defer cancel()
	result = h.Call(ctx, "wait_human", "ext_1", nil)
	if result.Code != CodeExtensionDisconnected && result.Code != CodeHumanWaitTimeout {
		t.Fatalf("unexpected code = %d", result.Code)
	}
}

func TestHelloPushesIdleConfig(t *testing.T) {
	s, ts := testHTTPServer(t)
	s.hub.SetIdleCloseMS(123000)
	conn := dialExtension(t, s, ts, s.cfg.AuthToken)
	var msg map[string]any
	if err := conn.ReadJSON(&msg); err != nil {
		t.Fatal(err)
	}
	if msg["type"] != "config" || msg["idle_close_ms"] != float64(123000) {
		t.Fatalf("config push = %#v", msg)
	}
}

func TestStatusFlagsOutdatedExtension(t *testing.T) {
	s, ts := testHTTPServer(t)
	statusData := func() map[string]any {
		envelope := requestEnvelope(t, ts, "/v1/status", s.cfg.AuthToken, map[string]any{}, "")
		data, _ := envelope.Data.(map[string]any)
		return data
	}
	// 浏览器里的扩展没随源码重新加载：状态里明确标出来
	dialExtensionVersion(t, s, ts, s.cfg.AuthToken, "0.4.1")
	if data := statusData(); data["extension_outdated"] != true || data["bridge_version"] != ExtensionVersion ||
		data["extension_version"] != "0.4.1" {
		t.Fatalf("outdated status = %#v", data)
	}
	dialExtensionVersion(t, s, ts, s.cfg.AuthToken, ExtensionVersion)
	if data := statusData(); data["extension_outdated"] != nil {
		t.Fatalf("current status = %#v", data)
	}
	for a, b := range map[string]string{"": "0.5.1", "0.4.9": "0.5.0", "0.5": "0.5.1", "abc": "0.1"} {
		if !versionLess(a, b) {
			t.Fatalf("versionLess(%q, %q) = false", a, b)
		}
	}
	for _, pair := range [][2]string{{"0.5.1", "0.5.1"}, {"0.6.0", "0.5.1"}, {"0.5.1", ""}, {"0.10.0", "0.9.9"}} {
		if versionLess(pair[0], pair[1]) {
			t.Fatalf("versionLess(%q, %q) = true", pair[0], pair[1])
		}
	}
}

func TestCloseAllAndConfigEndpoints(t *testing.T) {
	s, ts := testHTTPServer(t)
	conn := dialExtension(t, s, ts, s.cfg.AuthToken)
	// 先消费 hello 后的首次 config 推送，再测运行期更新
	var helloCfg map[string]any
	if err := conn.ReadJSON(&helloCfg); err != nil || helloCfg["type"] != "config" {
		t.Fatalf("hello config push = %#v err=%v", helloCfg, err)
	}

	// /v1/config：更新空闲阈值并推送到扩展
	body := bytes.NewReader([]byte(`{"idle_close_ms": 45000}`))
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/config", body)
	req.Header.Set("Authorization", "Bearer "+s.cfg.AuthToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var envelope Envelope
	_ = json.NewDecoder(resp.Body).Decode(&envelope)
	resp.Body.Close()
	if envelope.Code != CodeOK || s.hub.IdleCloseMS() != 45000 || s.cfg.ManagedIdleCloseMS != 45000 {
		t.Fatalf("config response = %#v hub=%d", envelope, s.hub.IdleCloseMS())
	}
	var pushed map[string]any
	if err := conn.ReadJSON(&pushed); err != nil {
		t.Fatal(err)
	}
	if pushed["type"] != "config" || pushed["idle_close_ms"] != float64(45000) {
		t.Fatalf("config push = %#v", pushed)
	}

	// /v1/config：越界拒绝
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/v1/config", bytes.NewReader([]byte(`{"idle_close_ms": -1}`)))
	req.Header.Set("Authorization", "Bearer "+s.cfg.AuthToken)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	envelope = Envelope{}
	_ = json.NewDecoder(resp.Body).Decode(&envelope)
	resp.Body.Close()
	if envelope.Code != CodeInvalidParam {
		t.Fatalf("out-of-range idle_close_ms code = %d", envelope.Code)
	}

	// /v1/status 暴露阈值
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/v1/status", bytes.NewReader([]byte(`{}`)))
	req.Header.Set("Authorization", "Bearer "+s.cfg.AuthToken)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	envelope = Envelope{}
	_ = json.NewDecoder(resp.Body).Decode(&envelope)
	resp.Body.Close()
	if data, _ := envelope.Data.(map[string]any); data["managed_idle_close_ms"] != float64(45000) {
		t.Fatalf("status idle_close_ms = %#v", envelope.Data)
	}

	// /v1/pages/close-all：无 page_id，直通扩展
	resultCh := make(chan Envelope, 1)
	go func() {
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/pages/close-all", bytes.NewReader([]byte(`{}`)))
		req.Header.Set("Authorization", "Bearer "+s.cfg.AuthToken)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Error(err)
			return
		}
		var env Envelope
		_ = json.NewDecoder(resp.Body).Decode(&env)
		resp.Body.Close()
		resultCh <- env
	}()
	command := readCommand(t, conn)
	if command.Action != "close_all" || command.PageID != "" {
		t.Fatalf("close_all command = %#v", command)
	}
	_ = conn.WriteJSON(CommandResult{Type: "result", ID: command.ID, OK: true, Data: map[string]any{"closed": 3}})
	env := <-resultCh
	if env.Code != CodeOK || env.Data.(map[string]any)["closed"] != float64(3) {
		t.Fatalf("close-all response = %#v", env)
	}
}

// sendBodyInSecondSegment writes "Connection: close" request headers, waits
// until the bridge had every chance to answer, and only then sends the JSON
// body. This is what Python http.client does on every request.
func sendBodyInSecondSegment(t *testing.T, s *Server, ts *httptest.Server, path string) []byte {
	t.Helper()
	conn, err := net.Dial("tcp", ts.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	host := net.JoinHostPort(s.cfg.ListenHost, fmt.Sprint(s.cfg.ListenPort))
	head := fmt.Sprintf("POST %s HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\n"+
		"Content-Type: application/json\r\nConnection: close\r\nContent-Length: 2\r\n\r\n", path, host, s.cfg.AuthToken)
	if _, err := conn.Write([]byte(head)); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	buffer := make([]byte, 512)
	if n, err := conn.Read(buffer); err == nil {
		t.Fatalf("%s answered before the request body arrived: %q", path, buffer[:n])
	} else if netErr, ok := err.(net.Error); !ok || !netErr.Timeout() {
		t.Fatalf("%s read while the body is pending: %v", path, err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := conn.Write([]byte("{}")); err != nil {
		t.Fatal(err)
	}
	response, err := io.ReadAll(conn)
	if err != nil {
		t.Fatalf("%s response was lost after the body was sent: %v", path, err)
	}
	if !bytes.HasPrefix(response, []byte("HTTP/1.1 200")) || !bytes.Contains(response, []byte(`"code":`)) {
		t.Fatalf("%s response = %q", path, response)
	}
	return response
}

// A socket closed with unread request bytes emits RST instead of FIN, and the
// client loses the response it has not read yet. Routes that ignore the body
// (status, list) must therefore not answer before the whole body arrived.
func TestConnectionCloseWaitsForRequestBody(t *testing.T) {
	s, ts := testHTTPServer(t)
	for _, path := range []string{"/v1/status", "/v1/pages/list", "/v1/pages/close-all"} {
		sendBodyInSecondSegment(t, s, ts, path)
	}
}

func TestOversizedBodyIsRejectedOnBodylessRoute(t *testing.T) {
	s, ts := testHTTPServer(t)
	raw := bytes.Repeat([]byte("x"), maxRequestBodyBytes+1)
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/status", bytes.NewReader(raw))
	req.Header.Set("Authorization", "Bearer "+s.cfg.AuthToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var envelope Envelope
	_ = json.NewDecoder(resp.Body).Decode(&envelope)
	resp.Body.Close()
	if envelope.Code != CodeInvalidJSON || !strings.Contains(envelope.Message, "request body too large") {
		t.Fatalf("oversized body on /v1/status = %#v", envelope)
	}
}

// 导航终止于 Chrome 错误页（站点不可达）时扩展返回 2004；桥接必须原样透传错误码与
// message，调用方才能区分「站点不可达」与「加载慢（load_timeout=true）」。
func TestNavigationFailureCodePassesThrough(t *testing.T) {
	s, ts := testHTTPServer(t)
	conn := dialExtension(t, s, ts, s.cfg.AuthToken)
	replied := make(chan struct{})
	go func() {
		defer close(replied)
		command := readCommand(t, conn)
		if command.Action != "new" {
			t.Errorf("command = %#v", command)
			return
		}
		_ = conn.WriteJSON(CommandResult{Type: "result", ID: command.ID, OK: false, Code: CodeNavigationFailed,
			Message: "new failed: the tab is showing Chrome's error page for https://unreachable.invalid/",
			Data:    map[string]any{"reason": "error_page", "url": "https://unreachable.invalid/", "page_id": "ext_41"}})
	}()
	envelope := requestEnvelope(t, ts, "/v1/pages/new", s.cfg.AuthToken, map[string]any{"url": "https://unreachable.invalid/"}, "")
	<-replied
	if envelope.Code != CodeNavigationFailed || !strings.Contains(envelope.Message, "showing Chrome's error page") {
		t.Fatalf("navigation failure envelope = %#v", envelope)
	}
	// 扩展随失败带回的 data 要原样出现在错误信封里
	data, ok := envelope.Data.(map[string]any)
	if !ok || data["reason"] != "error_page" || data["page_id"] != "ext_41" {
		t.Fatalf("navigation failure data = %#v", envelope.Data)
	}
}

// /v1/extension/reload 让运行中的 Service Worker 重载扩展，磁盘上的新脚本随即生效
func TestExtensionReloadEndpointForwardsCommand(t *testing.T) {
	s, ts := testHTTPServer(t)
	conn := dialExtension(t, s, ts, s.cfg.AuthToken)
	replied := make(chan struct{})
	go func() {
		defer close(replied)
		command := readCommand(t, conn)
		if command.Action != "extension_reload" {
			t.Errorf("command = %#v", command)
			return
		}
		_ = conn.WriteJSON(CommandResult{Type: "result", ID: command.ID, OK: true, Data: map[string]any{"reloading": true}})
	}()
	envelope := requestEnvelope(t, ts, "/v1/extension/reload", s.cfg.AuthToken, map[string]any{}, "")
	<-replied
	if envelope.Code != CodeOK {
		t.Fatalf("extension reload envelope = %#v", envelope)
	}
}

// /v1/pages/new 的 keep_failed 必须传到扩展：true 时保留导航失败的标签页供人工查看
func TestNewPageKeepFailedIsForwarded(t *testing.T) {
	s, ts := testHTTPServer(t)
	conn := dialExtension(t, s, ts, s.cfg.AuthToken)
	replied := make(chan struct{})
	go func() {
		defer close(replied)
		command := readCommand(t, conn)
		if command.Params["keep_failed"] != true {
			t.Errorf("command params = %#v", command.Params)
		}
		_ = conn.WriteJSON(CommandResult{Type: "result", ID: command.ID, OK: true, Data: map[string]any{"page_id": "ext_42"}})
	}()
	envelope := requestEnvelope(t, ts, "/v1/pages/new", s.cfg.AuthToken,
		map[string]any{"url": "https://unreachable.invalid/", "keep_failed": true}, "")
	<-replied
	if envelope.Code != CodeOK {
		t.Fatalf("new page envelope = %#v", envelope)
	}
}

func TestReplacementFailsInFlightCommandsImmediately(t *testing.T) {
	s, ts := testHTTPServer(t)
	oldConn := dialExtension(t, s, ts, s.cfg.AuthToken)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	resultCh := make(chan CommandResult, 1)
	go func() { resultCh <- s.hub.Call(ctx, "eval_js", "ext_1", nil) }()
	if command := readCommand(t, oldConn); command.Action != "eval_js" {
		t.Fatalf("command = %#v", command)
	}
	// A command sent by a caller that saw hello_ok must always reach the
	// extension; if the bridge had not published the connection yet it would
	// have failed with 2100 and the read above would block until the ping
	// deadline closes the socket.
	dialExtension(t, s, ts, s.cfg.AuthToken)
	select {
	case result := <-resultCh:
		if result.OK || result.Code != CodeExtensionDisconnected {
			t.Fatalf("in-flight command on the replaced connection = %#v", result)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("in-flight command on the replaced connection was left waiting for its own timeout")
	}
}

func TestValidateIdleCloseRange(t *testing.T) {
	cfg := DefaultConfig()
	cfg.AuthToken = strings.Repeat("x", 32)
	cfg.ManagedIdleCloseMS = -1
	if err := cfg.Validate(); err == nil {
		t.Fatal("negative idle close accepted")
	}
	cfg.ManagedIdleCloseMS = 24*60*60*1000 + 1
	if err := cfg.Validate(); err == nil {
		t.Fatal("oversized idle close accepted")
	}
	cfg.ManagedIdleCloseMS = 0
	if err := cfg.Validate(); err != nil {
		t.Fatalf("disabled idle close rejected: %v", err)
	}
	if DefaultConfig().ManagedIdleCloseMS != DefaultManagedIdleCloseMS {
		t.Fatalf("default idle close = %d", DefaultConfig().ManagedIdleCloseMS)
	}
}

// TestCommandTimeoutFollowsFetchDeadline verifies that a same-origin fetch may
// wait for its own timeout_ms instead of being cut off by the generic command
// timeout, while staying clamped to max_human_wait_ms.
func TestCommandTimeoutFollowsFetchDeadline(t *testing.T) {
	s, _ := testHTTPServer(t)
	plain := s.commandTimeout("look", map[string]any{"info": "text"})
	slow := s.commandTimeout("look", map[string]any{"info": "fetch", "timeout_ms": 150000})
	if slow != 150*time.Second {
		t.Fatalf("fetch deadline must be honoured: got %s", slow)
	}
	if slow <= plain {
		t.Fatalf("fetch timeout %s must exceed the plain look timeout %s", slow, plain)
	}
	if got := s.commandTimeout("look", map[string]any{"info": "fetch", "timeout_ms": 200}); got != plain {
		t.Fatalf("a short fetch timeout must not shorten the command timeout: got %s want %s", got, plain)
	}
	limit := time.Duration(s.cfg.MaxHumanWaitMS) * time.Millisecond
	if got := s.commandTimeout("look", map[string]any{"info": "fetch", "timeout_ms": 999999999}); got != limit {
		t.Fatalf("fetch timeout must stay clamped to max_human_wait_ms: got %s want %s", got, limit)
	}
}

// TestCommandTimeoutOutlastsExtensionWorstCase verifies that navigate / new / wait_for /
// wait_human budget timeout_ms + 18 s. Beyond timeout_ms the extension may spend up to
// 4 s on the document marker, 10 s on tabs.update, 3 s on the closing tabs.get (navigate),
// or 15 s per check injection when a JS dialog blocks the page (wait_for); the caller must
// get the extension's structured result (load_timeout / 2101 not_committed), not this generic
// timeout (2026-12-31: an alert-blocked page made navigate hit the old +10 s budget first).
func TestCommandTimeoutOutlastsExtensionWorstCase(t *testing.T) {
	s, _ := testHTTPServer(t)
	cases := []struct {
		action string
		params map[string]any
		want   time.Duration
	}{
		{"navigate", map[string]any{"timeout_ms": 20000}, 38 * time.Second},
		{"new", map[string]any{"timeout_ms": 20000}, 38 * time.Second},
		{"wait_for", map[string]any{"timeout_ms": 20000}, 38 * time.Second},
		{"wait_human", map[string]any{"timeout_ms": 20000}, 38 * time.Second},
		{"wait", map[string]any{"wait_ms": 5000}, 23 * time.Second},
		{"navigate", map[string]any{}, time.Duration(s.cfg.CommandTimeoutMS+18000) * time.Millisecond},
	}
	for _, tc := range cases {
		if got := s.commandTimeout(tc.action, tc.params); got != tc.want {
			t.Fatalf("%s %v: got %s want %s", tc.action, tc.params, got, tc.want)
		}
	}
}

// look info=fetch 的 challenge_status 原样透传到发给扩展的命令报文（桥接不校验、不改写、不重试）；
// 扩展随结果带回的 warmup_navigated / first_status 也原样回到 REST 信封。
func TestFetchChallengeStatusRoundTripsToTheExtension(t *testing.T) {
	s, ts := testHTTPServer(t)
	conn := dialExtension(t, s, ts, s.cfg.AuthToken)
	var sent Command
	replied := make(chan struct{})
	go func() {
		defer close(replied)
		sent = readCommand(t, conn)
		_ = conn.WriteJSON(CommandResult{Type: "result", ID: sent.ID, OK: true, Data: map[string]any{
			"ok": true, "status": 200, "url": "https://gitee.example/explore/all", "text": "<html>list</html>", "truncated": false,
			"warmup_navigated": true, "first_status": 405,
		}})
	}()
	envelope := requestEnvelope(t, ts, "/v1/pages/look", s.cfg.AuthToken, map[string]any{
		"page_id": "ext_7", "info": "fetch",
		"params": map[string]any{"url": "/explore/all", "as_text": true, "credentials": "same-origin", "challenge_status": []int{405, 403}},
	}, "")
	<-replied
	if envelope.Code != CodeOK {
		t.Fatalf("look envelope = %#v", envelope)
	}
	if sent.Action != "look" || sent.PageID != "ext_7" {
		t.Fatalf("command = %#v", sent)
	}
	// normalizeParams 走的是 JSON：数组到扩展时是 []any（数值），值与顺序不变，其余参数原样
	raw, _ := json.Marshal(sent.Params)
	if want := `{"as_text":true,"challenge_status":[405,403],"credentials":"same-origin","info":"fetch","url":"/explore/all"}`; string(raw) != want {
		t.Fatalf("params sent to the extension = %s, want %s", raw, want)
	}
	data := envelope.Data.(map[string]any)
	if data["warmup_navigated"] != true || data["first_status"] != float64(405) || data["status"] != float64(200) {
		t.Fatalf("warm-up fields must reach the REST caller unchanged: %#v", data)
	}
}

// 带 challenge_status 的 fetch 在扩展里多一次导航（与 navigate 同样的超时规则），桥接的命令超时要为它留出时间；
// 不带、空数组或非数组时超时与之前完全一致。
func TestCommandTimeoutBudgetsTheFetchChallengeNavigation(t *testing.T) {
	s, _ := testHTTPServer(t)
	plain := s.commandTimeout("look", map[string]any{"info": "fetch"})
	for _, params := range []map[string]any{
		{"info": "fetch"},
		{"info": "fetch", "challenge_status": []any{}},
		{"info": "fetch", "challenge_status": "405"},
		{"info": "fetch", "challenge_status": nil},
		{"info": "fetch", "challenge_status": []any{float64(0)}},
	} {
		if got := s.commandTimeout("look", params); got != plain {
			t.Fatalf("challenge_status %#v must not change the fetch timeout: got %s want %s", params["challenge_status"], got, plain)
		}
	}
	if got := s.commandTimeout("look", map[string]any{"info": "fetch", "challenge_status": []any{float64(405)}}); got != plain+30*time.Second {
		t.Fatalf("a challenge fetch must add the 30 s navigate budget: got %s (plain %s)", got, plain)
	}
	// timeout_ms 同时是 fetch 与导航的时限：先取 fetch 的较大者，再加同样大小的导航预算
	if got := s.commandTimeout("look", map[string]any{"info": "fetch", "timeout_ms": 150000, "challenge_status": []int{405}}); got != 300*time.Second {
		t.Fatalf("challenge fetch with timeout_ms: got %s want 300s", got)
	}
	limit := time.Duration(s.cfg.MaxHumanWaitMS) * time.Millisecond
	if got := s.commandTimeout("look", map[string]any{"info": "fetch", "timeout_ms": 3590000, "challenge_status": []int{405}}); got != limit {
		t.Fatalf("must stay clamped to max_human_wait_ms: got %s want %s", got, limit)
	}
	if !fetchChallengeRequested(map[string]any{"challenge_status": []int{403, 405}}) || fetchChallengeRequested(map[string]any{"challenge_status": []int{}}) {
		t.Fatal("fetchChallengeRequested must accept any positive status list and reject an empty one")
	}
}

// readUntilConfig 消费 hello_ok 之后桥接推的 config（以及可能的 ping），让后续读取对准命令。
func readUntilConfig(t *testing.T, conn *websocket.Conn) {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	defer func() { _ = conn.SetReadDeadline(time.Time{}) }()
	for i := 0; i < 5; i++ {
		var msg map[string]any
		if err := conn.ReadJSON(&msg); err != nil {
			t.Fatalf("read after hello_ok: %v", err)
		}
		if msg["type"] == "config" {
			return
		}
	}
	t.Fatal("no config push after hello_ok")
}

// tapCommands 在后台持续读取连接，把命令送进通道，非命令消息（config / ping）丢弃。
// 读截止时间一旦到期会永久损坏 gorilla 连接，所以「断言没收到命令」必须走这条通道，不能靠 SetReadDeadline。
func tapCommands(conn *websocket.Conn) <-chan Command {
	commands := make(chan Command, 32)
	go func() {
		defer close(commands)
		for {
			var msg Command
			if err := conn.ReadJSON(&msg); err != nil {
				return
			}
			if msg.Type == "command" && msg.ID != "" {
				commands <- msg
			}
		}
	}()
	return commands
}

func nextCommand(t *testing.T, commands <-chan Command) Command {
	t.Helper()
	select {
	case command := <-commands:
		return command
	case <-time.After(5 * time.Second):
		t.Fatal("no command message received")
		return Command{}
	}
}

func expectNoCommand(t *testing.T, commands <-chan Command, within time.Duration) {
	t.Helper()
	select {
	case command := <-commands:
		t.Fatalf("unexpected command reached the extension: %#v", command)
	case <-time.After(within):
	}
}

// 浏览器里的扩展落后于桥接：hello_ok 带回匹配结果，/v1/status 列出判定，旧扩展不认识的命令在桥接
// 就被拒（2105，不会发给扩展），清理类命令照常透传。
func TestOutdatedExtensionIsGatedBeforeReachingTheExtension(t *testing.T) {
	s, ts := testHTTPServer(t)
	s.hub.SetAutoReload(false)
	conn, helloOK := dialExtensionHello(t, s, ts, extensionHello{
		Token: s.cfg.AuthToken, ExtensionVersion: "0.7.0", ProtocolVersion: ProtocolVersion,
		Capabilities: []string{"list", "new", "click", "look:text"},
	})
	for key, want := range map[string]any{
		"bridge_version": ExtensionVersion, "version_match": MatchExtensionOutdated,
		"compatible": true, "reload_advised": false, "protocol_version": float64(ProtocolVersion),
		"min_extension_version": MinExtensionVersion,
	} {
		if helloOK[key] != want {
			t.Fatalf("hello_ok[%s] = %#v, want %#v (hello_ok=%#v)", key, helloOK[key], want, helloOK)
		}
	}
	if hint, _ := helloOK["hint"].(string); !strings.Contains(hint, "chrome://extensions") {
		t.Fatalf("hello_ok hint must tell the user how to reload: %q", hint)
	}
	readUntilConfig(t, conn)
	commands := tapCommands(conn)

	envelope := requestEnvelope(t, ts, "/v1/status", s.cfg.AuthToken, map[string]any{}, "")
	data := envelope.Data.(map[string]any)
	if data["extension_outdated"] != true || data["status_page"] != ts.URL+"/" || data["auto_reload_outdated_extension"] != false {
		t.Fatalf("status = %#v", data)
	}
	match := data["version_match"].(map[string]any)
	if match["match"] != MatchExtensionOutdated || match["compatible"] != true || match["extension_version"] != "0.7.0" {
		t.Fatalf("version_match = %#v", match)
	}
	if caps := match["extension_capabilities"].([]any); len(caps) != 4 {
		t.Fatalf("extension capabilities = %#v", match["extension_capabilities"])
	}

	// 旧扩展没有 start_recording：命令在桥接被拒，扩展侧什么都收不到
	env := requestEnvelope(t, ts, "/v1/pages/control", s.cfg.AuthToken,
		map[string]any{"page_id": "ext_1", "action": "start_recording"}, "")
	if env.Code != CodeExtensionVersionMismatch || !strings.Contains(env.Message, "start_recording") {
		t.Fatalf("gated command envelope = %#v", env)
	}
	gate := env.Data.(map[string]any)
	if gate["reason"] != "not_in_capabilities" || gate["status_page"] != ts.URL+"/" || gate["hint"] == "" {
		t.Fatalf("2105 data = %#v", gate)
	}
	expectNoCommand(t, commands, 300*time.Millisecond)

	// 清理类命令照常透传
	passed := make(chan Envelope, 1)
	go func() {
		passed <- requestEnvelope(t, ts, "/v1/pages/list", s.cfg.AuthToken, map[string]any{}, "")
	}()
	command := nextCommand(t, commands)
	if command.Action != "list" {
		t.Fatalf("list must still pass an outdated extension, got %#v", command)
	}
	_ = conn.WriteJSON(CommandResult{Type: "result", ID: command.ID, OK: true, Data: map[string]any{"pages": []any{}}})
	if env := <-passed; env.Code != CodeOK {
		t.Fatalf("list through an outdated extension = %#v", env)
	}
}

// 低于最低版本的扩展无法协作：除清理类命令外全部 2105，且不会被告知自重载（它不认识该命令）。
func TestTooOldExtensionOnlyCleanupCommandsPass(t *testing.T) {
	s, ts := testHTTPServer(t)
	conn, helloOK := dialExtensionHello(t, s, ts, extensionHello{Token: s.cfg.AuthToken, ExtensionVersion: "0.4.1"})
	if helloOK["version_match"] != MatchExtensionTooOld || helloOK["compatible"] != false || helloOK["reload_advised"] != false {
		t.Fatalf("hello_ok for a too-old extension = %#v", helloOK)
	}
	readUntilConfig(t, conn)
	commands := tapCommands(conn)
	env := requestEnvelope(t, ts, "/v1/pages/new", s.cfg.AuthToken, map[string]any{"url": "https://example.org/"}, "")
	gate, _ := env.Data.(map[string]any)
	if env.Code != CodeExtensionVersionMismatch || gate["reason"] != MatchExtensionTooOld || gate["min_extension_version"] != MinExtensionVersion {
		t.Fatalf("too-old envelope = %#v", env)
	}
	// 不发命令，也不自动重载
	expectNoCommand(t, commands, 1500*time.Millisecond)
}

// 桥接对落后于自己的扩展自动发一次 extension_reload；同一扩展版本重连后不再重复（磁盘源码仍是旧版时不会循环）。
func TestAutoReloadOfOutdatedExtensionHappensOncePerVersion(t *testing.T) {
	s, ts := testHTTPServer(t)
	_, helloOK := dialExtensionHello(t, s, ts, extensionHello{Token: s.cfg.AuthToken, ExtensionVersion: "0.7.0"})
	if helloOK["reload_advised"] != true {
		t.Fatalf("an outdated extension >= %s must be auto-reloaded: %#v", MinExtensionVersion, helloOK)
	}
	conn, _ := dialExtensionHello(t, s, ts, extensionHello{Token: s.cfg.AuthToken, ExtensionVersion: "0.7.0"})
	readUntilConfig(t, conn)
	commands := tapCommands(conn)
	command := nextCommand(t, commands)
	if command.Action != "extension_reload" {
		t.Fatalf("expected the auto reload command, got %#v", command)
	}
	_ = conn.WriteJSON(CommandResult{Type: "result", ID: command.ID, OK: true, Data: map[string]any{"reloading": true}})
	// 重载后磁盘源码仍是 0.7.0：再次连上时不重复重载
	again, helloAgain := dialExtensionHello(t, s, ts, extensionHello{Token: s.cfg.AuthToken, ExtensionVersion: "0.7.0"})
	if helloAgain["version_match"] != MatchExtensionOutdated {
		t.Fatalf("the extension is still outdated after the reload: %#v", helloAgain)
	}
	readUntilConfig(t, again)
	expectNoCommand(t, tapCommands(again), 1500*time.Millisecond)
	// 另一个过旧版本各有一次机会
	other, _ := dialExtensionHello(t, s, ts, extensionHello{Token: s.cfg.AuthToken, ExtensionVersion: "0.6.0"})
	readUntilConfig(t, other)
	if command := nextCommand(t, tapCommands(other)); command.Action != "extension_reload" {
		t.Fatalf("a different outdated version gets its own reload, got %#v", command)
	}
}
func TestStatusPageShowsVersionMatchWithoutToken(t *testing.T) {
	s, ts := testHTTPServer(t)
	get := func() string {
		resp, err := http.Get(ts.URL + "/")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
			t.Fatalf("status page = %s %s", resp.Status, resp.Header.Get("Content-Type"))
		}
		for _, header := range []string{"X-Content-Type-Options", "X-Frame-Options", "Cache-Control"} {
			if resp.Header.Get(header) == "" {
				t.Fatalf("status page misses %s", header)
			}
		}
		if cors := resp.Header.Get("Access-Control-Allow-Origin"); cors != "" {
			t.Fatalf("status page must not be readable cross-origin, got ACAO %q", cors)
		}
		raw, _ := io.ReadAll(resp.Body)
		return string(raw)
	}
	page := get()
	if !strings.Contains(page, ExtensionVersion) || !strings.Contains(page, "扩展未连接") || !strings.Contains(page, "disconnected") {
		t.Fatalf("status page without an extension = %s", page)
	}
	if strings.Contains(page, s.cfg.AuthToken) {
		t.Fatal("status page leaked the token")
	}
	dialExtensionHello(t, s, ts, extensionHello{Token: s.cfg.AuthToken, ExtensionVersion: "0.4.1"})
	page = get()
	for _, required := range []string{"Chrome 插件版本过旧", "chrome://extensions", "0.4.1", MinExtensionVersion, "extension_too_old"} {
		if !strings.Contains(page, required) {
			t.Fatalf("status page for a too-old extension misses %q:\n%s", required, page)
		}
	}
	if strings.Contains(page, s.cfg.AuthToken) {
		t.Fatal("status page leaked the token")
	}
	// Host 校验仍然生效：伪造 Host 得到的是 JSON 拒绝信封，不是页面
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/", nil)
	req.Host = "attacker.example"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var rejected Envelope
	_ = json.NewDecoder(resp.Body).Decode(&rejected)
	resp.Body.Close()
	if rejected.Code != CodeUnauthorized {
		t.Fatalf("hostile Host must be rejected by the JSON envelope, got %#v", rejected)
	}
}
