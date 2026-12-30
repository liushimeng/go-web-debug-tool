package bridge

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"net/http/httptest"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/liusm191/GoWebDebugTool/recorder"
)

// recordingTestJPEG 生成一张 64x64 的 JPEG（base64），模拟扩展回传的帧。
func recordingTestJPEG(t *testing.T, shade uint8) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 64, 64))
	for y := 0; y < 64; y++ {
		for x := 0; x < 64; x++ {
			img.SetRGBA(x, y, color.RGBA{R: shade, G: 90, B: 160, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 80}); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func recordingServer(t *testing.T) (*Server, *httptestServerAlias) {
	t.Helper()
	s, ts := testHTTPServer(t)
	s.recordings.dir = t.TempDir()
	return s, ts
}

// httptestServerAlias 避免在测试里重复写 httptest.Server 的完整类型。
type httptestServerAlias = httptest.Server

func controlEnvelope(t *testing.T, ts *httptestServerAlias, token, action string, params map[string]any) Envelope {
	t.Helper()
	return requestEnvelope(t, ts, "/v1/pages/control", token, map[string]any{
		"page_id": "ext_7", "action": action, "params": params,
	}, "")
}

// answerCommands 模拟扩展：按动作回复，并在 start/stop 之间回传帧与光标事件。
func answerCommands(t *testing.T, conn *websocket.Conn, jpegData string, stop chan struct{}) {
	t.Helper()
	go func() {
		for {
			select {
			case <-stop:
				return
			default:
			}
			var command Command
			if err := conn.ReadJSON(&command); err != nil {
				return
			}
			if command.Type != "command" || command.ID == "" {
				continue
			}
			switch command.Action {
			case "start_recording":
				recordingID, _ := command.Params["recording_id"].(string)
				if recordingID == "" {
					t.Error("start_recording did not carry recording_id")
				}
				for i := 0; i < 6; i++ {
					_ = conn.WriteJSON(FrameMessage{
						Type: "frame", RecordingID: recordingID, Seq: i + 1, T: int64(i * 66), Data: jpegData,
					})
				}
				_ = conn.WriteJSON(CursorMessage{Type: "cursor", RecordingID: recordingID, Kind: "move", X: 10, Y: 12})
				_ = conn.WriteJSON(CursorMessage{Type: "cursor", RecordingID: recordingID, Kind: "ripple", X: 10, Y: 12})
				_ = conn.WriteJSON(CommandResult{Type: "result", ID: command.ID, OK: true,
					Data: map[string]any{"recording_id": recordingID, "source": "synthetic", "degraded": false}})
			case "stop_recording":
				_ = conn.WriteJSON(CommandResult{Type: "result", ID: command.ID, OK: true,
					Data: map[string]any{"frames": 6}})
			default:
				_ = conn.WriteJSON(CommandResult{Type: "result", ID: command.ID, OK: true,
					Data: map[string]any{"ok": true}})
			}
		}
	}()
}

func TestPluginRecordingStartStop(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	s, ts := recordingServer(t)
	conn := dialExtension(t, s, ts, s.cfg.AuthToken)
	stop := make(chan struct{})
	defer close(stop)
	answerCommands(t, conn, recordingTestJPEG(t, 30), stop)

	envelope := controlEnvelope(t, ts, s.cfg.AuthToken, "start_recording", map[string]any{"fps": 20, "source": "synthetic"})
	if envelope.Code != CodeOK {
		t.Fatalf("start: %#v", envelope)
	}
	data := envelope.Data.(map[string]any)
	if data["recording_id"] == "" || data["state"] != string(recorder.StateRecording) {
		t.Fatalf("start data = %#v", data)
	}
	envelope = controlEnvelope(t, ts, s.cfg.AuthToken, "start_recording", nil)
	if envelope.Code != CodeRecordingFailed {
		t.Fatalf("second start should fail: %#v", envelope)
	}
	envelope = controlEnvelope(t, ts, s.cfg.AuthToken, "stop_recording", map[string]any{"wait_ms": 60000})
	if envelope.Code != CodeOK {
		t.Fatalf("stop: %#v", envelope)
	}
	raw, _ := json.Marshal(envelope.Data)
	var result recorder.Result
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}
	if result.State != recorder.StateReady {
		t.Fatalf("state = %s reason = %s warning = %s", result.State, result.Reason, result.Warning)
	}
	if result.Frames != 6 {
		t.Fatalf("frames = %d", result.Frames)
	}
	if result.Path == "" {
		t.Fatal("no output path")
	}
	if info, err := os.Stat(result.Path); err != nil || info.Size() == 0 {
		t.Fatalf("output: %v", err)
	}
	envelope = controlEnvelope(t, ts, s.cfg.AuthToken, "recording_status", nil)
	if envelope.Code != CodeOK {
		t.Fatalf("status: %#v", envelope)
	}
}

func TestPluginRecordScriptSteps(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	s, ts := recordingServer(t)
	conn := dialExtension(t, s, ts, s.cfg.AuthToken)
	stop := make(chan struct{})
	defer close(stop)
	answerCommands(t, conn, recordingTestJPEG(t, 60), stop)

	envelope := controlEnvelope(t, ts, s.cfg.AuthToken, "record", map[string]any{
		"fps": 20, "source": "synthetic",
		"steps": []any{
			map[string]any{"action": "wait", "params": map[string]any{"duration_ms": 60}},
			map[string]any{"action": "click", "params": map[string]any{"selector": "#go"}},
		},
		"wait_ms": 60000,
	})
	if envelope.Code != CodeOK {
		t.Fatalf("record: %#v", envelope)
	}
	raw, _ := json.Marshal(envelope.Data)
	var result recorder.Result
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}
	if result.State != recorder.StateReady {
		t.Fatalf("state = %s reason = %s", result.State, result.Reason)
	}
	if len(result.Steps) != 2 {
		t.Fatalf("steps = %+v", result.Steps)
	}
	for _, step := range result.Steps {
		if !step.OK {
			t.Fatalf("step failed: %+v", step)
		}
	}
}

func TestPluginRecordingDisconnectFinalizes(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	s, ts := recordingServer(t)
	conn := dialExtension(t, s, ts, s.cfg.AuthToken)
	stop := make(chan struct{})
	defer close(stop)
	answerCommands(t, conn, recordingTestJPEG(t, 90), stop)
	if envelope := controlEnvelope(t, ts, s.cfg.AuthToken, "start_recording", map[string]any{"source": "synthetic"}); envelope.Code != CodeOK {
		t.Fatalf("start: %#v", envelope)
	}
	rec := s.recordings.active("ext_7")
	_ = conn.Close()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		result, ok := rec.session.Wait(500 * time.Millisecond)
		if ok {
			if result.State != recorder.StateReady {
				t.Fatalf("state = %s reason = %s", result.State, result.Reason)
			}
			if !result.Interrupted {
				t.Fatal("disconnect must mark the recording interrupted")
			}
			if result.Path == "" {
				t.Fatal("no output after disconnect")
			}
			return
		}
	}
	t.Fatal("recording was not finalized after the extension disconnected")
}

func TestPluginRecordingParamsAndStatus(t *testing.T) {
	s, ts := recordingServer(t)
	for _, params := range []map[string]any{
		{"fps": 0},
		{"fps": 120},
		{"output_path": "relative.mp4"},
		{"encoder": "vp9"},
		{"source": "screen"},
	} {
		envelope := controlEnvelope(t, ts, s.cfg.AuthToken, "start_recording", params)
		if envelope.Code == CodeOK {
			t.Fatalf("params %v should fail", params)
		}
	}
	envelope := controlEnvelope(t, ts, s.cfg.AuthToken, "recording_status", nil)
	if envelope.Code != CodeOK || envelope.Data.(map[string]any)["state"] != "idle" {
		t.Fatalf("idle status = %#v", envelope)
	}
	envelope = controlEnvelope(t, ts, s.cfg.AuthToken, "stop_recording", nil)
	if envelope.Code != CodeRecordingFailed {
		t.Fatalf("stop without recording = %#v", envelope)
	}
}

func TestParsePluginStep(t *testing.T) {
	action, params, err := parsePluginStep(map[string]any{"action": "wait", "duration_ms": 500})
	if err != nil || action != "wait" || params["wait_ms"] != 500 {
		t.Fatalf("action = %s params = %+v err = %v", action, params, err)
	}
	if _, _, err := parsePluginStep(map[string]any{}); err == nil {
		t.Fatal("empty step should fail")
	}
	if _, _, err := parsePluginStep("x"); err == nil {
		t.Fatal("non-object step should fail")
	}
}

func TestPluginRecordingOptions(t *testing.T) {
	m := newRecordingManager(t.TempDir())
	opts, err := m.recordingOptions("ext_1", map[string]any{
		"fps": 24, "max_width": 1280, "max_height": 720, "viewport_width": 1280, "viewport_height": 720,
		"source": "tab_capture", "cursor": false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if opts.FPS != 24 || opts.Width != 1280 || opts.Height != 720 || opts.Cursor {
		t.Fatalf("opts = %+v", opts)
	}
	if opts.ViewportWidth != 1280 || opts.ViewportHeight != 720 {
		t.Fatalf("viewport = %v %v", opts.ViewportWidth, opts.ViewportHeight)
	}
	if opts.Source != "tab_capture" {
		t.Fatalf("source = %s", opts.Source)
	}
	if _, err := m.recordingOptions("ext_1", map[string]any{"max_duration_ms": 10}); err == nil {
		t.Fatal("max_duration_ms below the floor must fail")
	}
}

func TestPluginRecordingCursor(t *testing.T) {
	s, _ := recordingServer(t)
	session, err := recorder.Start(recorder.Options{Dir: s.recordings.dir, Cursor: true, ViewportWidth: 100, ViewportHeight: 100})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Stop(true)
	rec := &bridgeRecording{session: session, pageID: "ext_9"}
	s.recordings.mu.Lock()
	s.recordings.byID[session.ID()] = rec
	s.recordings.mu.Unlock()
	s.recordings.handleCursor(CursorMessage{RecordingID: session.ID(), Kind: "move", X: 40, Y: 50})
	s.recordings.handleCursor(CursorMessage{RecordingID: session.ID(), Kind: "ripple", X: 40, Y: 50})
	s.recordings.handleFrame(FrameMessage{RecordingID: session.ID(), Data: recordingTestJPEG(t, 20)})
	deadline := time.Now().Add(2 * time.Second)
	for session.Status().Frames == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if session.Status().Frames != 1 {
		t.Fatalf("frames = %d", session.Status().Frames)
	}
	// 未知 recording_id 不应 panic
	s.recordings.handleFrame(FrameMessage{RecordingID: "rec_nope", Data: recordingTestJPEG(t, 20)})
	s.recordings.handleEnd(RecordingEndMessage{RecordingID: session.ID(), Reason: "tab_closed"})
	if !session.Status().Interrupted {
		t.Fatal("recording_end should mark interrupted")
	}
}

// 0.9.0：record 的 wait_challenge_ms 在第一步前自动等挑战页过去（只等待，不绕过）。
func TestPluginRecordWaitsForChallenge(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	s, ts := recordingServer(t)
	conn := dialExtension(t, s, ts, s.cfg.AuthToken)
	stop := make(chan struct{})
	defer close(stop)
	answerCommands(t, conn, recordingTestJPEG(t, 40), stop)

	envelope := controlEnvelope(t, ts, s.cfg.AuthToken, "record", map[string]any{
		"fps": 20, "source": "synthetic", "wait_challenge_ms": 80,
		"steps":   []any{map[string]any{"action": "wait", "params": map[string]any{"duration_ms": 60}}},
		"wait_ms": 60000,
	})
	if envelope.Code != CodeOK {
		t.Fatalf("record: %#v", envelope)
	}
	raw, _ := json.Marshal(envelope.Data)
	var result recorder.Result
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Steps) != 2 {
		t.Fatalf("steps = %+v", result.Steps)
	}
	if result.Steps[0].Action != "wait_challenge" || !result.Steps[0].OK {
		t.Fatalf("challenge wait must be the first step: %+v", result.Steps)
	}
}

// 0.9.0：旧扩展收到录制增强参数必须在桥接被 2105 拒绝，不能静默忽略。
func TestPluginRecordRejectsAntiBotParamsOnOldExtension(t *testing.T) {
	s, ts := recordingServer(t)
	conn := dialExtensionVersion(t, s, ts, s.cfg.AuthToken, "0.8.3")
	defer conn.Close()
	stop := make(chan struct{})
	defer close(stop)
	answerCommands(t, conn, recordingTestJPEG(t, 20), stop)

	envelope := controlEnvelope(t, ts, s.cfg.AuthToken, "start_recording", map[string]any{
		"source": "synthetic", "activate_tab": true,
	})
	if envelope.Code != CodeExtensionVersionMismatch {
		t.Fatalf("expected 2105, got %#v", envelope)
	}
}
