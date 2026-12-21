package main

import (
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"

	"github.com/liusm191/GoWebDebugTool/recorder"
)

// recordingE2EPage 是一个自包含的演示页：输入框、按钮、滚动区与持续动画。
// 不访问任何真实网站（data URL）。
func recordingE2EPage() string {
	html := `<!doctype html><html><head><meta charset="utf-8"><title>record-e2e</title>
<style>
body{margin:0;background:#12263a;color:#fff;font:24px sans-serif}
#q{margin:24px;padding:12px;font-size:28px;width:70%}
#go{margin:24px;padding:12px 30px;font-size:28px;background:#2f7be0;color:#fff;border:0;border-radius:8px}
#out{margin:24px;font-size:30px;color:#ffd54a;min-height:60px}
#ball{position:absolute;left:20px;top:220px;width:70px;height:70px;border-radius:50%;background:#ff5b6a;animation:slide 2s linear infinite alternate}
@keyframes slide{from{transform:translateX(0)}to{transform:translateX(420px)}}
#space{height:900px}
</style></head><body>
<input id="q" placeholder="type here"><br>
<button id="go" onclick="document.getElementById('out').textContent='clicked: '+document.getElementById('q').value">Go</button>
<div id="out"></div><div id="ball"></div><div id="space"></div>
<script>window.scrollTo(0,0);</script>
</body></html>`
	return "data:text/html;charset=utf-8," + url.PathEscape(html)
}

// TestRecordingRealChrome 是 CDP 录制的真实浏览器端到端用例。
// 默认跳过：GWDT_RECORD_E2E=1 且本机有 Chrome + ffmpeg 时才运行。
func TestRecordingRealChrome(t *testing.T) {
	if os.Getenv("GWDT_RECORD_E2E") == "" {
		t.Skip("set GWDT_RECORD_E2E=1 to run the real-Chrome recording test")
	}
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	resetRecorders(t)
	// 单元测试助手把 CDP 换成了桩；真实浏览器用例必须恢复真实执行
	recordRunCDP = runCDP
	cfg := DefaultConfig()
	cfg.ChromeHeadless = true
	cfg.MaxPages = 2
	cfg.KillStaleChromeOnStartup = false
	cfg.RecordingDir = t.TempDir()
	recorders.dir = cfg.RecordingDir
	logger := NewLogger("warn", filepath.Join(t.TempDir(), "gwdt.log"))
	defer logger.Close()
	pm := NewPageManager(cfg, logger)
	pm.StartJanitor()
	defer pm.Shutdown()

	id, _, _, err := pm.New(NewPageParams{URL: recordingE2EPage(), Headless: true})
	if err != nil {
		t.Fatalf("open page: %v", err)
	}
	entry, err := pm.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(cfg.RecordingDir, "real-chrome.mp4")
	if custom := os.Getenv("GWDT_RECORD_OUT"); custom != "" {
		out = custom
	}
	if _, err := startRecording(entry, map[string]any{
		"fps": 20, "width": 640, "height": 360, "output_path": out,
	}); err != nil {
		t.Fatalf("start recording: %v", err)
	}
	for _, step := range []struct {
		action string
		params map[string]any
	}{
		{"input_text", map[string]any{"selector": "#q", "text": "hello 录制"}},
		{"click", map[string]any{"selector": "#go"}},
		{"scroll", map[string]any{"delta_y": 200.0}},
		// 真实 CDP 路径的条件轮询：本地页不是挑战页，challenge 应立即成立（0.8.3 补齐的 wait_for）
		{"wait_for", map[string]any{"selector": "#out", "challenge": true, "timeout_ms": 5000}},
		{"wait", map[string]any{"duration_ms": 1200.0}},
	} {
		if _, err := DispatchActionWithCtx(entry.Ctx, entry, step.action, step.params); err != nil {
			t.Fatalf("action %s: %v", step.action, err)
		}
	}
	raw, err := stopRecording(entry, map[string]any{"wait_ms": 60000})
	if err != nil {
		t.Fatalf("stop recording: %v", err)
	}
	result := raw.(recorderResult)
	if result.State != "ready" {
		t.Fatalf("state = %s reason = %s warning = %s", result.State, result.Reason, result.Warning)
	}
	if result.Frames < 10 {
		t.Fatalf("only %d frames captured", result.Frames)
	}
	if result.CapturedFPS < 2 {
		t.Fatalf("captured_fps = %.2f", result.CapturedFPS)
	}
	if result.Width != 640 || result.Height != 360 {
		t.Fatalf("size = %dx%d", result.Width, result.Height)
	}
	// 页面交互确实发生了（不是只录了个空页面）
	var text string
	if err := chromedp.Run(entry.Ctx, chromedp.Evaluate(`document.getElementById('out').textContent`, &text)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "hello 录制") {
		t.Fatalf("page did not react to input+click: %q", text)
	}
	probeVideoForTest(t, out, 640, 360)
	assertVideoNotBlack(t, out)
}

// probeVideoForTest 用 ffprobe 校验编码/尺寸/时长，并做一次完整解码。
func probeVideoForTest(t *testing.T, path string, width, height int) {
	t.Helper()
	out, err := exec.Command("ffprobe", "-v", "error", "-select_streams", "v:0",
		"-show_entries", "stream=codec_name,width,height", "-of", "csv=p=0", path).Output()
	if err != nil {
		t.Fatalf("ffprobe: %v", err)
	}
	line := strings.TrimSpace(string(out))
	if !strings.HasPrefix(line, "h264,") {
		t.Fatalf("not h264: %s", line)
	}
	if !strings.Contains(line, fmt.Sprintf("%d,%d", width, height)) {
		t.Fatalf("unexpected stream: %s", line)
	}
	decoded, err := exec.Command("ffmpeg", "-v", "error", "-i", path, "-f", "null", "-").CombinedOutput()
	if err != nil {
		t.Fatalf("full decode failed: %v %s", err, decoded)
	}
}

// assertVideoNotBlack 抽一帧验证画面不是全黑（录制事故的常见形态）。
func assertVideoNotBlack(t *testing.T, path string) {
	t.Helper()
	png := filepath.Join(t.TempDir(), "frame.png")
	if out, err := exec.Command("ffmpeg", "-y", "-v", "error", "-i", path,
		"-vf", "select=eq(n\\,5)", "-frames:v", "1", png).CombinedOutput(); err != nil {
		t.Fatalf("extract frame: %v %s", err, out)
	}
	file, err := os.Open(png)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	img, _, err := image.Decode(file)
	if err != nil {
		t.Fatal(err)
	}
	bounds := img.Bounds()
	total := 0
	sum := 0.0
	for y := bounds.Min.Y; y < bounds.Max.Y; y += 4 {
		for x := bounds.Min.X; x < bounds.Max.X; x += 4 {
			r, g, b, _ := img.At(x, y).RGBA()
			sum += float64(r+g+b) / 3 / 257
			total++
		}
	}
	mean := sum / float64(total)
	if mean < 5 {
		t.Fatalf("frame is essentially black (mean luma %.2f)", mean)
	}
}

// recorderResult 与 recorder.Result 同形；测试里用别名避免再 import 一次包路径。
type recorderResult = recorder.Result
