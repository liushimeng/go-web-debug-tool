// Package recorder turns timestamped JPEG/PNG frames into a video file.
//
// 与浏览器接入方式无关：CDP 的 Page.startScreencast 与非 CDP 插件的
// captureVisibleTab / tabCapture 都只是帧来源，统一在这里落盘、加叠层并编码。
// 编码参数与 html-video 的 adapter-hyperframes 保持一致（libx264 medium/crf20
// 或 h264_videotoolbox、yuv420p、+faststart），产物可直接进父仓库出片流水线。
package recorder

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// State 是录制会话的状态机。
type State string

const (
	StateRecording State = "recording"
	StateEncoding  State = "encoding"
	StateReady     State = "ready"
	StateFailed    State = "failed"
)

// Options 描述一次录制。零值即为可用配置（见 normalize）。
type Options struct {
	// FPS 是目标采集与输出帧率；采集端达不到时按实际到达帧率记录 captured_fps。
	FPS int
	// Width/Height 是输出尺寸；为 0 时取首帧尺寸（向偶数取整）。
	Width  int
	Height int
	// Cursor 为 true 时在帧上叠加虚拟光标与点击涟漪（不触碰页面 DOM）。
	Cursor bool
	// ViewportWidth/ViewportHeight 是页面 CSS 视口尺寸，用于把动作的 CSS 坐标
	// 映射到帧像素；为 0 时光标坐标按帧像素解释。
	ViewportWidth  float64
	ViewportHeight float64
	// MaxDurationMS 到达后自动停止（0 = 默认 10 分钟）。
	MaxDurationMS int
	// OutputPath 是输出文件绝对路径；为空时按 Dir + 时间戳 + 页面 id 生成。
	OutputPath string
	// Dir 是默认输出目录（OutputPath 为空时生效）。
	Dir string
	// Name 用于生成默认文件名（通常是 page_id）。
	Name string
	// KeepFrames 为 true 时成功后保留帧目录；失败现场总是保留。
	KeepFrames bool
	// Encoder 为 "" / "libx264" / "h264_videotoolbox"。空 = libx264。
	Encoder string
	// CRF 是 libx264 的质量参数（默认 20，与 html-video 一致）。
	CRF int
	// VideoQuality 是 h264_videotoolbox 的 -q:v（默认 80）。
	VideoQuality int
	// Threads 是 ffmpeg 线程预算（默认 2）。
	Threads int
	// FfmpegPath 覆盖 PATH 探测（测试用）。
	FfmpegPath string
	// Source 记录采集来源（cdp_screencast / tab_capture / visible_tab / synthetic），
	// 只写进结果与元数据。
	Source string
	// Degraded 表示实际使用了降级源（如未授权时退回 visible_tab）。
	Degraded bool
	// Reason 记录降级或中断原因，随结果返回。
	Reason string
}

func (o Options) normalize() Options {
	if o.FPS <= 0 {
		o.FPS = 15
	}
	if o.FPS > 60 {
		o.FPS = 60
	}
	if o.MaxDurationMS <= 0 {
		o.MaxDurationMS = 600000
	}
	if o.MaxDurationMS > 3600000 {
		o.MaxDurationMS = 3600000
	}
	if o.Dir == "" {
		o.Dir = "recordings"
	}
	if o.CRF <= 0 {
		o.CRF = 20
	}
	if o.VideoQuality <= 0 {
		o.VideoQuality = 80
	}
	if o.Threads <= 0 {
		o.Threads = 2
	}
	if o.Encoder == "" {
		o.Encoder = "libx264"
	}
	if o.Source == "" {
		o.Source = "unknown"
	}
	return o
}

// Result 是 stop / status 共用的返回结构（字段名与两种模式的 REST 契约一致）。
type Result struct {
	RecordingID   string       `json:"recording_id"`
	State         State        `json:"state"`
	Path          string       `json:"path,omitempty"`
	DurationMS    int64        `json:"duration_ms"`
	Frames        int          `json:"frames"`
	Dropped       int          `json:"dropped_frames"`
	CapturedFPS   float64      `json:"captured_fps"`
	FPS           int          `json:"fps"`
	Width         int          `json:"width"`
	Height        int          `json:"height"`
	Encoder       string       `json:"encoder,omitempty"`
	SizeBytes     int64        `json:"size_bytes,omitempty"`
	Source        string       `json:"source"`
	Degraded      bool         `json:"degraded"`
	Reason        string       `json:"reason,omitempty"`
	AutoStopped   bool         `json:"auto_stopped"`
	Interrupted   bool         `json:"interrupted"`
	FfmpegMissing bool         `json:"ffmpeg_missing"`
	Warning       string       `json:"warning,omitempty"`
	Steps         []StepResult `json:"steps,omitempty"`
}

// StepResult 记录 record 脚本里每一步的执行结果。
type StepResult struct {
	Action string `json:"action"`
	OK     bool   `json:"ok"`
	MS     int64  `json:"ms"`
	Error  string `json:"error,omitempty"`
}

// frame 是一帧图像与其到达时刻。
type frame struct {
	data []byte
	at   time.Time
}

// Session 是一条在录会话。
type Session struct {
	id      string
	opts    Options
	started time.Time

	overlay *overlay

	framesCh    chan frame
	writerDone  chan struct{}
	metas       []frameMeta
	encodedPath string
	stopAt      time.Time

	// sendMu 串行化「向 framesCh 投递」与「关闭 framesCh」。AddFrame 先在 mu 下检查状态、再放开锁去
	// 发送，Stop 关闭通道时两者可能并发：向已关闭的通道发送会 panic，直接拖垮整个进程
	// （2026-12-21 修复，-race 下 TestRecordScriptRunsStepsAndKeepsStepsInResult 可复现）。
	sendMu        sync.Mutex
	mu            sync.Mutex
	frames        int
	dropped       int
	lastFrame     time.Time
	state         State
	result        Result
	finished      chan struct{}
	stopOnce      sync.Once
	autoStop      *time.Timer
	autoStopped   bool
	interrupted   bool
	reason        string
	ffmpegMissing bool
}

var idCounter struct {
	sync.Mutex
	n int
}

func newID() string {
	idCounter.Lock()
	defer idCounter.Unlock()
	idCounter.n++
	return fmt.Sprintf("rec_%x%04x", time.Now().UnixMilli()&0xffffff, idCounter.n&0xffff)
}

// Start 创建会话并启动落盘 goroutine。调用方负责把帧喂给 AddFrame。
func Start(opts Options) (*Session, error) {
	opts = opts.normalize()
	if opts.Width < 0 || opts.Height < 0 {
		return nil, errors.New("width/height must be positive")
	}
	s := &Session{
		id:      newID(),
		opts:    opts,
		started: time.Now(),
		state:   StateRecording,
		overlay: newOverlay(opts.Cursor, opts.ViewportWidth, opts.ViewportHeight),
	}
	s.framesCh = make(chan frame, 240)
	s.writerDone = make(chan struct{})
	s.finished = make(chan struct{})
	go s.writeLoop()
	s.autoStop = time.AfterFunc(time.Duration(opts.MaxDurationMS)*time.Millisecond, func() {
		s.mu.Lock()
		s.autoStopped = true
		s.reason = joinReason(s.reason, "max_duration_reached")
		s.mu.Unlock()
		s.Stop(false)
	})
	return s, nil
}

// ID 返回会话 id。
func (s *Session) ID() string { return s.id }

// Options 返回规范化后的配置。
func (s *Session) Options() Options { return s.opts }

// AddFrame 投递一帧（JPEG 或 PNG 字节）。非阻塞：队列满时丢帧并计数。
func (s *Session) AddFrame(data []byte, at time.Time) {
	if len(data) == 0 {
		return
	}
	// 状态检查与发送都放在 sendMu 内：Stop 先改状态、再持 sendMu 关闭通道，
	// 所以只要这里看到的是 StateRecording，发送完成之前通道不会被关闭。
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	s.mu.Lock()
	if s.state != StateRecording {
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()
	if at.Before(s.started) {
		at = s.started
	}
	select {
	case s.framesCh <- frame{data: data, at: at}:
	default:
		s.mu.Lock()
		s.dropped++
		s.mu.Unlock()
	}
}

// MarkInterrupted 标记采集中断（页面关闭 / 扩展断连 / 授权失效），已录部分照常产出。
func (s *Session) MarkInterrupted(reason string) {
	s.mu.Lock()
	s.interrupted = true
	s.reason = joinReason(s.reason, reason)
	s.mu.Unlock()
}

// CursorMove 让虚拟光标移动到 CSS 坐标 (x,y)，动画时长 d；调用方可在真实点击前调用并等待。
func (s *Session) CursorMove(x, y float64, d time.Duration) { s.overlay.moveTo(x, y, d) }

// CursorSet 直接设置光标位置（用于逐点上报真实鼠标轨迹）。
func (s *Session) CursorSet(x, y float64) { s.overlay.set(x, y) }

// ClickRipple 在 CSS 坐标 (x,y) 处画一次点击涟漪。
func (s *Session) ClickRipple(x, y float64) { s.overlay.ripple(x, y) }

// Stop 停止采集并开始后台合成；幂等。discard=true 时丢弃素材不产出文件。
func (s *Session) Stop(discard bool) {
	s.stopOnce.Do(func() {
		if s.autoStop != nil {
			s.autoStop.Stop()
		}
		s.mu.Lock()
		if s.state == StateRecording {
			s.state = StateEncoding
		}
		s.stopAt = time.Now()
		s.mu.Unlock()
		s.overlay.close()
		s.sendMu.Lock()
		close(s.framesCh)
		s.sendMu.Unlock()
		go s.finalize(discard)
	})
}

// Wait 最多等 d，返回合成结果；ok=false 表示仍在合成中。
func (s *Session) Wait(d time.Duration) (Result, bool) {
	if d <= 0 {
		d = time.Millisecond
	}
	select {
	case <-s.finished:
		return s.resultSnapshot(), true
	case <-time.After(d):
		return s.Status(), false
	}
}

// Status 返回当前状态快照（进行中也可调用）。
func (s *Session) Status() Result {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.result
	r.RecordingID = s.id
	r.State = s.state
	r.Frames = s.frames
	r.Dropped = s.dropped
	r.FPS = s.opts.FPS
	r.Source = s.opts.Source
	r.Degraded = s.opts.Degraded
	r.Reason = s.reason
	r.AutoStopped = s.autoStopped
	r.Interrupted = s.interrupted
	r.Steps = s.result.Steps
	if s.state == StateRecording {
		r.DurationMS = time.Since(s.started).Milliseconds()
		if s.frames > 1 {
			r.CapturedFPS = float64(s.frames-1) / time.Since(s.started).Seconds()
		}
	}
	return r
}

func (s *Session) resultSnapshot() Result {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.result
}

// SetSteps 记录 record 脚本的逐步结果（随最终 Result 返回）。
func (s *Session) SetSteps(steps []StepResult) {
	s.mu.Lock()
	s.result.Steps = steps
	s.mu.Unlock()
}

func joinReason(old, add string) string {
	if add == "" {
		return old
	}
	if old == "" {
		return add
	}
	if strings.Contains(old, add) {
		return old
	}
	return old + ";" + add
}

// outputPath 计算最终输出路径。
func (s *Session) outputPath() string {
	if s.opts.OutputPath != "" {
		return s.opts.OutputPath
	}
	name := s.opts.Name
	if name == "" {
		name = "page"
	}
	return filepath.Join(s.opts.Dir, fmt.Sprintf("%s_%s.mp4",
		time.Now().UTC().Format("20060102_150405"), sanitizeName(name)))
}

func sanitizeName(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteRune('_')
		}
	}
	return b.String()
}

// frameDir 是本次录制的临时帧目录。
func (s *Session) frameDir() string { return filepath.Join(s.opts.Dir, ".rec-"+s.id) }

func ensureDir(path string) error {
	if path == "" {
		return errors.New("empty output directory")
	}
	if err := os.MkdirAll(path, 0o755); err != nil {
		return fmt.Errorf("create output directory %s: %w", path, err)
	}
	return nil
}

// SetViewport 在录制启动后补设页面 CSS 视口尺寸（插件模式由扩展实测后回报），
// 用于把动作的 CSS 坐标准确映射到帧像素。
func (s *Session) SetViewport(width, height float64) {
	s.overlay.mu.Lock()
	s.overlay.vw = width
	s.overlay.vh = height
	s.overlay.mu.Unlock()
}
