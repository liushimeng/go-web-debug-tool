package main

import (
	"context"
	"encoding/base64"
	"fmt"
	"path/filepath"
	"sync"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"

	"github.com/liusm191/GoWebDebugTool/recorder"
)

// ── 网页操作录制（CDP 模式）──────────────────────────────────────────────
//
// Page.startScreencast 把页面 repaint 推成 JPEG 帧，ack 之后浏览器才继续推。
// 三条录制动作刻意不走 DispatchActionWithCtx 的统一 actionMu：
//   - record 要在录制期间逐步执行其它 action（每一步自己会拿锁）；
//   - stop_recording 的合成可能远长于 page_timeout_seconds，不能占着页面锁。
// 只在真正操作 CDP 时用 withPageAction 短暂持锁。

// pageRecording 是某页面当前（或最近一次）的录制。
type pageRecording struct {
	session   *recorder.Session
	executor  cdp.Executor
	ackCtx    context.Context
	ackCancel context.CancelFunc

	restoreViewport bool
	width           int
	height          int
	scale           float64
	mobile          bool

	stopOnce sync.Once
	last     recorder.Result
}

// recordingRegistry 管理进程内所有页面的录制会话。
type recordingRegistry struct {
	mu     sync.Mutex
	byPage map[string]*pageRecording
	dir    string
}

var recorders = &recordingRegistry{
	byPage: map[string]*pageRecording{},
	dir:    "./recordings",
}

func (r *recordingRegistry) active(pageID string) *pageRecording {
	r.mu.Lock()
	defer r.mu.Unlock()
	rec := r.byPage[pageID]
	if rec == nil || rec.session.Status().State != recorder.StateRecording {
		return nil
	}
	return rec
}

func (r *recordingRegistry) current(pageID string) *pageRecording {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.byPage[pageID]
}

// recordRunCDP 是录制路径上的 CDP 执行入口，单测可替换（与 dispatchFetchCommand 同一模式）。
var recordRunCDP = runCDP

// withPageAction 在页面锁内执行一段 CDP 操作，与 DispatchActionWithCtx 的 ctx 替换语义一致。
func withPageAction(ctx context.Context, e *PageEntry, fn func() error) error {
	e.actionMu.Lock()
	defer e.actionMu.Unlock()
	orig := e.Ctx
	e.Ctx = ctx
	defer func() { e.Ctx = orig }()
	return fn()
}

// recordingOptions 把 REST 参数翻译成 recorder.Options。
func recordingOptions(e *PageEntry, p map[string]any) (recorder.Options, error) {
	opts := recorder.Options{
		FPS:    15,
		Cursor: boolParam(p, "cursor", true),
		Dir:    recorders.dir,
		Name:   e.ID,
		Source: "cdp_screencast",
	}
	if abs, err := filepath.Abs(opts.Dir); err == nil {
		opts.Dir = abs
	}
	if v, ok := pNum(p, "fps"); ok && v > 0 {
		opts.FPS = int(v)
	}
	if opts.FPS < 1 || opts.FPS > 60 {
		return opts, fmt.Errorf("%w: fps must be in 1..60", ErrInvalidParam)
	}
	if v, ok := pNum(p, "max_duration_ms"); ok && v > 0 {
		opts.MaxDurationMS = int(v)
	}
	if v, ok := pNum(p, "max_duration_ms"); ok && (v < 1000 || v > 3600000) {
		return opts, fmt.Errorf("%w: max_duration_ms must be in 1000..3600000", ErrInvalidParam)
	}
	if v, ok := pStr(p, "output_path"); ok && v != "" {
		opts.OutputPath = v
		if !filepath.IsAbs(v) {
			return opts, fmt.Errorf("%w: output_path must be an absolute path", ErrInvalidParam)
		}
	}
	if v, ok := pStr(p, "encoder"); ok && v != "" {
		if v != "libx264" && v != "h264_videotoolbox" {
			return opts, fmt.Errorf("%w: encoder must be libx264 or h264_videotoolbox", ErrInvalidParam)
		}
		opts.Encoder = v
	}
	if v, ok := pNum(p, "crf"); ok && v > 0 {
		opts.CRF = int(v)
	}
	if v, ok := pNum(p, "video_quality"); ok && v > 0 {
		opts.VideoQuality = int(v)
	}
	if v, ok := pNum(p, "threads"); ok && v > 0 {
		opts.Threads = int(v)
	}
	opts.KeepFrames = boolParam(p, "keep_frames", false)
	return opts, nil
}

func intParam(p map[string]any, key string, fallback int) int {
	if v, ok := pNum(p, key); ok {
		return int(v)
	}
	return fallback
}

// startRecording 启动后台录制。
func startRecording(e *PageEntry, p map[string]any) (any, error) {
	if recorders.active(e.ID) != nil {
		return nil, fmt.Errorf("%w: a recording is already running for this page", ErrRecordingFailed)
	}
	opts, err := recordingOptions(e, p)
	if err != nil {
		return nil, err
	}
	quality := intParam(p, "quality", 80)
	if quality < 1 || quality > 100 {
		return nil, fmt.Errorf("%w: quality must be in 1..100", ErrInvalidParam)
	}
	maxWidth := intParam(p, "max_width", 0)
	maxHeight := intParam(p, "max_height", 0)
	width := intParam(p, "width", 0)
	height := intParam(p, "height", 0)
	scale := 1.0
	if v, ok := pNum(p, "device_scale_factor"); ok && v > 0 {
		scale = v
	}

	rec := &pageRecording{width: width, height: height, scale: scale}
	ackCtx, ackCancel := context.WithCancel(context.Background())
	rec.ackCtx, rec.ackCancel = ackCtx, ackCancel

	err = withPageAction(e.Ctx, e, func() error {
		if width > 0 && height > 0 {
			if err := recordRunCDP(e.Ctx, chromedp.ActionFunc(func(ctx context.Context) error {
				return emulation.SetDeviceMetricsOverride(int64(width), int64(height), scale, false).Do(ctx)
			})); err != nil {
				return wrapAction(err)
			}
			rec.restoreViewport = true
		}
		if tgt := chromedp.FromContext(e.Ctx); tgt != nil && tgt.Target != nil {
			rec.executor = tgt.Target
		}
		// 视口 CSS 尺寸：光标坐标映射用
		var viewport map[string]any
		if err := recordRunCDP(e.Ctx, chromedp.Evaluate(
			`({width: window.innerWidth, height: window.innerHeight})`, &viewport)); err == nil {
			if w, ok := viewport["width"].(float64); ok {
				opts.ViewportWidth = w
			}
			if h, ok := viewport["height"].(float64); ok {
				opts.ViewportHeight = h
			}
		}
		opts.Width, opts.Height = intParam(p, "width", 0), intParam(p, "height", 0)
		if opts.Width > 0 && scale != 1 {
			opts.Width = int(float64(opts.Width) * scale)
			opts.Height = int(float64(opts.Height) * scale)
		}
		session, err := recorder.Start(opts)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrRecordingFailed, err)
		}
		rec.session = session
		cast := page.StartScreencast().
			WithFormat(page.ScreencastFormatJpeg).
			WithQuality(int64(quality)).
			WithEveryNthFrame(1)
		if maxWidth > 0 {
			cast = cast.WithMaxWidth(int64(maxWidth))
		}
		if maxHeight > 0 {
			cast = cast.WithMaxHeight(int64(maxHeight))
		}
		// 后台/新开的 Tab 默认不可见，Chrome 不会为它们推 screencast 帧：
		// 实测不加这两步时一帧都收不到，加上后 ~50 fps。
		if err := recordRunCDP(e.Ctx, page.Enable(), page.BringToFront(),
			emulation.SetFocusEmulationEnabled(true)); err != nil {
			session.Stop(true)
			return fmt.Errorf("%w: prepare page for screencast: %v", ErrRecordingFailed, err)
		}
		if err := recordRunCDP(e.Ctx, cast); err != nil {
			session.Stop(true)
			return fmt.Errorf("%w: start screencast: %v", ErrRecordingFailed, err)
		}
		return nil
	})
	if err != nil {
		rec.ackCancel()
		if rec.restoreViewport {
			_ = withPageAction(e.Ctx, e, func() error {
				return recordRunCDP(e.Ctx, chromedp.ActionFunc(func(ctx context.Context) error {
					return emulation.ClearDeviceMetricsOverride().Do(ctx)
				}))
			})
		}
		return nil, err
	}

	recorders.mu.Lock()
	recorders.byPage[e.ID] = rec
	recorders.mu.Unlock()
	return map[string]any{
		"recording_id": rec.session.ID(),
		"state":        recorder.StateRecording,
		"fps":          opts.FPS,
		"source":       opts.Source,
		"cursor":       opts.Cursor,
	}, nil
}

// handleFrame 在 PageEntry 的既有 target 监听器里收 screencast 帧。
// 监听器随页面创建时以页面级 context 注册（page_manager.attachListeners），
// 不受单个 action ctx 生命周期影响；回调里不做任何同步 CDP 调用。
func (r *recordingRegistry) handleFrame(e *PageEntry, frame *page.EventScreencastFrame) {
	rec := r.current(e.ID)
	if rec == nil {
		return
	}
	data, err := base64.StdEncoding.DecodeString(frame.Data)
	if err != nil || len(data) == 0 {
		return
	}
	rec.session.AddFrame(data, time.Now())
	// ack 必须离开读循环：与 dispatchFetchCommand 同一原因，同步调用会死锁
	executor := rec.executor
	ackCtx := rec.ackCtx
	go func() {
		defer func() { _ = recover() }()
		if executor == nil {
			return
		}
		_ = page.ScreencastFrameAck(frame.SessionID).Do(cdp.WithExecutor(ackCtx, executor))
	}()
}

// stopRecording 停止采集并等待合成（最长 wait_ms，且不超过当前 action ctx 的余量）。
func stopRecording(e *PageEntry, p map[string]any) (any, error) {
	rec := recorders.current(e.ID)
	if rec == nil {
		return nil, fmt.Errorf("%w: no recording for this page", ErrRecordingFailed)
	}
	if rec.session.Status().State == recorder.StateRecording {
		err := withPageAction(e.Ctx, e, func() error {
			if err := recordRunCDP(e.Ctx, page.StopScreencast()); err != nil {
				return wrapAction(err)
			}
			if err := recordRunCDP(e.Ctx, emulation.SetFocusEmulationEnabled(false)); err != nil {
				return wrapAction(err)
			}
			if rec.restoreViewport {
				if err := recordRunCDP(e.Ctx, chromedp.ActionFunc(func(ctx context.Context) error {
					return emulation.ClearDeviceMetricsOverride().Do(ctx)
				})); err != nil {
					return wrapAction(err)
				}
				rec.restoreViewport = false
			}
			return nil
		})
		if err != nil {
			// 停不掉 screencast 也要把已录素材保住
			rec.session.MarkInterrupted("stop_screencast_failed")
		}
		rec.stopOnce.Do(func() { rec.session.Stop(boolParam(p, "discard", false)) })
	}
	result, _ := rec.session.Wait(recordingWait(e, p))
	rec.last = result
	return result, nil
}

// recordingWait 计算 stop/record 的等待预算：默认 30s，封顶 55s，
// 并且永远小于当前 action ctx 的剩余时间（否则会被 handler 当成动作超时）。
func recordingWait(e *PageEntry, p map[string]any) time.Duration {
	waitMS := intParam(p, "wait_ms", 30000)
	if waitMS < 0 {
		waitMS = 0
	}
	if waitMS > 55000 {
		waitMS = 55000
	}
	wait := time.Duration(waitMS) * time.Millisecond
	if deadline, ok := e.Ctx.Deadline(); ok {
		if remaining := time.Until(deadline) - 2*time.Second; remaining < wait {
			wait = remaining
		}
	}
	if wait < 0 {
		wait = 0
	}
	return wait
}

func recordingStatus(e *PageEntry) (any, error) {
	rec := recorders.current(e.ID)
	if rec == nil {
		return map[string]any{"state": "idle", "recording_id": ""}, nil
	}
	result, _ := rec.session.Wait(0)
	rec.last = result
	return result, nil
}

// actRecordScript 一次性脚本录制：start → 逐步执行 → stop → 返回当前状态。
func actRecordScript(ctx context.Context, e *PageEntry, p map[string]any) (any, error) {
	rawSteps, ok := p["steps"].([]any)
	if !ok || len(rawSteps) == 0 {
		return nil, fmt.Errorf("%w: record requires a non-empty steps array", ErrInvalidParam)
	}
	continueOnError := boolParam(p, "continue_on_error", false)
	if _, err := startRecording(e, p); err != nil {
		return nil, err
	}
	rec := recorders.current(e.ID)
	challengeMS := 0
	if v, ok := pNum(p, "wait_challenge_ms"); ok && v > 0 {
		challengeMS = int(v)
	}
	results := make([]recorder.StepResult, 0, len(rawSteps)+2)
	if challengeMS > 0 {
		results = append(results, waitChallengeStep(ctx, e, challengeMS))
	}
	for _, raw := range rawSteps {
		action, params, err := parseRecordStep(raw)
		if err != nil {
			rec.session.SetSteps(results)
			_, _ = stopRecording(e, p)
			return nil, err
		}
		begin := time.Now()
		step := recorder.StepResult{Action: action}
		// 每一步都用当前 action 的锁与超时语义；等待型步骤用自身 timeout_ms/wait_ms
		stepCtx, cancel := stepContext(ctx, action, params)
		_, err = DispatchActionWithCtx(stepCtx, e, action, params)
		cancel()
		step.MS = time.Since(begin).Milliseconds()
		if err != nil {
			step.Error = err.Error()
			results = append(results, step)
			if !continueOnError {
				break
			}
			continue
		}
		step.OK = true
		results = append(results, step)
		if challengeMS > 0 && isRecordNavigationAction(action) {
			results = append(results, waitChallengeStep(ctx, e, challengeMS))
		}
	}
	rec.session.SetSteps(results)
	return stopRecording(e, p)
}

func isRecordNavigationAction(action string) bool {
	switch action {
	case "navigate", "reload", "back", "forward":
		return true
	default:
		return false
	}
}

// waitChallengeStep 等待人机挑战页过去（只等待、不绕过）；超时只记步骤失败，不中断录制。
func waitChallengeStep(ctx context.Context, e *PageEntry, ms int) recorder.StepResult {
	step := recorder.StepResult{Action: "wait_challenge"}
	begin := time.Now()
	stepCtx, cancel := stepContext(ctx, "wait_for", map[string]any{
		"challenge": true, "timeout_ms": ms,
	})
	_, err := DispatchActionWithCtx(stepCtx, e, "wait_for", map[string]any{
		"challenge": true, "timeout_ms": ms,
	})
	cancel()
	step.MS = time.Since(begin).Milliseconds()
	step.OK = err == nil
	if err != nil {
		step.Error = err.Error()
	}
	return step
}

// stepContext 为单步派生 ctx：以整段 record 的 ctx 为父级，客户端断开或总预算耗尽时
// 各步一起取消；等待型步骤再按自己的 timeout_ms/wait_ms 放宽单步预算。
func stepContext(ctx context.Context, action string, params map[string]any) (context.Context, context.CancelFunc) {
	budget := 60 * time.Second
	if action == "wait" || action == "wait_for" {
		for _, key := range []string{"timeout_ms", "wait_ms", "duration_ms"} {
			if ms, ok := pNum(params, key); ok && ms > 0 {
				budget = time.Duration(ms)*time.Millisecond + 10*time.Second
				break
			}
		}
	}
	return context.WithTimeout(ctx, budget)
}

// parseRecordStep 解析 steps 里的一步；等待时长字段做两模式归一。
func parseRecordStep(raw any) (string, map[string]any, error) {
	item, ok := raw.(map[string]any)
	if !ok {
		return "", nil, fmt.Errorf("%w: each step must be an object with action and params", ErrInvalidParam)
	}
	action, _ := item["action"].(string)
	if action == "" {
		return "", nil, fmt.Errorf("%w: step.action is required", ErrInvalidParam)
	}
	params := map[string]any{}
	if rawParams, ok := item["params"].(map[string]any); ok {
		params = rawParams
	}
	// 简写：{"action":"wait","params":{"ms":800}} 或 {"action":"wait","duration_ms":800}
	for _, key := range []string{"duration_ms", "wait_ms", "ms", "selector", "text", "url", "key"} {
		if v, ok := item[key]; ok {
			if _, exists := params[key]; !exists {
				params[key] = v
			}
		}
	}
	if action == "wait" {
		if _, ok := params["duration_ms"]; !ok {
			for _, alias := range []string{"wait_ms", "ms"} {
				if v, ok := params[alias]; ok {
					params["duration_ms"] = v
					break
				}
			}
		}
	}
	return action, params, nil
}

// recordCursorTo 在动作前把虚拟光标移到选择器中心，返回 CSS 坐标。
// 光标动画期间不执行点击，保证视频里「先移到、再点击、后出现页面反馈」。
func recordCursorTo(e *PageEntry, sel string, ripple bool) {
	rec := recorders.active(e.ID)
	if rec == nil {
		return
	}
	var point map[string]float64
	js := fmt.Sprintf(`(()=>{const el=document.querySelector(%q);if(!el)return null;
el.scrollIntoView({block:'center',inline:'nearest',behavior:'instant'});
const r=el.getBoundingClientRect();
return {x:r.left+r.width/2,y:r.top+r.height/2};})()`, sel)
	if err := recordRunCDP(e.Ctx, chromedp.Evaluate(js, &point)); err != nil || point == nil {
		return
	}
	x, y := point["x"], point["y"]
	rec.session.CursorMove(x, y, 350*time.Millisecond)
	time.Sleep(350 * time.Millisecond)
	if ripple {
		rec.session.ClickRipple(x, y)
	}
}

// onPageClosed 在页面被关闭/回收时收尾：已录部分仍然产出。
func (r *recordingRegistry) onPageClosed(e *PageEntry) {
	rec := r.current(e.ID)
	if rec == nil {
		return
	}
	rec.ackCancel()
	rec.session.MarkInterrupted("page_closed")
	rec.stopOnce.Do(func() { rec.session.Stop(false) })
}

// stopAll 在服务退出时停止全部录制，并给合成留出时间。
func (r *recordingRegistry) stopAll(wait time.Duration) {
	r.mu.Lock()
	all := make([]*pageRecording, 0, len(r.byPage))
	for _, rec := range r.byPage {
		all = append(all, rec)
	}
	r.mu.Unlock()
	deadline := time.Now().Add(wait)
	for _, rec := range all {
		rec.ackCancel()
		rec.session.MarkInterrupted("service_shutdown")
		rec.stopOnce.Do(func() { rec.session.Stop(false) })
	}
	for _, rec := range all {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return
		}
		rec.last, _ = rec.session.Wait(remaining)
	}
}

// recordActionBudget 计算 record 动作的预算：普通 action 的两倍基准 + 每步等待时长，
// 封顶 max_duration_ms + 60s 编码余量。长脚本录制不再被 60s 的 page_timeout 掐断。
func recordActionBudget(p map[string]any, base time.Duration) time.Duration {
	budget := 2 * base
	steps, _ := p["steps"].([]any)
	for _, raw := range steps {
		action, params, err := parseRecordStep(raw)
		if err != nil {
			continue
		}
		wait := base
		if action == "wait" || action == "wait_for" {
			for _, key := range []string{"duration_ms", "wait_ms", "timeout_ms"} {
				if v, ok := pNum(params, key); ok && v > 0 {
					wait = time.Duration(v)*time.Millisecond + 10*time.Second
					break
				}
			}
		}
		budget += wait
	}
	limit := time.Duration(intParam(p, "max_duration_ms", 600000))*time.Millisecond + 60*time.Second
	if budget > limit {
		budget = limit
	}
	if budget > 65*time.Minute {
		budget = 65 * time.Minute
	}
	return budget
}
