package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"

	"github.com/liusm191/GoWebDebugTool/recorder"
)

// resetRecorders 隔离每个用例的录制注册表与 CDP 桩。
func resetRecorders(t *testing.T) {
	t.Helper()
	recorders.mu.Lock()
	recorders.byPage = map[string]*pageRecording{}
	recorders.dir = t.TempDir()
	recorders.mu.Unlock()
	previous := recordRunCDP
	recordRunCDP = func(ctx context.Context, tasks ...chromedp.Action) error { return nil }
	t.Cleanup(func() {
		recordRunCDP = previous
		recorders.mu.Lock()
		recorders.byPage = map[string]*pageRecording{}
		recorders.mu.Unlock()
	})
}

func testEntry(id string) *PageEntry {
	return &PageEntry{
		ID: id, Ctx: context.Background(), CreatedAt: time.Now(), LastUsedAt: time.Now(),
		State: PageStateActive, console: newRing[ConsoleEvent](4), network: newRing[NetworkEvent](4),
	}
}

func feedFrames(e *PageEntry, count int) {
	jpeg := testFrameForRecording(0)
	for i := 0; i < count; i++ {
		recorders.handleFrame(e, &page.EventScreencastFrame{Data: jpeg, SessionID: int64(i + 1)})
	}
}

// testFrameForRecording 复用 recorder 包的测试帧生成逻辑（同包内小工具，避免跨包测试依赖）。
func testFrameForRecording(index int) string {
	return recordingTestJPEG
}

// recordingTestJPEG 是一张 64x64 纯色 JPEG（init 里生成，供 handleFrame 喂帧）。
var recordingTestJPEG string

func init() {
	img := image.NewRGBA(image.Rect(0, 0, 64, 64))
	for y := 0; y < 64; y++ {
		for x := 0; x < 64; x++ {
			img.SetRGBA(x, y, color.RGBA{R: 30, G: 90, B: 160, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 80}); err != nil {
		panic(err)
	}
	recordingTestJPEG = base64.StdEncoding.EncodeToString(buf.Bytes())
}

func TestRecordingStartStopProducesVideo(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	resetRecorders(t)
	e := testEntry("p_rec1")
	started, err := startRecording(e, map[string]any{"fps": 20, "width": 64, "height": 64})
	if err != nil {
		t.Fatal(err)
	}
	if started.(map[string]any)["state"] != recorder.StateRecording {
		t.Fatalf("start result = %+v", started)
	}
	if _, err := startRecording(e, nil); !errors.Is(err, ErrRecordingFailed) {
		t.Fatalf("second start should fail with ErrRecordingFailed, got %v", err)
	}
	feedFrames(e, 12)
	result, err := stopRecording(e, map[string]any{"wait_ms": 60000})
	if err != nil {
		t.Fatal(err)
	}
	r := result.(recorder.Result)
	if r.State != recorder.StateReady {
		t.Fatalf("state = %s reason = %s warning = %s", r.State, r.Reason, r.Warning)
	}
	if r.Frames != 12 {
		t.Fatalf("frames = %d", r.Frames)
	}
	if r.Path == "" {
		t.Fatal("no output path")
	}
	if info, err := os.Stat(r.Path); err != nil || info.Size() == 0 {
		t.Fatalf("output file: %v", err)
	}
	if r.Width != 64 || r.Height != 64 {
		t.Fatalf("size = %dx%d", r.Width, r.Height)
	}
	// stop 之后还能读到同一份结果
	again, err := stopRecording(e, map[string]any{"wait_ms": 1000})
	if err != nil {
		t.Fatal(err)
	}
	if again.(recorder.Result).State != recorder.StateReady {
		t.Fatalf("second stop = %+v", again)
	}
}

func TestRecordingParamValidation(t *testing.T) {
	resetRecorders(t)
	e := testEntry("p_bad")
	for _, params := range []map[string]any{
		{"fps": 0.5},
		{"fps": 120},
		{"quality": 0},
		{"output_path": "relative/out.mp4"},
		{"encoder": "vp9"},
		{"max_duration_ms": 10},
	} {
		if _, err := startRecording(e, params); err == nil {
			t.Fatalf("params %v should be rejected", params)
		} else if !errors.Is(err, ErrInvalidParam) {
			t.Fatalf("params %v: %v", params, err)
		}
	}
	status, err := recordingStatus(testEntry("p_none"))
	if err != nil {
		t.Fatal(err)
	}
	if status.(map[string]any)["state"] != "idle" {
		t.Fatalf("status = %+v", status)
	}
	if _, err := stopRecording(testEntry("p_none2"), nil); !errors.Is(err, ErrRecordingFailed) {
		t.Fatalf("stop without recording: %v", err)
	}
}

func TestRecordScriptRunsStepsAndKeepsStepsInResult(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	resetRecorders(t)
	e := testEntry("p_script")
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 6; i++ {
			feedFrames(e, 1)
			time.Sleep(40 * time.Millisecond)
		}
	}()
	result, err := actRecordScript(context.Background(), e, map[string]any{
		"fps": 20,
		"steps": []any{
			map[string]any{"action": "wait", "params": map[string]any{"wait_ms": 120}},
			map[string]any{"action": "no_such_action", "params": map[string]any{}},
			map[string]any{"action": "wait", "params": map[string]any{"duration_ms": 50}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	r := result.(recorder.Result)
	if r.State != recorder.StateReady {
		t.Fatalf("state = %s reason = %s warning = %s", r.State, r.Reason, r.Warning)
	}
	if len(r.Steps) != 2 {
		t.Fatalf("steps = %+v", r.Steps)
	}
	if !r.Steps[0].OK {
		t.Fatalf("first step failed: %+v", r.Steps[0])
	}
	if r.Steps[1].OK || !strings.Contains(r.Steps[1].Error, "unknown action") {
		t.Fatalf("second step should record the unknown action error: %+v", r.Steps[1])
	}
	// 第三步步被前一步的失败中止
	if r.Frames == 0 {
		t.Fatal("no frames captured")
	}
}

func TestRecordRejectsEmptySteps(t *testing.T) {
	resetRecorders(t)
	e := testEntry("p_empty")
	if _, err := actRecordScript(context.Background(), e, map[string]any{}); !errors.Is(err, ErrInvalidParam) {
		t.Fatalf("empty steps: %v", err)
	}
}

func TestPageCloseFinalizesRecording(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	resetRecorders(t)
	e := testEntry("p_close")
	if _, err := startRecording(e, map[string]any{"fps": 15}); err != nil {
		t.Fatal(err)
	}
	feedFrames(e, 5)
	recorders.onPageClosed(e)
	rec := recorders.current(e.ID)
	result, ok := rec.session.Wait(30 * time.Second)
	if !ok || result.State != recorder.StateReady {
		t.Fatalf("result = %+v", result)
	}
	if !result.Interrupted {
		t.Fatal("page close must mark the recording interrupted")
	}
	if result.Path == "" {
		t.Fatal("no output after page close")
	}
}

func TestJanitorSkipsPagesBeingRecorded(t *testing.T) {
	resetRecorders(t)
	cfg := DefaultConfig()
	cfg.ChromeIdleTimeoutSeconds = 1
	cfg.ChromeMaxLifetimeSeconds = 0
	pm := NewPageManager(cfg, nil)
	e := testEntry("p_idle")
	e.LastUsedAt = time.Now().Add(-time.Hour)
	pm.entries[e.ID] = e
	if _, err := startRecording(e, nil); err != nil {
		t.Fatal(err)
	}
	pm.janitorScan()
	if _, ok := pm.entries[e.ID]; !ok {
		t.Fatal("janitor closed a page that is being recorded")
	}
	recorders.onPageClosed(e)
	rec := recorders.current(e.ID)
	_, _ = rec.session.Wait(10 * time.Second)
	pm.entries[e.ID].LastUsedAt = time.Now().Add(-time.Hour)
	pm.janitorScan()
	if _, ok := pm.entries[e.ID]; ok {
		t.Fatal("janitor should close the page once recording finished")
	}
}

func TestRecordActionBudget(t *testing.T) {
	base := 60 * time.Second
	budget := recordActionBudget(map[string]any{
		"steps": []any{
			map[string]any{"action": "wait", "params": map[string]any{"duration_ms": 2000}},
			map[string]any{"action": "click", "params": map[string]any{"selector": "#a"}},
			map[string]any{"action": "wait_for", "params": map[string]any{"timeout_ms": 8000}},
		},
	}, base)
	// 120s + (2s+10s) + 60s + (8s+10s) = 210s；普通点击也要拿到完整 action 预算
	if budget != 210*time.Second {
		t.Fatalf("budget = %s", budget)
	}
	capped := recordActionBudget(map[string]any{"max_duration_ms": 5000}, base)
	if capped != 65*time.Second {
		t.Fatalf("capped budget = %s", capped)
	}
}

func TestRecordStepContextInheritsRecordCancellation(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	child, childCancel := stepContext(parent, "click", nil)
	defer childCancel()
	cancel()
	if !errors.Is(child.Err(), context.Canceled) {
		t.Fatalf("step context must inherit record cancellation: %v", child.Err())
	}
}

func TestParseRecordStep(t *testing.T) {
	action, params, err := parseRecordStep(map[string]any{"action": "wait", "wait_ms": 800})
	if err != nil || action != "wait" {
		t.Fatalf("action = %s err = %v", action, err)
	}
	if params["duration_ms"] != 800 {
		t.Fatalf("params = %+v", params)
	}
	action, params, err = parseRecordStep(map[string]any{"action": "input_text", "selector": "#q", "text": "hello"})
	if err != nil || params["selector"] != "#q" || params["text"] != "hello" {
		t.Fatalf("shorthand params = %+v err = %v", params, err)
	}
	if _, _, err := parseRecordStep("not-an-object"); !errors.Is(err, ErrInvalidParam) {
		t.Fatalf("invalid step: %v", err)
	}
}
