package bridge

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

// fullPageLookTimeoutMS is the command timeout used for a full-page
// screenshot: every viewport slice is captured separately.
const fullPageLookTimeoutMS = 180000

// maxRequestBodyBytes is the REST body limit shared by every authorized route.
const maxRequestBodyBytes = 2 << 20

// requestBodyReadTimeout bounds how long a route waits for a request body the
// client announced but has not finished sending.
const requestBodyReadTimeout = 30 * time.Second

// Server exposes the local REST API and the extension-only websocket endpoint.
type Server struct {
	cfg        *Config
	configPath string
	logger     *log.Logger
	hub        *Hub
	http       *http.Server
	recordings *recordingManager
}

func NewServer(cfg *Config, logger *log.Logger) *Server {
	if logger == nil {
		logger = log.New(io.Discard, "", 0)
	}
	s := &Server{cfg: cfg, logger: logger, hub: NewHub()}
	s.recordings = newRecordingManager(cfg.RecordingDir)
	s.hub.SetRecordingHooks(s.recordings.handleFrame, s.recordings.handleCursor, s.recordings.handleEnd)
	s.hub.SetDisconnectHook(s.recordings.onExtensionDisconnected)
	s.hub.SetIdleCloseMS(cfg.ManagedIdleCloseMS)
	// 版本匹配：诊断页地址与自动重载开关来自配置；连接日志复用桥接 logger
	s.hub.SetLogger(logger)
	s.hub.SetAutoReload(cfg.AutoReloadOutdatedExtension)
	s.hub.SetStatusPageURL(cfg.HTTPBaseURL() + "/")
	mux := http.NewServeMux()
	// GET / 是给人看的版本匹配诊断页：不需要 Token（只展示版本与连接状态），仍受 hostGuard 保护
	mux.HandleFunc("GET /{$}", s.handleStatusPage)
	mux.Handle("POST /v1/status", s.authorized(s.handleStatus))
	mux.Handle("POST /v1/pages/list", s.authorized(s.handleList))
	mux.Handle("POST /v1/pages/new", s.authorized(s.handleNew))
	mux.Handle("POST /v1/pages/control", s.authorized(s.handleControl))
	mux.Handle("POST /v1/pages/look", s.authorized(s.handleLook))
	mux.Handle("POST /v1/pages/close", s.authorized(s.handleClose))
	mux.Handle("POST /v1/pages/wait-human", s.authorized(s.handleWaitHuman))
	mux.Handle("POST /v1/pages/close-all", s.authorized(s.handleCloseAll))
	mux.Handle("POST /v1/config", s.authorized(s.handleConfig))
	mux.Handle("POST /v1/extension/reload", s.authorized(s.handleExtensionReload))
	mux.Handle("POST /v1/extension/prefer", s.authorized(s.handleExtensionPrefer))
	mux.HandleFunc("POST /v1/extension/bootstrap", s.handleBootstrap)
	mux.HandleFunc("OPTIONS /v1/extension/bootstrap", s.handleBootstrapPreflight)
	mux.HandleFunc("GET /v1/extension/ws", s.handleWebSocket)
	addr := net.JoinHostPort(cfg.ListenHost, strconv.Itoa(cfg.ListenPort))
	s.http = &http.Server{Addr: addr, Handler: s.hostGuard(mux), ReadHeaderTimeout: 10 * time.Second}
	return s
}

func (s *Server) Start() error {
	s.logger.Printf("Chrome plugin bridge listening on %s (non-CDP)", s.cfg.HTTPBaseURL())
	if err := s.http.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		return err
	}
	return nil
}

func (s *Server) Shutdown(ctx context.Context) error {
	s.hub.Close()
	return s.http.Shutdown(ctx)
}

func (s *Server) Hub() *Hub { return s.hub }

// SetConfigPath lets /v1/config persist runtime changes next to the loaded file.
func (s *Server) SetConfigPath(path string) { s.configPath = path }

func (s *Server) hostGuard(next http.Handler) http.Handler {
	expected := net.JoinHostPort(s.cfg.ListenHost, strconv.Itoa(s.cfg.ListenPort))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != expected {
			writeErr(w, CodeUnauthorized, "host header is not allowed")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func validHTTPURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Host != "" && (u.Scheme == "http" || u.Scheme == "https")
}

func (s *Server) authorized(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if origin := r.Header.Get("Origin"); origin != "" && origin != s.cfg.ExtensionOrigin {
			writeErr(w, CodeUnauthorized, "browser origin is not allowed")
			return
		}
		if origin := r.Header.Get("Origin"); origin == s.cfg.ExtensionOrigin {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Vary", "Origin")
		}
		if !tokenEqual(requestToken(r), s.cfg.AuthToken) {
			writeErr(w, CodeUnauthorized, "unauthorized")
			return
		}
		if !readRequestBody(w, r) {
			return
		}
		next.ServeHTTP(w, r)
	})
}

// readRequestBody consumes the whole request body before the route runs and
// hands the route an in-memory copy, so the body limit holds on every route.
//
// For a "Connection: close" request net/http deliberately skips the unread
// body once the route returns, and closing a socket that still holds unread
// request bytes emits RST instead of FIN. A client that writes the body in a
// second TCP segment (Python http.client always does) then loses the response
// it has not read yet, which surfaces as intermittent ECONNRESET on loopback.
// Draining first guarantees the socket is empty whenever it closes, whatever
// the route does with the body.
func readRequestBody(w http.ResponseWriter, r *http.Request) bool {
	if r.Body == nil || r.Body == http.NoBody {
		return true
	}
	controller := http.NewResponseController(w)
	_ = controller.SetReadDeadline(time.Now().Add(requestBodyReadTimeout))
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequestBodyBytes))
	_ = controller.SetReadDeadline(time.Time{})
	if err != nil {
		writeErr(w, CodeInvalidJSON, "invalid JSON body: "+err.Error())
		return false
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	r.ContentLength = int64(len(raw))
	return true
}

func (s *Server) handleStatus(w http.ResponseWriter, _ *http.Request) {
	data := s.hub.Status()
	data["server_time"] = time.Now().UTC().Format(time.RFC3339)
	data["managed_idle_close_ms"] = s.hub.IdleCloseMS()
	writeOK(w, data)
}

// handleCloseAll closes every managed tab in one round trip. Pipelines call
// it in their finally-block so a crash or an early exit never leaves tabs
// (and the memory they hold) behind.
func (s *Server) handleCloseAll(w http.ResponseWriter, r *http.Request) {
	s.call(w, r, "close_all", "", nil)
}

// handleConfig updates the managed-tab idle timeout at runtime and pushes it
// to the extension; the value is also written back to the config file so a
// bridge restart keeps it.
func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	var req configRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.IdleCloseMS == nil {
		writeErr(w, CodeInvalidParam, "idle_close_ms is required")
		return
	}
	ms := *req.IdleCloseMS
	if ms < 0 || ms > 24*60*60*1000 {
		writeErr(w, CodeInvalidParam, "idle_close_ms must be in 0..86400000 (0 disables)")
		return
	}
	s.hub.SetIdleCloseMS(ms)
	s.cfg.ManagedIdleCloseMS = ms
	err := s.hub.Notify(s.hub.configMessage())
	data := map[string]any{"idle_close_ms": ms, "extension_notified": err == nil}
	if s.configPath != "" {
		if werr := writeConfig(s.configPath, s.cfg); werr != nil {
			data["config_saved"] = false
			data["config_error"] = werr.Error()
		} else {
			data["config_saved"] = true
		}
	}
	writeOK(w, data)
}

// handleExtensionReload asks the running Service Worker to reload the unpacked
// extension, so updated scripts on disk take effect without a manual click on
// chrome://extensions. In-flight commands fail with 2100 while it reconnects.
func (s *Server) handleExtensionReload(w http.ResponseWriter, r *http.Request) {
	s.call(w, r, "extension_reload", "", nil)
}

// instanceIDPattern 是 /v1/extension/prefer 接受的实例 ID：扩展生成的是 16 位十六进制，这里放宽到同类字符。
var instanceIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// handleExtensionPrefer 指定首选扩展实例（同一份扩展加载在多个 Chrome 配置文件里时用）：
// 它下次来连接时顶替当前在线的实例，其它实例一律等待；instance_id 为空串表示取消指定（先到先得）。
func (s *Server) handleExtensionPrefer(w http.ResponseWriter, r *http.Request) {
	var req preferRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.InstanceID == nil {
		writeErr(w, CodeInvalidParam, "instance_id is required (an empty string clears the preference)")
		return
	}
	if *req.InstanceID != "" && !instanceIDPattern.MatchString(*req.InstanceID) {
		writeErr(w, CodeInvalidParam, "instance_id must match [A-Za-z0-9_-]{1,64}, or be empty to clear the preference")
		return
	}
	s.hub.Prefer(*req.InstanceID)
	status := s.hub.Status()
	writeOK(w, map[string]any{
		"preferred_instance_id": *req.InstanceID,
		"active_instance_id":    status["extension_instance_id"],
		"extension_connected":   status["extension_connected"],
		"extension_instances":   status["extension_instances"],
	})
}

func (s *Server) handleList(w http.ResponseWriter, r *http.Request) {
	s.call(w, r, "list", "", nil)
}

func (s *Server) handleNew(w http.ResponseWriter, r *http.Request) {
	var req newPageRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if !validHTTPURL(req.URL) {
		writeErr(w, CodeInvalidParam, "url must be an HTTP or HTTPS URL")
		return
	}
	params := map[string]any{"url": req.URL, "timeout_ms": req.TimeoutMS}
	if req.Active != nil {
		params["active"] = *req.Active
	}
	if req.KeepFailed != nil {
		params["keep_failed"] = *req.KeepFailed
	}
	s.call(w, r, "new", "", params)
}

func (s *Server) handleControl(w http.ResponseWriter, r *http.Request) {
	var req controlRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.PageID == "" || req.Action == "" {
		writeErr(w, CodeInvalidParam, "page_id and action are required")
		return
	}
	switch req.Action {
	case "start_recording", "stop_recording", "recording_status", "record":
		s.handleRecordingControl(w, r, req)
		return
	}
	if (req.Action == "navigate" || req.Action == "new_tab") && req.Params["url"] != nil {
		target, _ := req.Params["url"].(string)
		if !validHTTPURL(target) {
			writeErr(w, CodeInvalidParam, "navigation url must be an HTTP or HTTPS URL")
			return
		}
	}
	s.call(w, r, req.Action, req.PageID, req.Params)
}

func (s *Server) handleLook(w http.ResponseWriter, r *http.Request) {
	var req lookRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.PageID == "" || req.Info == "" {
		writeErr(w, CodeInvalidParam, "page_id and info are required")
		return
	}
	params := req.Params
	if params == nil {
		params = make(map[string]any)
	}
	params["info"] = req.Info
	result, ok := s.callResult(w, r, "look", req.PageID, params)
	if !ok {
		return
	}
	data := result.Data
	if req.Info == "screenshot" {
		// A full-page capture arrives as scroll-and-stitch segments; the
		// bridge composes them into a single PNG before answering.
		stitched, err := StitchScreenshot(data)
		if err != nil {
			writeErr(w, CodeCaptureFailed, err.Error())
			return
		}
		data = stitched
	}
	writeOK(w, data)
}

func (s *Server) handleClose(w http.ResponseWriter, r *http.Request) {
	var req pageRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.PageID == "" {
		writeErr(w, CodeInvalidParam, "page_id is required")
		return
	}
	s.call(w, r, "close", req.PageID, nil)
}

func (s *Server) handleWaitHuman(w http.ResponseWriter, r *http.Request) {
	var req waitHumanRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.PageID == "" || len(req.Ready) == 0 {
		writeErr(w, CodeInvalidParam, "page_id and a non-empty ready condition are required")
		return
	}
	s.call(w, r, "wait_human", req.PageID, map[string]any{
		"timeout_ms": req.TimeoutMS,
		"message":    req.Message,
		"ready":      req.Ready,
	})
}

func (s *Server) handleBootstrapPreflight(w http.ResponseWriter, r *http.Request) {
	origin := r.Header.Get("Origin")
	if origin != s.cfg.ExtensionOrigin || r.Header.Get("Access-Control-Request-Method") != http.MethodPost {
		writeErr(w, CodeUnauthorized, "extension preflight is not allowed")
		return
	}
	w.Header().Set("Access-Control-Allow-Origin", origin)
	w.Header().Set("Access-Control-Allow-Methods", http.MethodPost)
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
	w.Header().Set("Access-Control-Max-Age", "600")
	w.Header().Set("Vary", "Origin")
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleBootstrap(w http.ResponseWriter, r *http.Request) {
	origin := r.Header.Get("Origin")
	if origin == "" || origin != s.cfg.ExtensionOrigin {
		s.logger.Printf("bootstrap rejected Origin=%q", origin)
		writeErr(w, CodeUnauthorized, "extension origin is not allowed")
		return
	}
	w.Header().Set("Access-Control-Allow-Origin", origin)
	w.Header().Set("Vary", "Origin")
	w.Header().Set("Cache-Control", "no-store")
	writeOK(w, map[string]any{
		"ws_url":           s.cfg.WebSocketURL(),
		"token":            s.cfg.AuthToken,
		"extension_origin": s.cfg.ExtensionOrigin,
	})
}

func (s *Server) handleWebSocket(w http.ResponseWriter, r *http.Request) {
	upgrader := websocket.Upgrader{
		ReadBufferSize:  4096,
		WriteBufferSize: 4096,
		CheckOrigin: func(r *http.Request) bool {
			return r.Header.Get("Origin") == s.cfg.ExtensionOrigin
		},
	}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	// 被劝退的实例（另一实例在线）是正常等待，不算连接异常：hub 已按「实例组合」记过日志，这里不再逐次记录
	if err := s.hub.Run(conn, s.cfg.AuthToken); err != nil && !errors.Is(err, errExtensionBusy) {
		s.logger.Printf("extension websocket closed: %v", err)
	}
}

func (s *Server) call(w http.ResponseWriter, r *http.Request, action, pageID string, params map[string]any) {
	result, ok := s.callResult(w, r, action, pageID, params)
	if !ok {
		return
	}
	writeOK(w, result.Data)
}

// callResult runs one extension command. It writes the error envelope itself
// when the command fails, in which case ok is false and the result is empty.
func (s *Server) callResult(w http.ResponseWriter, r *http.Request, action, pageID string, params map[string]any) (CommandResult, bool) {
	normalized, err := normalizeParams(params)
	if err != nil {
		writeErr(w, CodeInvalidParam, "params must be JSON serializable")
		return CommandResult{}, false
	}
	timeout := s.commandTimeout(action, normalized)
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	result := s.hub.Call(ctx, action, pageID, normalized)
	if !result.OK {
		code := result.Code
		if code == 0 {
			code = CodeActionFailed
		}
		message := result.Message
		if message == "" {
			message = "extension command failed"
		}
		// 扩展随失败返回的 data（如导航失败的目标地址与 page_id）原样带回，调用方据此继续等待或清理
		writeErrData(w, code, message, result.Data)
		return CommandResult{}, false
	}
	return result, true
}

func (s *Server) commandTimeout(action string, params map[string]any) time.Duration {
	ms := s.cfg.CommandTimeoutMS
	if action == "wait_human" || action == "wait_for" || action == "wait" || action == "new" || action == "navigate" {
		key := "timeout_ms"
		if action == "wait" {
			key = "wait_ms"
		}
		if value, ok := numberParam(params, key); ok && value > 0 {
			ms = int(value)
		}
	}
	// A same-origin fetch carries its own deadline: a slow JSON API or a
	// large download must not be cut off by the generic command timeout.
	if action == "look" && params["info"] == "fetch" {
		if value, ok := numberParam(params, "timeout_ms"); ok && value > float64(ms) {
			ms = int(value)
		}
		// A challenge warm-up (challenge_status) adds one navigation before the
		// fetch is retried, so the command has to outlast that navigation too.
		if fetchChallengeRequested(params) {
			ms += navigateBudgetMS(params)
		}
	}
	if ms > s.cfg.MaxHumanWaitMS {
		ms = s.cfg.MaxHumanWaitMS
	}
	if action == "look" {
		// A full-page screenshot scrolls the tab and captures every segment,
		// which takes far longer than a single visible-window capture.
		if full, ok := params["full_page"].(bool); ok && full && ms < fullPageLookTimeoutMS {
			ms = fullPageLookTimeoutMS
		}
	}
	if action == "wait_human" || action == "wait_for" || action == "wait" || action == "new" || action == "navigate" {
		// Must outlast the extension's own worst case beyond timeout_ms, so the caller gets the
		// extension's structured result (load_timeout / 2101 not_committed) instead of this
		// generic timeout: navigate spends up to 4 s on the document marker + 10 s on
		// tabs.update + 3 s on the closing tabs.get; a wait_for whose page is blocked by a JS
		// dialog loses up to 15 s per check injection. The extension's queue guard mirrors
		// this figure (+2 s) so it never fires while the bridge is still waiting.
		ms += 18000
	}
	return time.Duration(ms) * time.Millisecond
}

func numberParam(params map[string]any, key string) (float64, bool) {
	value, ok := params[key]
	if !ok {
		return 0, false
	}
	switch v := value.(type) {
	case float64:
		return v, true
	case int:
		return float64(v), true
	case json.Number:
		n, err := v.Float64()
		return n, err == nil
	default:
		return 0, false
	}
}

// defaultNavigateBudgetMS is the navigation timeout the extension applies when
// neither timeout_ms nor wait_ms is supplied (same rule as action=navigate).
const defaultNavigateBudgetMS = 30000

// fetchChallengeRequested reports whether a same-origin fetch asked for the
// one-shot challenge warm-up: challenge_status holding at least one positive
// HTTP status. The extension performs the navigation and the retry itself; the
// bridge only passes the param through unchanged and budgets the extra time.
// The value is read through JSON so both the wire form ([]any of float64, after
// normalizeParams) and []int from callers compare the same way; anything that
// is not an array of numbers (including an empty array) means "not requested".
func fetchChallengeRequested(params map[string]any) bool {
	raw, err := json.Marshal(params["challenge_status"])
	if err != nil || string(raw) == "null" {
		return false
	}
	var statuses []float64
	if err := json.Unmarshal(raw, &statuses); err != nil {
		return false
	}
	for _, status := range statuses {
		if status > 0 {
			return true
		}
	}
	return false
}

// navigateBudgetMS mirrors the extension's navigate timeout rule: timeout_ms or
// wait_ms when supplied, otherwise the 30 s navigate default.
func navigateBudgetMS(params map[string]any) int {
	for _, key := range []string{"timeout_ms", "wait_ms"} {
		if value, ok := numberParam(params, key); ok && value > 0 {
			return int(value)
		}
	}
	return defaultNavigateBudgetMS
}

func requestToken(r *http.Request) string {
	if header := r.Header.Get("Authorization"); strings.HasPrefix(header, "Bearer ") {
		return strings.TrimPrefix(header, "Bearer ")
	}
	return r.Header.Get("X-Auth-Token")
}

func tokenEqual(got, expected string) bool {
	return len(got) > 0 && subtle.ConstantTimeCompare([]byte(got), []byte(expected)) == 1
}

func decodeJSON(w http.ResponseWriter, r *http.Request, out any) bool {
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(out); err != nil {
		writeErr(w, CodeInvalidJSON, "invalid JSON body: "+err.Error())
		return false
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		writeErr(w, CodeInvalidJSON, "request body must contain exactly one JSON value")
		return false
	}
	return true
}

func writeOK(w http.ResponseWriter, data any) {
	writeJSON(w, Envelope{Code: CodeOK, Message: "ok", Data: data})
}

func writeErr(w http.ResponseWriter, code int, message string) {
	writeJSON(w, Envelope{Code: code, Message: message})
}

// writeErrData is writeErr with the data of a failed extension command kept in
// the envelope, e.g. the target URL and page_id of a navigation failure.
func writeErrData(w http.ResponseWriter, code int, message string, data any) {
	if data == nil {
		writeErr(w, code, message)
		return
	}
	writeJSON(w, Envelope{Code: code, Message: message, Data: data})
}

func writeJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(value)
}

func (s *Server) String() string {
	return fmt.Sprintf("bridge(%s)", s.cfg.HTTPBaseURL())
}
