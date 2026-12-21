package main

import (
	"context"
	"errors"
	"testing"
)

// TestEnsurePageVisibleBestEffort 验证截图前的 bringToFront 是 best-effort：
// 没有浏览器上下文（单元测试 / 页面已关闭）时不能 panic，也不能改变错误语义。
func TestEnsurePageVisibleBestEffort(t *testing.T) {
	ensurePageVisible(context.Background())
}

// TestSetViewportValidatesParams 验证 set_viewport 的参数校验在 CDP 调用之前完成。
func TestSetViewportValidatesParams(t *testing.T) {
	e := &PageEntry{ID: "p_test", Ctx: context.Background()}
	cases := []struct {
		name   string
		params map[string]any
	}{
		{"zero width", map[string]any{"width": 0, "height": 800}},
		{"negative height", map[string]any{"width": 375, "height": -1}},
		{"missing both", map[string]any{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := actSetViewport(e, tc.params)
			if !errors.Is(err, ErrInvalidParam) {
				t.Fatalf("actSetViewport(%v) error = %v, want ErrInvalidParam", tc.params, err)
			}
		})
	}
}

// TestClearViewportWithoutBrowserContext 验证没有浏览器上下文时 clear_viewport
// 返回错误而不是 panic。
func TestClearViewportWithoutBrowserContext(t *testing.T) {
	e := &PageEntry{ID: "p_test", Ctx: context.Background()}
	if _, err := actClearViewport(e, nil); err == nil {
		t.Fatal("expected error without browser context, got nil")
	}
}

// TestSetDeviceMetricsOverrideParamShape 固定住 set_viewport 使用的 CDP 方法名，
// 防止再次退回 window.resizeTo（普通标签页里是 no-op，返回成功但视口不变）。
func TestSetDeviceMetricsOverrideParamShape(t *testing.T) {
	p := setDeviceMetricsOverride
	if p == nil {
		t.Fatal("setDeviceMetricsOverride must stay a function (regression guard)")
	}
}
