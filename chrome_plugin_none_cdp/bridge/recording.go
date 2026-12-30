package bridge

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"sync"
	"time"

	"github.com/liusm191/GoWebDebugTool/recorder"
)

// ── 网页操作录制（非 CDP 插件模式）──────────────────────────────────────
//
// 采集在扩展侧（visible_tab / tab_capture / synthetic），帧经 WebSocket 回到桥，
// 由与 CDP 模式共用的 recorder 包落盘并编码为 MP4。
// REST 动作名与 CDP 模式完全一致：start_recording / stop_recording /
// recording_status / record，调用方只需切换端点形状。

type bridgeRecording struct {
	session *recorder.Session
	pageID  string
	last    recorder.Result
}

type recordingManager struct {
	mu     sync.Mutex
	byPage map[string]*bridgeRecording
	byID   map[string]*bridgeRecording
	dir    string
}

func newRecordingManager(dir string) *recordingManager {
	return &recordingManager{
		byPage: map[string]*bridgeRecording{},
		byID:   map[string]*bridgeRecording{},
		dir:    dir,
	}
}

func (m *recordingManager) active(pageID string) *bridgeRecording {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.byPage[pageID]
}

func (m *recordingManager) byRecordingID(id string) *bridgeRecording {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.byID[id]
}

func (m *recordingManager) handleFrame(msg FrameMessage) {
	rec := m.byRecordingID(msg.RecordingID)
	if rec == nil {
		return
	}
	data, err := base64.StdEncoding.DecodeString(msg.Data)
	if err != nil || len(data) == 0 {
		return
	}
	rec.session.AddFrame(data, time.Now())
}

func (m *recordingManager) handleCursor(msg CursorMessage) {
	rec := m.byRecordingID(msg.RecordingID)
	if rec == nil {
		return
	}
	switch msg.Kind {
	case "set":
		rec.session.CursorSet(msg.X, msg.Y)
	case "ripple":
		rec.session.ClickRipple(msg.X, msg.Y)
	default:
		rec.session.CursorMove(msg.X, msg.Y, 350*time.Millisecond)
	}
}

func (m *recordingManager) handleEnd(msg RecordingEndMessage) {
	rec := m.byRecordingID(msg.RecordingID)
	if rec == nil {
		return
	}
	if msg.Reason != "" {
		rec.session.MarkInterrupted(msg.Reason)
	}
}

// onExtensionDisconnected 扩展瞬断：无法续录，立即合成已收到的帧。
func (m *recordingManager) onExtensionDisconnected() {
	m.mu.Lock()
	all := make([]*bridgeRecording, 0, len(m.byPage))
	for _, rec := range m.byPage {
		all = append(all, rec)
	}
	m.mu.Unlock()
	for _, rec := range all {
		rec.session.MarkInterrupted("extension disconnected")
		rec.session.Stop(false)
	}
}

// recordingOptions 把 REST 参数翻译成 recorder.Options（与 CDP 模式字段一致）。
func (m *recordingManager) recordingOptions(pageID string, p map[string]any) (recorder.Options, error) {
	opts := recorder.Options{
		FPS:    15,
		Cursor: boolParam(p, "cursor", true),
		Dir:    m.dir,
		Name:   pageID,
		Source: stringParam(p, "source", "auto"),
	}
	if abs, err := filepath.Abs(opts.Dir); err == nil {
		opts.Dir = abs
	}
	if v, ok := numberParam(p, "fps"); ok {
		opts.FPS = int(v)
	}
	if opts.FPS < 1 || opts.FPS > 60 {
		return opts, fmt.Errorf("fps must be in 1..60")
	}
	if v, ok := numberParam(p, "max_duration_ms"); ok {
		if v < 1000 || v > 3600000 {
			return opts, fmt.Errorf("max_duration_ms must be in 1000..3600000")
		}
		opts.MaxDurationMS = int(v)
	}
	if v, ok := numberParam(p, "quality"); ok && (v < 1 || v > 100) {
		return opts, fmt.Errorf("quality must be in 1..100")
	}
	if v := stringParam(p, "output_path", ""); v != "" {
		if !filepath.IsAbs(v) {
			return opts, fmt.Errorf("output_path must be an absolute path")
		}
		opts.OutputPath = v
	}
	if v := stringParam(p, "encoder", ""); v != "" {
		if v != "libx264" && v != "h264_videotoolbox" {
			return opts, fmt.Errorf("encoder must be libx264 or h264_videotoolbox")
		}
		opts.Encoder = v
	}
	if v, ok := numberParam(p, "crf"); ok && v > 0 {
		opts.CRF = int(v)
	}
	if v, ok := numberParam(p, "video_quality"); ok && v > 0 {
		opts.VideoQuality = int(v)
	}
	if v, ok := numberParam(p, "threads"); ok && v > 0 {
		opts.Threads = int(v)
	}
	if v, ok := numberParam(p, "max_width"); ok && v > 0 {
		opts.Width = int(v)
	}
	if v, ok := numberParam(p, "max_height"); ok && v > 0 {
		opts.Height = int(v)
	}
	// 输出尺寸（与采集限幅分开：width/height 也可直接指定）
	if v, ok := numberParam(p, "width"); ok && v > 0 {
		opts.Width = int(v)
	}
	if v, ok := numberParam(p, "height"); ok && v > 0 {
		opts.Height = int(v)
	}
	// 光标坐标映射所需的 CSS 视口尺寸
	if v, ok := numberParam(p, "viewport_width"); ok && v > 0 {
		opts.ViewportWidth = v
	}
	if v, ok := numberParam(p, "viewport_height"); ok && v > 0 {
		opts.ViewportHeight = v
	}
	opts.KeepFrames = boolParam(p, "keep_frames", false)
	switch opts.Source {
	case "auto", "tab_capture", "visible_tab", "synthetic":
	default:
		return opts, fmt.Errorf("source must be auto, tab_capture, visible_tab or synthetic")
	}
	return opts, nil
}

func stringParam(p map[string]any, key, fallback string) string {
	if p == nil {
		return fallback
	}
	if v, ok := p[key].(string); ok && v != "" {
		return v
	}
	return fallback
}

func boolParam(p map[string]any, key string, fallback bool) bool {
	if p == nil {
		return fallback
	}
	if v, ok := p[key].(bool); ok {
		return v
	}
	return fallback
}

// recordingFailure 是 beginRecording 的失败信息（错误码 + 附带 data）。
type recordingFailure struct {
	code    int
	message string
	data    any
}

// requiresAntiBotExtension 判断参数是否用到 0.9.0 才有的录制增强；旧扩展会静默忽略。
func requiresAntiBotExtension(params map[string]any) bool {
	for _, key := range []string{"activate_tab", "capture_fallback", "keep_foreground", "punctuation_pause_ms"} {
		if _, ok := params[key]; ok {
			return true
		}
	}
	return false
}

// waitChallenge 在录制中等待人机挑战页过去（只等待、不绕过）。
// 超时只记一条失败的步骤，不中断录制：画面里停在挑战页时仍由人工处理。
func (s *Server) waitChallenge(r *http.Request, pageID string, ms int) recorder.StepResult {
	step := recorder.StepResult{Action: "wait_challenge"}
	begin := time.Now()
	ctx, cancel := context.WithTimeout(r.Context(), time.Duration(ms)*time.Millisecond+10*time.Second)
	defer cancel()
	result := s.hub.Call(ctx, "wait_for", pageID, map[string]any{
		"challenge": true, "timeout_ms": ms,
	})
	step.MS = time.Since(begin).Milliseconds()
	step.OK = result.OK
	if !result.OK {
		step.Error = result.Message
	}
	return step
}

func isNavigationAction(action string) bool {
	switch action {
	case "navigate", "reload", "back", "forward":
		return true
	default:
		return false
	}
}

// startRecording 建会话 → 通知扩展开始采集。
// beginRecording 不写响应：record 动作只能在最后写一次信封（否则两个 JSON 会拼在同一个响应体里）。
func (s *Server) beginRecording(r *http.Request, req controlRequest) (*bridgeRecording, map[string]any, *recordingFailure) {
	if req.PageID == "" {
		return nil, nil, &recordingFailure{code: CodeInvalidParam, message: "page_id is required"}
	}
	if rec := s.recordings.active(req.PageID); rec != nil && rec.session.Status().State == recorder.StateRecording {
		return nil, nil, &recordingFailure{code: CodeRecordingFailed, message: "a recording is already running for this page"}
	}
	opts, err := s.recordings.recordingOptions(req.PageID, req.Params)
	if err != nil {
		return nil, nil, &recordingFailure{code: CodeInvalidParam, message: err.Error()}
	}
	// 参数级版本门禁：旧扩展不认识前台保持 / 采集降级 / 标点停顿，必须在桥接就拒绝。
	if requiresAntiBotExtension(req.Params) {
		if mismatch := s.hub.CheckCommand("record:anti_bot", nil); mismatch != nil && mismatch.Reason != MatchDisconnected {
			result := mismatchResult(mismatch, "", req.PageID)
			return nil, nil, &recordingFailure{code: result.Code, message: result.Message, data: result.Data}
		}
	}
	session, err := recorder.Start(opts)
	if err != nil {
		return nil, nil, &recordingFailure{code: CodeRecordingFailed, message: err.Error()}
	}
	rec := &bridgeRecording{session: session, pageID: req.PageID}
	s.recordings.mu.Lock()
	s.recordings.byPage[req.PageID] = rec
	s.recordings.byID[session.ID()] = rec
	s.recordings.mu.Unlock()

	params := map[string]any{}
	for k, v := range req.Params {
		params[k] = v
	}
	params["recording_id"] = session.ID()
	timeout := s.commandTimeout("start_recording", params)
	if consent, ok := numberParam(params, "consent_timeout_ms"); ok && consent > 0 {
		if extended := time.Duration(consent)*time.Millisecond + 20*time.Second; extended > timeout {
			timeout = extended
		}
	}
	if wait, ok := numberParam(params, "wait_ms"); ok && wait > 0 {
		if extended := time.Duration(wait)*time.Millisecond + 20*time.Second; extended > timeout {
			timeout = extended
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	result := s.hub.Call(ctx, "start_recording", req.PageID, params)
	if !result.OK {
		session.Stop(true)
		s.recordings.mu.Lock()
		delete(s.recordings.byPage, req.PageID)
		delete(s.recordings.byID, session.ID())
		s.recordings.mu.Unlock()
		code := result.Code
		if code == 0 {
			code = CodeRecordingFailed
		}
		return nil, nil, &recordingFailure{code: code, message: result.Message, data: result.Data}
	}
	data := map[string]any{
		"recording_id": session.ID(),
		"state":        recorder.StateRecording,
		"fps":          opts.FPS,
		"cursor":       opts.Cursor,
	}
	if result.Data != nil {
		data["extension"] = result.Data
		if ext, ok := result.Data.(map[string]any); ok {
			if source, ok := ext["source"].(string); ok {
				data["source"] = source
			}
			if degraded, ok := ext["degraded"].(bool); ok {
				data["degraded"] = degraded
			}
			if reason, ok := ext["reason"].(string); ok && reason != "" {
				data["reason"] = reason
			}
			// 扩展实测的 CSS 视口：用于把动作坐标映射到帧像素（调用方未显式给出时）
			if opts.ViewportWidth == 0 {
				if vw, ok := ext["viewport_width"].(float64); ok && vw > 0 {
					vh, _ := ext["viewport_height"].(float64)
					session.SetViewport(vw, vh)
					data["viewport_width"] = vw
					data["viewport_height"] = vh
				}
			}
		}
	}
	return rec, data, nil
}

func (s *Server) startRecording(w http.ResponseWriter, r *http.Request, req controlRequest) bool {
	rec, data, failure := s.beginRecording(r, req)
	if failure != nil {
		writeErrData(w, failure.code, failure.message, failure.data)
		return false
	}
	_ = rec
	writeOK(w, data)
	return true
}

// stopRecording 通知扩展停止 → 本地收尾 → 等待合成（最长 wait_ms，封顶 55s）。
func (s *Server) stopRecording(w http.ResponseWriter, r *http.Request, req controlRequest) {
	rec := s.recordings.active(req.PageID)
	if rec == nil {
		writeErr(w, CodeRecordingFailed, "no recording for this page")
		return
	}
	params := map[string]any{}
	for k, v := range req.Params {
		params[k] = v
	}
	ctx, cancel := context.WithTimeout(r.Context(), s.commandTimeout("stop_recording", params))
	result := s.hub.Call(ctx, "stop_recording", req.PageID, params)
	cancel()
	if !result.OK {
		rec.session.MarkInterrupted(result.Message)
	}
	rec.session.Stop(boolParam(params, "discard", false))
	wait := 30 * time.Second
	if v, ok := numberParam(params, "wait_ms"); ok && v >= 0 {
		wait = time.Duration(v) * time.Millisecond
	}
	if wait > 55*time.Second {
		wait = 55 * time.Second
	}
	final, _ := rec.session.Wait(wait)
	rec.last = final
	writeOK(w, final)
}

func (s *Server) recordingStatus(w http.ResponseWriter, req controlRequest) {
	rec := s.recordings.active(req.PageID)
	if rec == nil {
		writeOK(w, map[string]any{"state": "idle", "recording_id": ""})
		return
	}
	final, _ := rec.session.Wait(0)
	rec.last = final
	writeOK(w, final)
}

// recordScript 一次性脚本录制：start → 逐步执行 → stop。
func (s *Server) recordScript(w http.ResponseWriter, r *http.Request, req controlRequest) {
	rawSteps, ok := req.Params["steps"].([]any)
	if !ok || len(rawSteps) == 0 {
		writeErr(w, CodeInvalidParam, "record requires a non-empty steps array")
		return
	}
	// 先把录制启动：record 只在最后写一次信封（start 的响应不能提前写出去）
	rec, _, failure := s.beginRecording(r, req)
	if failure != nil {
		writeErrData(w, failure.code, failure.message, failure.data)
		return
	}
	if rec == nil {
		return
	}
	continueOnError := boolParam(req.Params, "continue_on_error", false)
	challengeMS := 0
	if v, ok := numberParam(req.Params, "wait_challenge_ms"); ok && v > 0 {
		challengeMS = int(v)
	}
	results := make([]recorder.StepResult, 0, len(rawSteps)+2)
	if challengeMS > 0 {
		// 第一步之前先等挑战页过去（反爬站点导航后才会跑挑战脚本）。
		results = append(results, s.waitChallenge(r, req.PageID, challengeMS))
	}
	for _, raw := range rawSteps {
		action, params, err := parsePluginStep(raw)
		if err != nil {
			rec.session.SetSteps(results)
			s.stopRecording(w, r, req)
			return
		}
		begin := time.Now()
		step := recorder.StepResult{Action: action}
		ctx, cancel := context.WithTimeout(r.Context(), s.commandTimeout(action, params))
		result := s.hub.Call(ctx, action, req.PageID, params)
		cancel()
		step.MS = time.Since(begin).Milliseconds()
		if !result.OK {
			step.Error = result.Message
			results = append(results, step)
			if result.Code == CodeExtensionDisconnected {
				rec.session.MarkInterrupted("extension disconnected")
			}
			if !continueOnError {
				break
			}
			continue
		}
		step.OK = true
		results = append(results, step)
		if challengeMS > 0 && isNavigationAction(action) {
			// 导航会触发新的挑战页；自动等它过去再继续后续步骤。
			results = append(results, s.waitChallenge(r, req.PageID, challengeMS))
		}
		if r.Context().Err() != nil {
			break
		}
	}
	rec.session.SetSteps(results)
	s.stopRecording(w, r, req)
}

// parsePluginStep 解析 record.steps 的一步，等待时长字段做两模式归一。
func parsePluginStep(raw any) (string, map[string]any, error) {
	item, ok := raw.(map[string]any)
	if !ok {
		return "", nil, errors.New("each step must be an object with action and params")
	}
	action, _ := item["action"].(string)
	if action == "" {
		return "", nil, errors.New("step.action is required")
	}
	params := map[string]any{}
	if rawParams, ok := item["params"].(map[string]any); ok {
		params = rawParams
	}
	for _, key := range []string{"duration_ms", "wait_ms", "ms", "selector", "text", "url", "key"} {
		if v, ok := item[key]; ok {
			if _, exists := params[key]; !exists {
				params[key] = v
			}
		}
	}
	if action == "wait" {
		if _, ok := params["wait_ms"]; !ok {
			for _, alias := range []string{"duration_ms", "ms"} {
				if v, ok := params[alias]; ok {
					params["wait_ms"] = v
					break
				}
			}
		}
	}
	return action, params, nil
}

// handleRecordingControl 录制动作的统一入口。
func (s *Server) handleRecordingControl(w http.ResponseWriter, r *http.Request, req controlRequest) {
	switch req.Action {
	case "start_recording":
		s.startRecording(w, r, req)
	case "stop_recording":
		s.stopRecording(w, r, req)
	case "recording_status":
		s.recordingStatus(w, req)
	case "record":
		s.recordScript(w, r, req)
	default:
		writeErr(w, CodeInvalidParam, "unknown recording action "+req.Action)
	}
}
