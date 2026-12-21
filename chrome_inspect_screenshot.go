package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

// ScreenshotCapture is the raw result of one CDP screenshot.
//
// It exists so that the POST API (info=screenshot, which returns base64) and
// the browser-facing GET /Screenshot endpoint (which returns raw image bytes)
// share exactly one capture implementation.
type ScreenshotCapture struct {
	// Bytes holds the encoded PNG or JPEG image.
	Bytes []byte
	// Format is the requested image format ("png" or "jpeg").
	Format string
	// FullPage reports whether the capture covers the whole document.
	FullPage bool
	// Selector is the optional element selector used for the capture.
	Selector string
}

// ContentType returns the HTTP content type of the captured image.
// Element captures are always encoded as PNG by chromedp.
func (c *ScreenshotCapture) ContentType() string {
	if c.Format == "jpeg" && c.Selector == "" {
		return "image/jpeg"
	}
	return "image/png"
}

// inspectScreenshot 支持 png / jpeg、quality、format、full_page、selector、clip。
// 新增 save_path 参数:非空时直接把截图字节写到该路径(自动创建父目录),
// 响应里不再回传 image_base64,只返回 saved_path + byte_size。
// Agent 自动化测试中反复抓 5~10 张大尺寸截图的场景,base64 字符串动辄
// 数 MB 进出 HTTP 响应,既拖慢速度又占内存;落盘后 caller 直接通过
// 文件路径引用即可。save_path 与 image_base64 二选一,显式指定 save_path 时
// 优先落盘。
func inspectScreenshot(e *PageEntry, p map[string]any) (any, error) {
	capture, err := captureScreenshotRaw(e, p)
	if err != nil {
		return nil, err
	}

	out := map[string]any{
		"format":    capture.Format,
		"byte_size": len(capture.Bytes),
		"full_page": capture.FullPage,
		"selector":  capture.Selector,
	}

	savePath, _ := pStr(p, "save_path")
	if savePath != "" {
		// 落盘模式:避免大 base64 字符串来回传递。
		// 强制绝对路径校验已在 captureScreenshotRaw 内完成,此处直接落盘。
		// 自动创建父目录(常见场景:sub-agent 临时目录 /tmp/auto_screenshots/20260831_xxx/)
		dir := filepath.Dir(savePath)
		if dir != "" {
			if mkErr := os.MkdirAll(dir, 0o755); mkErr != nil && !errors.Is(mkErr, os.ErrExist) {
				return nil, fmt.Errorf("%w: save_path mkdir %s: %v", ErrActionFailed, dir, mkErr)
			}
		}
		if writeErr := os.WriteFile(savePath, capture.Bytes, 0o644); writeErr != nil {
			return nil, fmt.Errorf("%w: save_path write %s: %v", ErrActionFailed, savePath, writeErr)
		}
		out["saved_path"] = savePath
		// 显式标记 image_base64 为空串,避免 caller 误以为缺失字段=存在大图
		out["image_base64"] = ""
		return out, nil
	}

	out["image_base64"] = base64.StdEncoding.EncodeToString(capture.Bytes)
	return out, nil
}

// captureScreenshotRaw 执行一次 CDP 截图并返回原始字节。
//
// 参数与 inspectScreenshot 完全一致:
//   - format: png / jpeg(默认 png)
//   - quality: JPEG 质量 1-100(默认 90)
//   - full_page: 是否超出视口捕获整页(默认 true)
//   - selector: 指定元素截图(优先级高于 full_page)
//   - save_path: 仅做绝对路径校验;落盘由 inspectScreenshot 负责,
//     浏览器直开接口不会写文件,因此不会触发该分支。
//
// save_path 的绝对路径校验前置:相对路径 / 不存在的父目录无法在调用前判
// 断,但绝对路径校验可在 CDP 调用前完成,避免浪费一次截图再失败。
// 父目录是否可写留到落盘阶段一并处理(mkdir -p + WriteFile)。
func captureScreenshotRaw(e *PageEntry, p map[string]any) (*ScreenshotCapture, error) {
	format := "png"
	if v, ok := pStr(p, "format"); ok && v != "" {
		format = strings.ToLower(v)
	}
	quality := 90
	if v, ok := pNum(p, "quality"); ok && v > 0 && v <= 100 {
		quality = int(v)
	}
	full := boolParam(p, "full_page", true)
	sel, hasSel := pStr(p, "selector")
	savePath, _ := pStr(p, "save_path")

	if savePath != "" && !filepath.IsAbs(savePath) {
		return nil, fmt.Errorf("%w: save_path must be absolute path, got %q", ErrInvalidParam, savePath)
	}

	// 截图前把 tab 切到前台：hidden tab 不产合成帧，viewport 截图会挂住（详见
	// ensurePageVisible 的注释）。放在 save_path 校验之后，避免无浏览器上下文
	// 的单元测试走到 CDP 调用。
	ensurePageVisible(e.Ctx)

	var buf []byte
	var err error
	switch {
	case hasSel && sel != "":
		err = runCDP(e.Ctx, chromedp.Screenshot(sel, &buf, chromedp.NodeVisible, chromedp.ByQuery))
	case full:
		if format == "jpeg" {
			err = runCDP(e.Ctx, chromedp.ActionFunc(func(ctx context.Context) error {
				var innerErr error
				buf, innerErr = page.CaptureScreenshot().
					WithFormat("jpeg").
					WithQuality(int64(quality)).
					WithCaptureBeyondViewport(true).
					Do(ctx)
				return innerErr
			}))
		} else {
			// chromedp.FullScreenshot 仅在 quality==100 时输出 PNG,其余取值一律
			// 编码为 JPEG。这里显式指定 CDP 格式,避免返回 JPEG 字节却对外声明 PNG
			// (浏览器在 nosniff 下会拒绝渲染)。
			err = runCDP(e.Ctx, chromedp.ActionFunc(func(ctx context.Context) error {
				var innerErr error
				buf, innerErr = page.CaptureScreenshot().
					WithCaptureBeyondViewport(true).
					WithFromSurface(true).
					WithFormat(page.CaptureScreenshotFormatPng).
					Do(ctx)
				return innerErr
			}))
		}
	default:
		if format == "jpeg" {
			err = runCDP(e.Ctx, chromedp.ActionFunc(func(ctx context.Context) error {
				var innerErr error
				buf, innerErr = page.CaptureScreenshot().
					WithFormat("jpeg").
					WithQuality(int64(quality)).
					Do(ctx)
				return innerErr
			}))
		} else {
			err = runCDP(e.Ctx, chromedp.CaptureScreenshot(&buf))
		}
	}
	if err != nil {
		return nil, wrapAction(err)
	}

	return &ScreenshotCapture{
		Bytes:    buf,
		Format:   detectImageFormat(buf, format),
		FullPage: full,
		Selector: sel,
	}, nil
}

// detectImageFormat inspects the magic bytes of an encoded image and reports
// the format that is actually present ("png" or "jpeg").
//
// The declared format is only a fallback: CDP may answer with a different
// encoding than requested (for example chromedp.FullScreenshot encodes JPEG
// unless the quality is exactly 100). Reporting the bytes that really came
// back keeps the HTTP Content-Type and the base64 payload in agreement, which
// matters because the browser endpoints send X-Content-Type-Options: nosniff.
func detectImageFormat(data []byte, fallback string) string {
	switch {
	case len(data) >= 8 && bytes.HasPrefix(data, []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A}):
		return "png"
	case len(data) >= 3 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF:
		return "jpeg"
	}
	return fallback
}
