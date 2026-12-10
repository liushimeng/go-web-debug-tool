package recorder

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/draw"
	"image/jpeg"
	_ "image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// frameMeta 是一帧在录制时间轴上的位置。
type frameMeta struct {
	Index  int    `json:"index"`
	File   string `json:"file"`
	TMS    int64  `json:"t_ms"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

// writeLoop 把帧落盘并记录时间轴；叠加层也在这里合成。
func (s *Session) writeLoop() {
	defer close(s.writerDone)
	dir := s.frameDir()
	if err := ensureDir(dir); err != nil {
		s.fail(err)
		return
	}
	var metas []frameMeta
	for item := range s.framesCh {
		data := item.data
		width, height, format, err := imageInfo(data)
		if err != nil {
			s.mu.Lock()
			s.dropped++
			s.mu.Unlock()
			continue
		}
		if s.overlay.active(item.at) || format != "jpeg" {
			decoded, err := reencodeWithOverlay(s, data, item.at)
			if err == nil {
				data = decoded
				width, height, _, _ = imageInfo(data)
			}
		}
		index := len(metas)
		name := fmt.Sprintf("frame_%08d.jpg", index)
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			s.fail(fmt.Errorf("write frame: %w", err))
			return
		}
		metas = append(metas, frameMeta{
			Index: index, File: name, TMS: item.at.Sub(s.started).Milliseconds(), Width: width, Height: height,
		})
		s.mu.Lock()
		s.frames++
		s.lastFrame = item.at
		s.mu.Unlock()
	}
	s.mu.Lock()
	s.metas = metas
	s.mu.Unlock()
}

// reencodeWithOverlay 解码 → 画叠层 → 重新编码为 JPEG。
// 非 JPEG 输入也走这里统一成 JPEG（ffmpeg 的 image2 按扩展名选解码器）。
func reencodeWithOverlay(s *Session, data []byte, at time.Time) ([]byte, error) {
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	rgba := image.NewRGBA(img.Bounds())
	draw.Draw(rgba, rgba.Bounds(), img, img.Bounds().Min, draw.Src)
	s.overlay.draw(rgba, at)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, rgba, &jpeg.Options{Quality: 90}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func imageInfo(data []byte) (int, int, string, error) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return 0, 0, "", err
	}
	return cfg.Width, cfg.Height, format, nil
}

func (s *Session) fail(err error) {
	s.mu.Lock()
	s.state = StateFailed
	s.reason = joinReason(s.reason, err.Error())
	s.result = Result{
		RecordingID: s.id, State: StateFailed, Source: s.opts.Source, Degraded: s.opts.Degraded,
		Reason: s.reason, Warning: err.Error(), FfmpegMissing: s.ffmpegMissing,
	}
	s.mu.Unlock()
	// writeLoop 已经返回时 Stop 还未被调用（例如目录不可写）：自己收尾，避免会话永远卡在 recording。
	s.Stop(false)
}

// finalize 停止采集后的合成：写时间轴 → 编码 → 原子落盘。
func (s *Session) finalize(discard bool) {
	defer close(s.finished)
	<-s.writerDone
	s.mu.Lock()
	if s.state == StateFailed {
		// fail() 已写好结果，仅补齐公共字段
		r := s.result
		r.RecordingID = s.id
		r.Frames = s.frames
		r.Dropped = s.dropped
		r.FPS = s.opts.FPS
		r.Source = s.opts.Source
		r.Degraded = s.opts.Degraded
		r.AutoStopped = s.autoStopped
		r.Interrupted = s.interrupted
		s.result = r
		s.mu.Unlock()
		return
	}
	s.state = StateEncoding
	metas := s.metas
	steps := s.result.Steps
	s.mu.Unlock()

	if discard {
		_ = os.RemoveAll(s.frameDir())
		s.mu.Lock()
		s.reason = joinReason(s.reason, "discarded")
		s.mu.Unlock()
		s.finish(Result{Warning: "recording discarded by caller; no video written"})
		return
	}
	if len(metas) == 0 {
		s.finishError(fmt.Errorf("no frames captured"), "")
		return
	}
	if err := s.encode(metas); err != nil {
		s.finishError(err, "")
		return
	}
	result := s.resultSnapshot()
	result.Steps = steps
	result.Path = s.encodedPath
	if !s.opts.KeepFrames {
		_ = os.RemoveAll(s.frameDir())
	}
	s.finish(result)
}

// finish 写出成功/降级成功结果。
func (s *Session) finish(r Result) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r.RecordingID = s.id
	r.State = StateReady
	r.Frames = s.frames
	r.Dropped = s.dropped
	r.FPS = s.opts.FPS
	r.Source = s.opts.Source
	r.Degraded = s.opts.Degraded
	r.Reason = s.reason
	r.AutoStopped = s.autoStopped
	r.Interrupted = s.interrupted
	r.Steps = s.result.Steps
	if r.DurationMS == 0 && len(s.metas) > 0 {
		r.DurationMS = s.metas[len(s.metas)-1].TMS
	}
	if r.CapturedFPS == 0 && r.DurationMS > 0 {
		r.CapturedFPS = float64(s.frames) / (float64(r.DurationMS) / 1000)
	}
	s.result = r
}

func (s *Session) finishError(err error, warning string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state = StateFailed
	s.reason = joinReason(s.reason, err.Error())
	s.result = Result{
		RecordingID: s.id, State: StateFailed, Frames: s.frames, Dropped: s.dropped,
		FPS: s.opts.FPS, Source: s.opts.Source, Degraded: s.opts.Degraded, Reason: s.reason,
		AutoStopped: s.autoStopped, Interrupted: s.interrupted, FfmpegMissing: s.ffmpegMissing,
		Warning: firstNonEmpty(warning, err.Error()), Steps: s.result.Steps,
	}
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// encode 用 ffmpeg 把帧序列编码为 MP4；没有 ffmpeg 时退化为 AVI/MJPEG。
func (s *Session) encode(metas []frameMeta) error {
	outPath := s.outputPath()
	if err := ensureDir(filepath.Dir(outPath)); err != nil {
		return err
	}
	width, height := s.outputSize(metas)
	durations := s.durations(metas)
	totalMS := int64(0)
	for _, d := range durations {
		totalMS += d
	}
	s.mu.Lock()
	s.result.DurationMS = totalMS
	s.result.Width = width
	s.result.Height = height
	s.result.Frames = s.frames
	s.result.Dropped = s.dropped
	s.mu.Unlock()

	ffmpeg := s.opts.FfmpegPath
	if ffmpeg == "" {
		path, err := exec.LookPath("ffmpeg")
		if err == nil {
			ffmpeg = path
		}
	}
	if ffmpeg == "" {
		aviPath := strings.TrimSuffix(outPath, ".mp4") + ".avi"
		if err := writeAVI(aviPath, s.frameDir(), metas, durations, s.opts.FPS, width, height); err != nil {
			return fmt.Errorf("ffmpeg is not installed and the AVI fallback failed: %w", err)
		}
		info, _ := os.Stat(aviPath)
		s.encodedPath = aviPath
		s.mu.Lock()
		s.result.Encoder = "mjpeg-avi"
		s.result.FfmpegMissing = true
		if info != nil {
			s.result.SizeBytes = info.Size()
		}
		s.result.Warning = "ffmpeg was not found on PATH: an MJPEG AVI was written instead of H.264 MP4. " +
			"Install ffmpeg (brew install ffmpeg / apt install ffmpeg) and re-encode with: " +
			s.ffmpegCommand(outPath, width, height) + " (frames kept in " + s.frameDir() + ")"
		s.opts.KeepFrames = true
		s.mu.Unlock()
		return nil
	}

	encoded, err := s.runFfmpeg(ffmpeg, outPath, width, height, durations)
	if err != nil {
		return err
	}
	s.encodedPath = encoded
	s.mu.Lock()
	s.result.Path = encoded
	s.result.Encoder = s.opts.Encoder
	s.mu.Unlock()
	return nil
}

// durations 计算每帧的展示时长：相邻帧时间差；末帧补到停止时刻（静态页面要占满真实时间）。
func (s *Session) durations(metas []frameMeta) []int64 {
	minimum := int64(1000 / s.opts.FPS)
	if minimum < 1 {
		minimum = 1
	}
	out := make([]int64, len(metas))
	for i := range metas {
		var d int64
		if i+1 < len(metas) {
			d = metas[i+1].TMS - metas[i].TMS
		} else {
			d = s.stopAt.Sub(s.started).Milliseconds() - metas[i].TMS
			if d < minimum {
				d = minimum
			}
		}
		if d < 1 {
			d = 1
		}
		out[i] = d
	}
	return out
}

func (s *Session) outputSize(metas []frameMeta) (int, int) {
	width, height := s.opts.Width, s.opts.Height
	if width == 0 {
		width = metas[0].Width
	}
	if height == 0 {
		height = metas[0].Height
	}
	// H.264 yuv420p 需要偶数尺寸
	if width%2 == 1 {
		width++
	}
	if height%2 == 1 {
		height++
	}
	if width < 2 {
		width = 2
	}
	if height < 2 {
		height = 2
	}
	return width, height
}

func (s *Session) concatScript(durations []int64) string {
	var b strings.Builder
	b.WriteString("ffconcat version 1.0\n")
	for i, meta := range s.metas {
		fmt.Fprintf(&b, "file '%s'\n", filepath.Join(s.frameDir(), meta.File))
		fmt.Fprintf(&b, "duration %.6f\n", float64(durations[i])/1000)
	}
	// concat demuxer 需要把最后一帧再列一次，末帧时长才会被完整保留
	last := s.metas[len(s.metas)-1]
	fmt.Fprintf(&b, "file '%s'\n", filepath.Join(s.frameDir(), last.File))
	return b.String()
}

func (s *Session) ffmpegCommand(outPath string, width, height int) string {
	return fmt.Sprintf("ffmpeg -y -f concat -safe 0 -i %s %s -r %d %s -pix_fmt yuv420p -movflags +faststart %s",
		filepath.Join(s.frameDir(), "frames.concat"), s.filterGraph(width, height), s.opts.FPS,
		encoderArgs(s.opts), outPath)
}

func (s *Session) filterGraph(width, height int) string {
	return fmt.Sprintf("-vf fps=%d,scale=%d:%d:force_original_aspect_ratio=decrease,"+
		"pad=%d:%d:(ow-iw)/2:(oh-ih)/2:color=black,setsar=1,format=yuv420p",
		s.opts.FPS, width, height, width, height)
}

// encoderArgs 与 html-video packages/adapter-hyperframes/src/render.ts 的 videoEncodingArgs 对齐。
func encoderArgs(opts Options) string {
	threads := strconv.Itoa(opts.Threads)
	if opts.Encoder == "h264_videotoolbox" {
		return fmt.Sprintf("-c:v h264_videotoolbox -q:v %d -threads %s -filter_threads %s",
			opts.VideoQuality, threads, threads)
	}
	return fmt.Sprintf("-c:v libx264 -preset medium -crf %d -threads %s -filter_threads %s",
		opts.CRF, threads, threads)
}

func (s *Session) runFfmpeg(ffmpeg, outPath string, width, height int, durations []int64) (string, error) {
	concatPath := filepath.Join(s.frameDir(), "frames.concat")
	if err := os.WriteFile(concatPath, []byte(s.concatScript(durations)), 0o644); err != nil {
		return "", err
	}
	manifest, _ := json.MarshalIndent(s.metas, "", "  ")
	_ = os.WriteFile(filepath.Join(s.frameDir(), "frames.json"), manifest, 0o644)
	tmpOut := filepath.Join(filepath.Dir(outPath), fmt.Sprintf(".%s.tmp.mp4", s.id))
	encoders := []string{s.opts.Encoder}
	if s.opts.Encoder != "libx264" {
		encoders = append(encoders, "libx264")
	}
	var lastErr error
	for _, encoder := range encoders {
		opts := s.opts
		opts.Encoder = encoder
		args := []string{
			"-y", "-f", "concat", "-safe", "0", "-i", concatPath,
			"-vf", fmt.Sprintf("fps=%d,scale=%d:%d:force_original_aspect_ratio=decrease,"+
				"pad=%d:%d:(ow-iw)/2:(oh-ih)/2:color=black,setsar=1,format=yuv420p",
				s.opts.FPS, width, height, width, height),
			"-r", strconv.Itoa(s.opts.FPS),
		}
		args = append(args, strings.Fields(encoderArgs(opts))...)
		args = append(args, "-pix_fmt", "yuv420p", "-movflags", "+faststart", tmpOut)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		cmd := exec.CommandContext(ctx, ffmpeg, args...)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		err := cmd.Run()
		cancel()
		if err == nil {
			if renameErr := os.Rename(tmpOut, outPath); renameErr != nil {
				return "", renameErr
			}
			info, statErr := os.Stat(outPath)
			s.mu.Lock()
			if statErr == nil {
				s.result.SizeBytes = info.Size()
			}
			s.result.Encoder = encoder
			s.mu.Unlock()
			return outPath, nil
		}
		_ = os.Remove(tmpOut)
		lastErr = fmt.Errorf("ffmpeg (%s) failed: %v: %s", encoder, err, tail(stderr.String(), 1200))
	}
	return "", lastErr
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}
