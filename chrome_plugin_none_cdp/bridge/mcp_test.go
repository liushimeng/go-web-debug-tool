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
		writeOK(w, map[string]any{"extension_connected": true})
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
	var list mcpResponse
	if err := json.Unmarshal([]byte(lines[1]), &list); err != nil {
		t.Fatal(err)
	}
	result := list.Result.(map[string]any)
	if len(result["tools"].([]any)) != 7 {
		t.Fatalf("tool count = %d", len(result["tools"].([]any)))
	}
	var call mcpResponse
	if err := json.Unmarshal([]byte(lines[2]), &call); err != nil {
		t.Fatal(err)
	}
	callResult := call.Result.(map[string]any)
	if callResult["isError"] != false || !strings.Contains(callResult["content"].([]any)[0].(map[string]any)["text"].(string), "extension_connected") {
		t.Fatalf("tool call = %#v", callResult)
	}
}

func TestMCPScreenshotUsesImageContent(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
