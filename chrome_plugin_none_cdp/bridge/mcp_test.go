package bridge

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestMCPInitializeListAndCall(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/status" || r.Header.Get("Authorization") != "Bearer test-token" {
			t.Errorf("unexpected request: %s %s", r.URL.Path, r.Header.Get("Authorization"))
		}
		writeOK(w, versionStatusData(ExtensionVersion, ExtensionVersion, MatchOK))
	}))
	defer backend.Close()
	client := NewClient(backend.URL, "test-token")
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"plugin_status","arguments":{}}}`,
	}, "\n") + "\n"
	inputReader, inputWriter := io.Pipe()
	outputReader, outputWriter := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- ServeMCP(context.Background(), inputReader, outputWriter, &bytes.Buffer{}, client) }()
	if _, err := io.WriteString(inputWriter, input); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(outputReader)
	lines := make([]string, 3)
	for index := range lines {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		lines[index] = line
	}
	_ = inputWriter.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	_ = outputWriter.Close()
	var init mcpResponse
	if err := json.Unmarshal([]byte(lines[0]), &init); err != nil {
		t.Fatal(err)
	}
	initResult := init.Result.(map[string]any)
	if initResult["serverInfo"].(map[string]any)["version"] != ExtensionVersion {
		t.Fatalf("initialize serverInfo = %#v", initResult["serverInfo"])
	}
	// initialize 的指引带版本匹配的实时摘要：MCP / 桥接 / 扩展 / match，以及多配置文件时如何选实例
	for _, required := range []string{"plugin_check_version", "2105", "mcp=" + ExtensionVersion, "bridge=" + ExtensionVersion, "match=ok", "plugin_prefer_extension"} {
		if !strings.Contains(initResult["instructions"].(string), required) {
			t.Fatalf("initialize instructions miss %q: %s", required, initResult["instructions"])
		}
	}
	var list mcpResponse
	if err := json.Unmarshal([]byte(lines[1]), &list); err != nil {
		t.Fatal(err)
	}
	result := list.Result.(map[string]any)
	tools := result["tools"].([]any)
	if len(tools) != 9 {
		t.Fatalf("tool count = %d", len(tools))
	}
	names := make(map[string]bool, len(tools))
	for _, tool := range tools {
		names[tool.(map[string]any)["name"].(string)] = true
	}
	if !names["plugin_prefer_extension"] || !names["plugin_status"] {
		t.Fatalf("tools/list misses the instance tools: %#v", names)
	}
	var call mcpResponse
	if err := json.Unmarshal([]byte(lines[2]), &call); err != nil {
		t.Fatal(err)
	}
	callResult := call.Result.(map[string]any)
	if callResult["isError"] != false || !strings.Contains(callResult["content"].([]any)[0].(map[string]any)["text"].(string), "extension_connected") {
		t.Fatalf("tool call = %#v", callResult)
	}
	// 匹配时工具结果不带多余的警告
	if len(callResult["content"].([]any)) != 1 {
		t.Fatalf("a matching bridge must not add warnings: %#v", callResult["content"])
	}
}

// versionStatusBackend 模拟桥接 /v1/status 的版本字段；page 请求返回一个普通信封。
func versionStatusBackend(t *testing.T, status map[string]any) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/status" {
			writeOK(w, status)
			return
		}
		writeOK(w, map[string]any{"page_id": "ext_7"})
	}))
}

func versionStatusData(bridgeVersion, extensionVersion, match string) map[string]any {
	return map[string]any{
		"extension_connected": true, "extension_version": extensionVersion, "bridge_version": bridgeVersion,
		"status_page":   "http://127.0.0.1:29100/",
		"version_match": map[string]any{"match": match, "compatible": match != "extension_too_old", "hint": "Chrome 插件版本过旧：请在 chrome://extensions 重新加载。", "bridge_version": bridgeVersion, "min_extension_version": MinExtensionVersion, "protocol_version": ProtocolVersion},
	}
}

func callTool(t *testing.T, client *Client, name string, args map[string]any) map[string]any {
	t.Helper()
	params, _ := json.Marshal(toolCallParams{Name: name, Arguments: args})
	response := handleMCPRequest(context.Background(), client, mcpRequest{JSONRPC: "2.0", ID: json.RawMessage("1"), Method: "tools/call", Params: params})
	if response.Error != nil {
		t.Fatalf("tools/call %s error = %#v", name, response.Error)
	}
	return response.Result.(map[string]any)
}

func toolTexts(t *testing.T, result map[string]any) []string {
	t.Helper()
	content := result["content"].([]map[string]any)
	texts := make([]string, 0, len(content))
	for _, item := range content {
		texts = append(texts, item["text"].(string))
	}
	return texts
}

// plugin_check_version 汇总三方版本并给出匹配结论；MCP 与桥接版本不一致时普通工具结果追加警告。
func TestMCPCheckVersionToolAndVersionWarning(t *testing.T) {
	backend := versionStatusBackend(t, versionStatusData(ExtensionVersion, ExtensionVersion, MatchOK))
	defer backend.Close()
	client := NewClient(backend.URL, "test-token")
	result := callTool(t, client, "plugin_check_version", nil)
	var report map[string]any
	if err := json.Unmarshal([]byte(toolTexts(t, result)[0]), &report); err != nil {
		t.Fatal(err)
	}
	if result["isError"] != false || report["mcp_version"] != ExtensionVersion || report["match"] != MatchOK ||
		report["mcp_matches_bridge"] != true || report["extension_version"] != ExtensionVersion || report["bridge_reachable"] != true {
		t.Fatalf("version report = %#v", report)
	}
	if _, warned := report["warning"]; warned {
		t.Fatalf("a matching setup must not carry a warning: %#v", report)
	}

	mismatch := versionStatusBackend(t, versionStatusData("0.7.0", "0.7.0", MatchExtensionOutdated))
	defer mismatch.Close()
	client = NewClient(mismatch.URL, "test-token")
	result = callTool(t, client, "plugin_check_version", nil)
	_ = json.Unmarshal([]byte(toolTexts(t, result)[0]), &report)
	if report["mcp_matches_bridge"] != false || report["match"] != MatchExtensionOutdated || !strings.Contains(report["warning"].(string), "MCP 进程") {
		t.Fatalf("mismatch report = %#v", report)
	}
	texts := toolTexts(t, callTool(t, client, "plugin_new_page", map[string]any{"url": "https://example.org/"}))
	if len(texts) != 2 || !strings.Contains(texts[0], "ext_7") || !strings.Contains(texts[1], "版本警告") {
		t.Fatalf("a tool call under a version mismatch must append exactly one warning: %#v", texts)
	}
	// 桥接不可达：report 如实说明，不误报 match
	client = NewClient("http://127.0.0.1:1", "test-token")
	result = callTool(t, client, "plugin_check_version", nil)
	_ = json.Unmarshal([]byte(toolTexts(t, result)[0]), &report)
	if report["bridge_reachable"] != false || report["match"] != "bridge_unreachable" {
		t.Fatalf("unreachable report = %#v", report)
	}
}

func TestMCPScreenshotUsesImageContent(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/status" {
			writeOK(w, versionStatusData(ExtensionVersion, ExtensionVersion, MatchOK))
			return
		}
		writeOK(w, map[string]any{"mime_type": "image/png", "data": "BASE64PNG", "url": "https://example.com"})
	}))
	defer backend.Close()
	client := NewClient(backend.URL, "test-token")
	req := mcpRequest{JSONRPC: "2.0", ID: json.RawMessage("4"), Method: "tools/call", Params: json.RawMessage(`{"name":"plugin_look_page","arguments":{"page_id":"ext_1","info":"screenshot"}}`)}
	response := handleMCPRequest(context.Background(), client, req)
	content := response.Result.(map[string]any)["content"].([]map[string]any)
	if len(content) != 2 || content[1]["type"] != "image" || content[1]["data"] != "BASE64PNG" {
		t.Fatalf("screenshot content = %#v", content)
	}
	if strings.Contains(content[0]["text"].(string), "BASE64PNG") {
		t.Fatal("metadata text duplicates the base64 screenshot")
	}
}

func TestMCPToolTransportErrorIsToolError(t *testing.T) {
	client := NewClient("http://127.0.0.1:1", "test-token")
	req := mcpRequest{JSONRPC: "2.0", ID: json.RawMessage("9"), Method: "tools/call", Params: json.RawMessage(`{"name":"plugin_status","arguments":{}}`)}
	response := handleMCPRequest(context.Background(), client, req)
	result := response.Result.(map[string]any)
	if result["isError"] != true {
		t.Fatalf("response = %#v", response)
	}
}

// TestToolTimeoutFollowsFetchDeadline verifies that the MCP round trip outlives
// the in-page deadline of a same-origin fetch.
func TestToolTimeoutFollowsFetchDeadline(t *testing.T) {
	if plain := ToolTimeout("plugin_look_page", map[string]any{"info": "fetch"}); plain != 90*time.Second {
		t.Fatalf("a fetch without timeout_ms keeps the default: got %s", plain)
	}
	slow := ToolTimeout("plugin_look_page", map[string]any{"info": "fetch", "params": map[string]any{"timeout_ms": 150000}})
	if slow != 150*time.Second+20*time.Second {
		t.Fatalf("the MCP timeout must cover the fetch deadline: got %s", slow)
	}
}

// plugin_look_page 的 schema 声明了 fetch 的 challenge_status（整数数组），调用时它随 params 原样到达桥接，
// 扩展带回的 warmup_navigated / first_status 原样回到工具结果；MCP 侧超时也为这一次导航留出时间。
func TestMCPFetchChallengeStatusPassesThrough(t *testing.T) {
	declared := false
	for _, tool := range toolDefinitions() {
		if tool["name"] != "plugin_look_page" {
			continue
		}
		declared = true
		params := tool["inputSchema"].(map[string]any)["properties"].(map[string]any)["params"].(map[string]any)
		prop, ok := params["properties"].(map[string]any)["challenge_status"].(map[string]any)
		if !ok || prop["type"] != "array" || prop["items"].(map[string]any)["type"] != "integer" {
			t.Fatalf("plugin_look_page must declare params.challenge_status as an array of integers: %#v", params)
		}
		if _, locked := params["additionalProperties"]; locked {
			t.Fatalf("params must keep accepting the other fetch parameters: %#v", params)
		}
	}
	if !declared {
		t.Fatal("plugin_look_page is missing from the tool list")
	}

	var body map[string]any
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/status" {
			writeOK(w, versionStatusData(ExtensionVersion, ExtensionVersion, MatchOK))
			return
		}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		writeOK(w, map[string]any{"ok": true, "status": 200, "warmup_navigated": true, "first_status": 405})
	}))
	defer backend.Close()
	client := NewClient(backend.URL, "test-token")
	result := callTool(t, client, "plugin_look_page", map[string]any{
		"page_id": "ext_7", "info": "fetch",
		"params": map[string]any{"url": "/explore/all", "as_text": true, "challenge_status": []any{float64(405)}},
	})
	raw, _ := json.Marshal(body)
	if want := `{"info":"fetch","page_id":"ext_7","params":{"as_text":true,"challenge_status":[405],"url":"/explore/all"}}`; string(raw) != want {
		t.Fatalf("bridge received %s, want %s", raw, want)
	}
	texts := toolTexts(t, result)
	if result["isError"] != false || len(texts) != 1 || !strings.Contains(texts[0], `"warmup_navigated":true`) || !strings.Contains(texts[0], `"first_status":405`) {
		t.Fatalf("tool result = %#v", result)
	}

	// 超时：默认 90 秒 + 30 秒导航预算；带 timeout_ms 时导航预算跟随它
	challenge := map[string]any{"info": "fetch", "params": map[string]any{"challenge_status": []any{float64(405)}}}
	if got := ToolTimeout("plugin_look_page", challenge); got != 120*time.Second {
		t.Fatalf("challenge fetch MCP timeout = %s, want 120s", got)
	}
	slow := map[string]any{"info": "fetch", "params": map[string]any{"timeout_ms": float64(150000), "challenge_status": []any{float64(405)}}}
	if got := ToolTimeout("plugin_look_page", slow); got != 320*time.Second {
		t.Fatalf("challenge fetch MCP timeout with timeout_ms = %s, want 320s", got)
	}
	if got := ToolTimeout("plugin_look_page", map[string]any{"info": "fetch", "params": map[string]any{"challenge_status": []any{}}}); got != 90*time.Second {
		t.Fatalf("an empty challenge_status must keep the default fetch timeout, got %s", got)
	}
}
