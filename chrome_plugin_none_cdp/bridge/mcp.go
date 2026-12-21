package bridge

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sync"
	"time"
)

const mcpProtocolVersion = "2025-03-26"

type mcpRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type mcpResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *mcpError       `json:"error,omitempty"`
}

type mcpError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type toolCallParams struct {
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments,omitempty"`
}

// ServeMCP runs the newline-delimited JSON-RPC stdio transport. Tool calls run
// concurrently so a long human wait does not block ping or cancellation.
func ServeMCP(ctx context.Context, in io.Reader, out, logOut io.Writer, client *Client) error {
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 4096), 32<<20)
	writer := bufio.NewWriter(out)
	var writeMu sync.Mutex
	write := func(response mcpResponse) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		return writeMCP(writer, response)
	}
	pending := make(map[string]context.CancelFunc)
	var pendingMu sync.Mutex
	cancelAll := func() {
		pendingMu.Lock()
		defer pendingMu.Unlock()
		for _, cancel := range pending {
			cancel()
		}
	}
	var calls sync.WaitGroup
	defer func() {
		cancelAll()
		calls.Wait()
	}()

	for scanner.Scan() {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var req mcpRequest
		if err := json.Unmarshal(line, &req); err != nil {
			if err := write(mcpResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &mcpError{Code: -32700, Message: "parse error"}}); err != nil {
				return err
			}
			continue
		}
		hasID := len(req.ID) > 0 && string(req.ID) != "null"
		if !hasID {
			if req.Method == "notifications/cancelled" {
				var notification struct {
					ID json.RawMessage `json:"id"`
				}
				if json.Unmarshal(req.Params, &notification) == nil {
					pendingMu.Lock()
					cancel := pending[string(notification.ID)]
					pendingMu.Unlock()
					if cancel != nil {
						cancel()
					}
				}
			}
			continue
		}
		if req.Method == "exit" {
			return nil
		}
		if req.Method == "tools/call" {
			key := string(req.ID)
			callCtx, cancel := context.WithCancel(ctx)
			pendingMu.Lock()
			pending[key] = cancel
			pendingMu.Unlock()
			calls.Add(1)
			go func(request mcpRequest) {
				defer calls.Done()
				defer cancel()
				defer func() {
					pendingMu.Lock()
					delete(pending, key)
					pendingMu.Unlock()
				}()
				if err := write(handleMCPRequest(callCtx, client, request)); err != nil {
					fmt.Fprintf(logOut, "MCP output error: %v\n", err)
				}
			}(req)
			continue
		}
		if err := write(handleMCPRequest(ctx, client, req)); err != nil {
			return err
		}
	}
	if err := scanner.Err(); err != nil {
		fmt.Fprintf(logOut, "MCP input error: %v\n", err)
		return err
	}
	return nil
}

func handleMCPRequest(ctx context.Context, client *Client, req mcpRequest) mcpResponse {
	response := mcpResponse{JSONRPC: "2.0", ID: req.ID}
	switch req.Method {
	case "initialize":
		response.Result = map[string]any{
			"protocolVersion": mcpProtocolVersion,
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":      map[string]any{"name": "gowebplugin-none-cdp", "version": client.Version},
			"instructions":    mcpInstructions(ctx, client),
		}
	case "ping":
		response.Result = map[string]any{}
	case "tools/list":
		response.Result = map[string]any{"tools": toolDefinitions()}
	case "tools/call":
		var params toolCallParams
		if err := json.Unmarshal(req.Params, &params); err != nil || params.Name == "" {
			response.Error = &mcpError{Code: -32602, Message: "invalid tools/call params"}
			break
		}
		if params.Name == "plugin_check_version" {
			report := client.VersionReport(ctx)
			raw, _ := json.Marshal(report)
			response.Result = map[string]any{"content": []map[string]any{{"type": "text", "text": string(raw)}}, "isError": false}
			break
		}
		path, ok := toolPaths[params.Name]
		if !ok {
			response.Error = &mcpError{Code: -32602, Message: "unknown tool: " + params.Name}
			break
		}
		callCtx, cancel := context.WithTimeout(ctx, ToolTimeout(params.Name, params.Arguments))
		defer cancel()
		envelope, err := client.Call(callCtx, path, params.Arguments)
		if err != nil {
			envelope = Envelope{Code: CodeExtensionDisconnected, Message: err.Error()}
		}
		content := mcpToolContent(params, envelope)
		// 已知版本不匹配时每次结果都带警告（content[0] 仍是原信封）：Agent 不查 status 也能看见。
		// plugin_status 自己就带 version_match，不重复。
		if params.Name != "plugin_status" {
			if warning := client.VersionWarning(ctx, versionCacheTTL); warning != "" {
				content = append(content, map[string]any{"type": "text", "text": warning})
			}
		}
		response.Result = map[string]any{
			"content": content,
			"isError": envelope.Code != CodeOK,
		}
	case "shutdown":
		response.Result = nil
	default:
		response.Error = &mcpError{Code: -32601, Message: "method not found"}
	}
	return response
}

// mcpInstructions 是 initialize 下发的 Agent 指引：版本匹配的处理方式 + 当前三方版本的实时摘要。
func mcpInstructions(ctx context.Context, client *Client) string {
	instructions := "Controls a user-visible Chrome through the MV3 extension, without CDP. " +
		"Login, CAPTCHA and identity checks require manual completion; use plugin_wait_human. " +
		"VERSION MATCHING: call plugin_check_version before a pipeline; code 2105 means the Chrome extension, " +
		"bridge or MCP binary do not match - stop and follow data.hint verbatim (reload the extension at " +
		"chrome://extensions or POST /v1/extension/reload; rebuild the bridge or restart the MCP client when they lag). " +
		"MULTIPLE PROFILES: only one Chrome profile's extension instance is active at a time; plugin_status lists " +
		"extension_instances (state active/waiting). Call plugin_prefer_extension with the instance_id of the profile " +
		"whose logins you need before opening pages."
	reportCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	report := client.VersionReport(reportCtx)
	if match, _ := report["match"].(string); match == "bridge_unreachable" {
		return instructions + " Bridge is not reachable right now; start gowebplugin first."
	}
	summary := fmt.Sprintf(" Versions: mcp=%s bridge=%s extension=%s match=%s", report["mcp_version"], report["bridge_version"],
		report["extension_version"], report["match"])
	if report["mcp_matches_bridge"] == false {
		summary += " (MCP binary differs from the bridge: replace gowebplugin and restart the MCP client)"
	}
	if hint, _ := report["hint"].(string); hint != "" {
		summary += " " + hint
	}
	return instructions + summary
}

func mcpToolContent(params toolCallParams, envelope Envelope) []map[string]any {
	if params.Name == "plugin_look_page" && params.Arguments["info"] == "screenshot" && envelope.Code == CodeOK {
		if data, ok := envelope.Data.(map[string]any); ok {
			encoded, hasImage := data["data"].(string)
			mimeType, _ := data["mime_type"].(string)
			if hasImage && encoded != "" && mimeType != "" {
				metadata := make(map[string]any, len(data))
				for key, value := range data {
					if key != "data" {
						metadata[key] = value
					}
				}
				raw, _ := json.Marshal(Envelope{Code: envelope.Code, Message: envelope.Message, Data: metadata})
				return []map[string]any{
					{"type": "text", "text": string(raw)},
					{"type": "image", "data": encoded, "mimeType": mimeType},
				}
			}
		}
	}
	raw, _ := json.Marshal(envelope)
	return []map[string]any{{"type": "text", "text": string(raw)}}
}

func writeMCP(writer *bufio.Writer, response mcpResponse) error {
	if err := json.NewEncoder(writer).Encode(response); err != nil {
		return err
	}
	return writer.Flush()
}

var toolPaths = map[string]string{
	"plugin_status":           "/v1/status",
	"plugin_list_pages":       "/v1/pages/list",
	"plugin_new_page":         "/v1/pages/new",
	"plugin_control_page":     "/v1/pages/control",
	"plugin_look_page":        "/v1/pages/look",
	"plugin_close_page":       "/v1/pages/close",
	"plugin_wait_human":       "/v1/pages/wait-human",
	"plugin_close_all_pages":  "/v1/pages/close-all",
	"plugin_prefer_extension": "/v1/extension/prefer",
}

func toolDefinitions() []map[string]any {
	object := func(properties map[string]any, required ...string) map[string]any {
		return map[string]any{"type": "object", "properties": properties, "required": required, "additionalProperties": false}
	}
	stringProp := func(description string) map[string]any {
		return map[string]any{"type": "string", "description": description}
	}
	pageID := stringProp("Opaque ext_<tab_id> returned by plugin_list_pages or plugin_new_page")
	return []map[string]any{
		{"name": "plugin_status", "description": "Check whether the non-CDP Chrome extension is connected.", "inputSchema": object(map[string]any{})},
		{"name": "plugin_check_version", "description": "Check that the MCP binary, the bridge and the Chrome extension come from the same version. Call it before a pipeline; on a mismatch follow hint verbatim (reload the extension at chrome://extensions or POST /v1/extension/reload, rebuild the bridge, or restart the MCP client).", "inputSchema": object(map[string]any{})},
		{"name": "plugin_list_pages", "description": "List HTTP/HTTPS tabs available through the Chrome extension.", "inputSchema": object(map[string]any{})},
		{"name": "plugin_new_page", "description": "Open a new visible Chrome tab without using CDP.", "inputSchema": object(map[string]any{
			"url": stringProp("HTTP or HTTPS URL"), "active": map[string]any{"type": "boolean"}, "timeout_ms": map[string]any{"type": "integer", "minimum": 1000},
			"keep_failed": map[string]any{"type": "boolean", "description": "Keep the tab open when the navigation fails on Chrome's error page (2004); the extension closes it by default."},
		}, "url")},
		{"name": "plugin_control_page", "description": "Run a page action: navigate, activate, click, input_text, clear_input, select_option, key_press, scroll, scroll_to, wait, wait_for, eval_js, back, forward, reload, new_tab, close_tab, detach, attach, or video recording: start_recording, stop_recording, recording_status, record (steps). Recording writes an MP4 (or MJPEG AVI when ffmpeg is missing) on the bridge host; tab_capture needs a one-time user gesture (extension icon click or Alt+Shift+R), otherwise source=auto degrades to <=2 fps captureVisibleTab.", "inputSchema": object(map[string]any{
			"page_id": pageID, "action": stringProp("Action name"), "params": map[string]any{"type": "object",
				"description": "wait_for / wait_human conditions (top-level or under ready): ready_state, url_contains, text, selector, selector_visible, and since extension 0.8.3 also title_contains, title_not_match (regex), selector_absent, challenge:true (wait until the anti-bot challenge page is gone: title not a challenge title and no challenge container). Older extensions get 2105 for the new conditions instead of silently matching.",
			},
		}, "page_id", "action")},
		{"name": "plugin_look_page", "description": "Read page data: page_meta, text, dom, elements, attributes, local_storage, session_storage, screenshot, url, title, ping, or same-origin fetch / fetch_chunk / fetch_clear. fetch accepts challenge_status (anti-bot challenge warm-up: navigate once, retry the fetch once).", "inputSchema": object(map[string]any{
			"page_id": pageID, "info": stringProp("Inspection name"), "params": map[string]any{"type": "object", "properties": map[string]any{
				"challenge_status": map[string]any{"type": "array", "items": map[string]any{"type": "integer"}, "description": "fetch only (extension >= 0.8.2): HTTP statuses that mean an anti-bot challenge page (e.g. [405]). When the first fetch answers with one, the managed tab navigates to the URL once and the same fetch is retried once; the result adds warmup_navigated and first_status, or warmup_error (first response kept) when the navigation failed. Never loops."},
			}},
		}, "page_id", "info")},
		{"name": "plugin_close_page", "description": "Close the specified Chrome tab.", "inputSchema": object(map[string]any{"page_id": pageID}, "page_id")},
		{"name": "plugin_wait_human", "description": "Pause until page conditions become true after a person completes login, CAPTCHA, SMS or another manual step. Never bypasses the check.", "inputSchema": object(map[string]any{
			"page_id": pageID, "timeout_ms": map[string]any{"type": "integer", "minimum": 1000, "maximum": 3600000}, "message": stringProp("Instruction shown to the agent/user"), "ready": map[string]any{"type": "object", "description": "Conditions: selector, selector_visible, text, url_contains, ready_state; since extension 0.8.3 also title_contains, title_not_match (regex), selector_absent, challenge:true; all supplied conditions must match"},
		}, "page_id", "ready")},
		{"name": "plugin_prefer_extension", "description": "When the same unpacked extension is loaded in several Chrome profiles, make one instance the preferred one: it takes over at its next connection and the others wait. instance_id comes from plugin_status (extension_instances); an empty string clears the preference. Managed tabs open in the profile of the active instance.", "inputSchema": object(map[string]any{
			"instance_id": stringProp("Instance ID from plugin_status, or an empty string to clear the preference"),
		}, "instance_id")},
	}
}
