package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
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

func dialExtension(t *testing.T, s *Server, ts *httptest.Server, token string) *websocket.Conn {
	t.Helper()
	return dialExtensionVersion(t, s, ts, token, "")
}

// dialExtensionVersion 以指定的扩展版本配对；空串表示不上报版本（早期扩展）。
func dialExtensionVersion(t *testing.T, s *Server, ts *httptest.Server, token, version string) *websocket.Conn {
	t.Helper()
	url := "ws" + strings.TrimPrefix(ts.URL, "http") + "/v1/extension/ws"
	header := http.Header{"Origin": []string{s.cfg.ExtensionOrigin}}
	conn, _, err := websocket.DefaultDialer.Dial(url, header)
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.WriteJSON(extensionHello{Type: "hello", Token: token, ExtensionID: strings.TrimPrefix(s.cfg.ExtensionOrigin, "chrome-extension://"), ExtensionVersion: version}); err != nil {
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
	return conn
}

// readCommand skips non-command traffic (hello_ok, config push, ping) so
// tests keep working as the bridge grows more notification messages.
func readCommand(t *testing.T, conn *websocket.Conn) Command {
	t.Helper()
	for i := 0; i < 10; i++ {
		var command Command
		if err := conn.ReadJSON(&command); err != nil {
			t.Fatal(err)
		}
		if command.Type == "command" && command.ID != "" {
			return command
		}
	}
	t.Fatal("no command message received")
	return Command{}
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
