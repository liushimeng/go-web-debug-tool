package recorder

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

// testFrame 生成一帧「底色 + 移动色块 + 帧号点阵」的 JPEG，保证相邻帧像素不同。
func testFrame(t *testing.T, index, width, height int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.SetRGBA(x, y, color.RGBA{R: uint8(20 + index*3), G: 40, B: 70, A: 255})
		}
	}
	box := image.Rect(index*4%(width-40), 20, index*4%(width-40)+40, 60)
	for y := box.Min.Y; y < box.Max.Y; y++ {
		for x := box.Min.X; x < box.Max.X; x++ {
			img.SetRGBA(x, y, color.RGBA{R: 240, G: 180, B: 30, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func ffmpegPath(t *testing.T) string {
	t.Helper()
	path, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg is not installed; skipping encode assertion")
	}
	return path
}

type probeResult struct {
	Streams []struct {
		CodecName string `json:"codec_name"`
		Width     int    `json:"width"`
		Height    int    `json:"height"`
		NBFrames  string `json:"nb_frames"`
	} `json:"streams"`
	Format struct {
		Duration string `json:"duration"`
	} `json:"format"`
}

func probe(t *testing.T, path string) probeResult {
	t.Helper()
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe is not installed")
	}
	out, err := exec.Command(ffprobe, "-v", "error", "-show_entries",
		"stream=codec_name,width,height,nb_frames:format=duration", "-of", "json", path).Output()
	if err != nil {
		t.Fatalf("ffprobe %s: %v", path, err)
	}
	var result probeResult
	if err := json.Unmarshal(out, &result); err != nil {
		t.Fatalf("parse ffprobe output: %v", err)
	}
	return result
}

func TestSessionEncodesH264MP4(t *testing.T) {
	ffmpegPath(t)
	dir := t.TempDir()
	session, err := Start(Options{
		FPS: 20, Width: 320, Height: 240, Cursor: true, Dir: dir, Name: "p_test",
		Source: "cdp_screencast", ViewportWidth: 320, ViewportHeight: 240,
	})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	for i := 0; i < 20; i++ {
		session.AddFrame(testFrame(t, i, 320, 240), start.Add(time.Duration(i*50)*time.Millisecond))
	}
	session.CursorMove(100, 100, 100*time.Millisecond)
	session.ClickRipple(120, 120)
	session.Stop(false)
	result, ok := session.Wait(60 * time.Second)
	if !ok {
		t.Fatal("encode did not finish in time")
	}
	if result.State != StateReady {
		t.Fatalf("state = %s, reason = %s, warning = %s", result.State, result.Reason, result.Warning)
	}
	if result.Frames != 20 || result.Dropped != 0 {
		t.Fatalf("frames = %d dropped = %d", result.Frames, result.Dropped)
	}
	if result.Encoder != "libx264" {
		t.Fatalf("encoder = %s", result.Encoder)
	}
	info, err := os.Stat(result.Path)
	if err != nil || info.Size() == 0 {
		t.Fatalf("output missing: %v", err)
	}
	probe := probe(t, result.Path)
	if len(probe.Streams) != 1 || probe.Streams[0].CodecName != "h264" {
		t.Fatalf("streams = %+v", probe.Streams)
	}
	if probe.Streams[0].Width != 320 || probe.Streams[0].Height != 240 {
		t.Fatalf("resolution = %dx%d", probe.Streams[0].Width, probe.Streams[0].Height)
	}
	// 20 帧 × 50ms = 1s（末帧至少再补一个帧周期）
	if result.DurationMS < 950 || result.DurationMS > 1400 {
		t.Fatalf("duration_ms = %d", result.DurationMS)
	}
	out, err := exec.Command(ffmpegPath(t), "-v", "error", "-i", result.Path, "-f", "null", "-").CombinedOutput()
	if err != nil {
		t.Fatalf("decode failed: %v %s", err, out)
	}
	if _, err := os.Stat(session.frameDir()); !os.IsNotExist(err) {
		t.Fatalf("frame dir should be cleaned up, stat err = %v", err)
	}
}

func TestStaticTailIsHeldUntilStop(t *testing.T) {
	ffmpegPath(t)
	session, err := Start(Options{FPS: 10, Width: 160, Height: 120, Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	// 前两张紧挨着，第三张在 2 秒之后：中间 1.9 秒的静止必须被保留下来
	for i, offset := range []int{0, 100, 2000} {
		session.AddFrame(testFrame(t, i, 160, 120), start.Add(time.Duration(offset)*time.Millisecond))
	}
	// 末帧之后再静止 250ms 才停止，验证末帧补齐到停止时刻
	time.Sleep(250 * time.Millisecond)
	session.Stop(false)
	result, ok := session.Wait(60 * time.Second)
	if !ok || result.State != StateReady {
		t.Fatalf("result = %+v", result)
	}
	probe := probe(t, result.Path)
	if probe.Format.Duration == "" {
		t.Fatal("no duration reported")
	}
	seconds, err := strconv.ParseFloat(probe.Format.Duration, 64)
	if err != nil {
		t.Fatal(err)
	}
	if seconds < 1.8 || seconds > 3.5 {
		t.Fatalf("static tail not held: duration = %s", probe.Format.Duration)
	}
}

func TestZeroFramesFails(t *testing.T) {
	session, err := Start(Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	session.Stop(false)
	result, ok := session.Wait(5 * time.Second)
	if !ok || result.State != StateFailed {
		t.Fatalf("result = %+v", result)
	}
	if !strings.Contains(result.Warning, "no frames") {
		t.Fatalf("warning = %s", result.Warning)
	}
}

func TestDiscardRemovesFrames(t *testing.T) {
	session, err := Start(Options{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	session.AddFrame(testFrame(t, 0, 64, 64), time.Now())
	session.Stop(true)
	result, ok := session.Wait(5 * time.Second)
	if !ok || result.State != StateReady {
		t.Fatalf("result = %+v", result)
	}
	if result.Path != "" {
		t.Fatalf("discarded recording produced %s", result.Path)
	}
	if _, err := os.Stat(session.frameDir()); !os.IsNotExist(err) {
		t.Fatalf("frame dir not removed: %v", err)
	}
}

func TestAVIFallbackWhenFfmpegMissing(t *testing.T) {
	// 用空 PATH 模拟没有 ffmpeg 的环境
	t.Setenv("PATH", t.TempDir())
	dir := t.TempDir()
	session, err := Start(Options{FPS: 10, Width: 160, Height: 120, Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	for i := 0; i < 12; i++ {
		session.AddFrame(testFrame(t, i, 160, 120), start.Add(time.Duration(i*100)*time.Millisecond))
	}
	session.Stop(false)
	result, ok := session.Wait(20 * time.Second)
	if !ok || result.State != StateReady {
		t.Fatalf("result = %+v", result)
	}
	if !result.FfmpegMissing || result.Encoder != "mjpeg-avi" {
		t.Fatalf("expected avi fallback: %+v", result)
	}
	if !strings.HasSuffix(result.Path, ".avi") {
		t.Fatalf("path = %s", result.Path)
	}
	data, err := os.ReadFile(result.Path)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) < 12 || string(data[0:4]) != "RIFF" || string(data[8:12]) != "AVI " {
		t.Fatalf("not a RIFF AVI: % x", data[:16])
	}
	if !strings.Contains(string(data), "MJPG") {
		t.Fatal("AVI does not declare MJPG")
	}
}

func TestOutputSizeIsEven(t *testing.T) {
	session, err := Start(Options{Width: 321, Height: 241, Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	w, h := session.outputSize([]frameMeta{{Width: 100, Height: 100}})
	if w != 322 || h != 242 {
		t.Fatalf("size = %dx%d", w, h)
	}
	session.Stop(true)
	_, _ = session.Wait(2 * time.Second)
}

func TestOverlayDrawsCursorAndRipple(t *testing.T) {
	o := newOverlay(true, 200, 200)
	o.moveTo(50, 60, time.Millisecond)
	time.Sleep(3 * time.Millisecond)
	o.ripple(50, 60)
	img := image.NewRGBA(image.Rect(0, 0, 200, 200))
	for y := 0; y < 200; y++ {
		for x := 0; x < 200; x++ {
			img.SetRGBA(x, y, color.RGBA{A: 255})
		}
	}
	if !o.active(time.Now()) {
		t.Fatal("overlay should be active")
	}
	o.draw(img, time.Now())
	// 光标主体是白色
	white := 0
	warm := 0
	for y := 0; y < 200; y++ {
		for x := 0; x < 200; x++ {
			c := img.RGBAAt(x, y)
			if c.R > 240 && c.G > 240 && c.B > 240 {
				white++
			}
			if c.R > 200 && c.G > 140 && c.B < 120 && (c.R+c.G+c.B) > 0 {
				warm++
			}
		}
	}
	if white == 0 {
		t.Fatal("cursor was not drawn")
	}
	if warm == 0 {
		t.Fatal("ripple was not drawn")
	}
}

func TestOverlayDisabledSkipsWork(t *testing.T) {
	o := newOverlay(false, 0, 0)
	o.moveTo(10, 10, time.Millisecond)
	if o.active(time.Now()) {
		t.Fatal("disabled overlay must stay inactive")
	}
}

func TestStepsAndStatus(t *testing.T) {
	session, err := Start(Options{Dir: t.TempDir(), Source: "synthetic", Degraded: true})
	if err != nil {
		t.Fatal(err)
	}
	session.SetSteps([]StepResult{{Action: "click", OK: true, MS: 120}, {Action: "wait", OK: false, Error: "boom"}})
	session.MarkInterrupted("extension disconnected")
	session.AddFrame(testFrame(t, 0, 64, 64), time.Now())
	status := session.Status()
	if status.State != StateRecording || !status.Interrupted || !status.Degraded {
		t.Fatalf("status = %+v", status)
	}
	if status.Source != "synthetic" {
		t.Fatalf("source = %s", status.Source)
	}
	session.Stop(false)
	result, _ := session.Wait(30 * time.Second)
	if len(result.Steps) != 2 || result.Steps[1].Error != "boom" {
		t.Fatalf("steps = %+v", result.Steps)
	}
	if !result.Interrupted {
		t.Fatal("interrupted flag lost")
	}
}
