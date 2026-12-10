package recorder

import (
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"path/filepath"
)

// writeAVI 在没有 ffmpeg 时兜底：把 JPEG 帧封装成 MJPEG AVI（纯 Go RIFF，零依赖）。
// 播放器覆盖 VLC / QuickTime / ffplay；网页 <video> 不支持 MJPEG-AVI，
// 结果里会明确提示安装 ffmpeg 后转 H.264。
func writeAVI(path, dir string, metas []frameMeta, durations []int64, fps, width, height int) error {
	if len(metas) == 0 {
		return fmt.Errorf("no frames to write")
	}
	if fps <= 0 {
		fps = 15
	}
	totalMS := int64(0)
	for _, d := range durations {
		totalMS += d
	}
	totalFrames := int(math.Ceil(float64(totalMS) * float64(fps) / 1000))
	if totalFrames < 1 {
		totalFrames = 1
	}

	// 先按恒定帧率重采样：每个输出帧取时间轴上最近的一帧（静态画面自然延续）。
	type entry struct {
		data   []byte
		length int
	}
	entries := make([]entry, 0, totalFrames)
	maxFrame := 0
	source := 0
	for i := 0; i < totalFrames; i++ {
		at := int64(i) * 1000 / int64(fps)
		for source+1 < len(metas) && metas[source+1].TMS <= at {
			source++
		}
		data, err := os.ReadFile(filepath.Join(dir, metas[source].File))
		if err != nil {
			return fmt.Errorf("read frame %s: %w", metas[source].File, err)
		}
		entries = append(entries, entry{data: data, length: len(data)})
		if len(data) > maxFrame {
			maxFrame = len(data)
		}
	}

	file, err := os.Create(path)
	if err != nil {
		return err
	}
	defer file.Close()

	write := func(parts ...any) error {
		for _, part := range parts {
			switch v := part.(type) {
			case string:
				if _, err := file.WriteString(v); err != nil {
					return err
				}
			case []byte:
				if _, err := file.Write(v); err != nil {
					return err
				}
			case uint32:
				if err := binary.Write(file, binary.LittleEndian, v); err != nil {
					return err
				}
			case uint16:
				if err := binary.Write(file, binary.LittleEndian, v); err != nil {
					return err
				}
			case int16:
				if err := binary.Write(file, binary.LittleEndian, v); err != nil {
					return err
				}
			case int32:
				if err := binary.Write(file, binary.LittleEndian, v); err != nil {
					return err
				}
			}
		}
		return nil
	}

	microPerFrame := uint32(1000000 / fps)
	if err := write("RIFF", uint32(0), "AVI "); err != nil {
		return err
	}
	hdrlStart, _ := file.Seek(0, 1)
	if err := write("LIST", uint32(0), "hdrl"); err != nil {
		return err
	}
	if err := write("avih", uint32(56),
		microPerFrame, uint32(maxFrame*fps), uint32(0), uint32(0x10),
		uint32(totalFrames), uint32(0), uint32(1), uint32(maxFrame),
		uint32(width), uint32(height),
		uint32(0), uint32(0), uint32(0), uint32(0)); err != nil {
		return err
	}
	strlStart, _ := file.Seek(0, 1)
	if err := write("LIST", uint32(0), "strl"); err != nil {
		return err
	}
	if err := write("strh", uint32(56),
		"vids", "MJPG", uint32(0), uint16(0), uint16(0), uint32(0),
		uint32(1), uint32(fps), uint32(0), uint32(totalFrames), uint32(maxFrame),
		uint32(10000), uint32(0),
		int16(0), int16(0), int16(width), int16(height)); err != nil {
		return err
	}
	if err := write("strf", uint32(40), uint32(40), int32(width), int32(height),
		uint16(1), uint16(24), "MJPG", uint32(maxFrame),
		int32(0), int32(0), uint32(0), uint32(0)); err != nil {
		return err
	}
	if err := patchSize(file, strlStart); err != nil {
		return err
	}
	if err := patchSize(file, hdrlStart); err != nil {
		return err
	}

	moviStart, _ := file.Seek(0, 1)
	if err := write("LIST", uint32(0), "movi"); err != nil {
		return err
	}
	type indexEntry struct{ offset, size uint32 }
	index := make([]indexEntry, 0, len(entries))
	for _, e := range entries {
		pos, _ := file.Seek(0, 1)
		index = append(index, indexEntry{offset: uint32(pos - moviStart), size: uint32(e.length)})
		if err := write("00dc", uint32(e.length), e.data); err != nil {
			return err
		}
		if e.length%2 == 1 {
			if err := write([]byte{0}); err != nil {
				return err
			}
		}
	}
	if err := patchSize(file, moviStart); err != nil {
		return err
	}

	if err := write("idx1", uint32(len(index)*16)); err != nil {
		return err
	}
	for i, e := range index {
		if err := write("00dc", uint32(0x10), e.offset, e.size); err != nil {
			return fmt.Errorf("write index %d: %w", i, err)
		}
	}
	riffEnd, _ := file.Seek(0, 1)
	if _, err := file.Seek(4, 0); err != nil {
		return err
	}
	if err := binary.Write(file, binary.LittleEndian, uint32(riffEnd-8)); err != nil {
		return err
	}
	return nil
}

// patchSize 回填 RIFF/LIST 的长度字段（tag + size 之后的字节数）。
func patchSize(file *os.File, listStart int64) error {
	end, err := file.Seek(0, 1)
	if err != nil {
		return err
	}
	if _, err := file.Seek(listStart+4, 0); err != nil {
		return err
	}
	if err := binary.Write(file, binary.LittleEndian, uint32(end-listStart-8)); err != nil {
		return err
	}
	_, err = file.Seek(end, 0)
	return err
}
