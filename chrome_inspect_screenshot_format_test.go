package main

import (
	"bytes"
	"encoding/base64"
	"testing"
)

// pngMagic / jpegMagic 是两种图片编码的文件头，用于校验实际字节格式。
var (
	pngMagic  = []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A}
	jpegMagic = []byte{0xFF, 0xD8, 0xFF}
)

// TestDetectImageFormat 验证格式识别以真实字节为准，而不是请求参数。
//
// 背景：chromedp.FullScreenshot 在 quality != 100 时输出的是 JPEG，
// 而调用方请求的是 png。若直接回显请求格式，POST 接口会声明 png 却返回
// JPEG 字节，GET /Screenshot 更会配上错误的 Content-Type；
// 在 nosniff 下浏览器会直接拒绝渲染。
func TestDetectImageFormat(t *testing.T) {
	cases := []struct {
		name     string
		data     []byte
		fallback string
		want     string
	}{
		{"png bytes win over requested jpeg", pngMagic, "jpeg", "png"},
		{"jpeg bytes win over requested png", jpegMagic, "png", "jpeg"},
		{"unknown bytes fall back", []byte{0x00, 0x01, 0x02}, "png", "png"},
		{"empty payload falls back", nil, "jpeg", "jpeg"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := detectImageFormat(tc.data, tc.fallback); got != tc.want {
				t.Errorf("detectImageFormat = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestScreenshotContentTypeMatchesBytes 验证 Content-Type 与真实字节一致。
func TestScreenshotContentTypeMatchesBytes(t *testing.T) {
	png := &ScreenshotCapture{Bytes: append(pngMagic, 0x00), Format: "png"}
	if got := png.ContentType(); got != "image/png" {
		t.Errorf("png ContentType = %q, want image/png", got)
	}
	jpeg := &ScreenshotCapture{Bytes: append(jpegMagic, 0x00), Format: "jpeg"}
	if got := jpeg.ContentType(); got != "image/jpeg" {
		t.Errorf("jpeg ContentType = %q, want image/jpeg", got)
	}
	// 元素截图始终是 PNG，与格式无关。
	el := &ScreenshotCapture{Bytes: append(pngMagic, 0x00), Format: "jpeg", Selector: "#x"}
	if got := el.ContentType(); got != "image/png" {
		t.Errorf("selector ContentType = %q, want image/png", got)
	}
}

// TestDetectImageFormatMatchesBase64Payload 验证 base64 载荷解码后
// 仍能被识别为同一格式，避免接口声明与实际图片不符。
func TestDetectImageFormatMatchesBase64Payload(t *testing.T) {
	raw := append(jpegMagic, 0x01, 0x02)
	encoded := base64.StdEncoding.EncodeToString(raw)
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatalf("decode base64: %v", err)
	}
	if got := detectImageFormat(decoded, "png"); got != "jpeg" {
		t.Errorf("detectImageFormat(decoded) = %q, want jpeg", got)
	}
	if !bytes.HasPrefix(decoded, jpegMagic) {
		t.Errorf("decoded payload should keep the jpeg magic bytes")
	}
}
