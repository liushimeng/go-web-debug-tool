package main

import (
	"bytes"
	"context"
	"os"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

// TestScreenshotRealChromeE2E 是真实浏览器的端到端回归用例，覆盖 2026-12-21
// 修复的两个问题：
//
//  1. headless 下后创建的 tab 是 hidden，不产合成帧，viewport-only 截图会挂住
//     几十秒（captureBeyondViewport 的整页截图不受影响）；
//  2. set_viewport 退化成 window.resizeTo()（普通标签页 no-op），调用方以为
//     视口已经改好，实际纹丝不动。
//
// 默认跳过：GWDT_SCREENSHOT_E2E=1 且本机有 Chrome 时运行。
func TestScreenshotRealChromeE2E(t *testing.T) {
	if os.Getenv("GWDT_SCREENSHOT_E2E") == "" {
		t.Skip("set GWDT_SCREENSHOT_E2E=1 to run the real-Chrome screenshot test")
	}
	execOpts := append(chromedp.DefaultExecAllocatorOptions[:],
		chromedp.Flag("headless", true), chromedp.Flag("no-sandbox", true), chromedp.WindowSize(1280, 900))
	allocCtx, allocCancel := chromedp.NewExecAllocator(context.Background(), execOpts...)
	defer allocCancel()

	// 场景：先有一个「锚点」tab（等价于共享浏览器的锚点 tab），再开页面 tab。
	anchorCtx, anchorCancel := chromedp.NewContext(allocCtx)
	defer anchorCancel()
	if err := chromedp.Run(anchorCtx, chromedp.Navigate(anchorInternalURL)); err != nil {
		t.Fatalf("open anchor tab: %v", err)
	}
	pageCtx, pageCancel := chromedp.NewContext(anchorCtx)
	defer pageCancel()
	if err := chromedp.Run(pageCtx, chromedp.Navigate(recordingE2EPage())); err != nil {
		t.Fatalf("open page tab: %v", err)
	}
	time.Sleep(1200 * time.Millisecond)

	var visibility string
	if err := chromedp.Run(pageCtx, chromedp.Evaluate(`document.visibilityState`, &visibility)); err != nil {
		t.Fatalf("read visibilityState: %v", err)
	}
	if visibility != "hidden" {
		t.Skipf("page tab is %q; this environment does not reproduce the hidden-tab case", visibility)
	}

	// 修复前：这条 viewport 截图会挂住 30~150s，直到下一个截图请求到达。
	// 修复后：captureScreenshotRaw 先 bringToFront，几百毫秒返回。
	e := &PageEntry{ID: "e2e", Ctx: pageCtx}
	start := time.Now()
	capture, err := captureScreenshotRaw(e, map[string]any{"full_page": false, "format": "png"})
	if err != nil {
		t.Fatalf("captureScreenshotRaw: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 8*time.Second {
		t.Fatalf("viewport screenshot took %s; ensurePageVisible is not working", elapsed)
	}
	if !bytes.HasPrefix(capture.Bytes, pngMagic) {
		t.Fatalf("captured bytes are not PNG (format=%s)", capture.Format)
	}

	// set_viewport 必须真的改变 innerWidth；clear_viewport 必须恢复。
	innerWidth := func() int {
		var w int
		if err := chromedp.Run(pageCtx, chromedp.Evaluate(`window.innerWidth`, &w)); err != nil {
			t.Fatalf("read innerWidth: %v", err)
		}
		return w
	}
	before := innerWidth()
	if _, err := actSetViewport(e, map[string]any{"width": 375, "height": 812, "device_scale_factor": 2}); err != nil {
		t.Fatalf("actSetViewport: %v", err)
	}
	if got := innerWidth(); got != 375 {
		t.Fatalf("after set_viewport innerWidth = %d, want 375", got)
	}
	if _, err := actClearViewport(e, nil); err != nil {
		t.Fatalf("actClearViewport: %v", err)
	}
	// 清除是异步生效的（渲染进程要重新布局），给最多 3s。
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && innerWidth() == 375 {
		time.Sleep(100 * time.Millisecond)
	}
	if got := innerWidth(); got == 375 {
		t.Fatalf("after clear_viewport innerWidth is still 375 (was %d before)", before)
	}
}

// TestDialogRealChromeE2E 验证页面里的 alert/confirm 不再把工具卡死：
// 修复前未处理的对话框会阻塞渲染进程主线程，该 tab 上每条后续命令都要等 60s 超时。
// 默认跳过：GWDT_DIALOG_E2E=1 且本机有 Chrome 时运行。
func TestDialogRealChromeE2E(t *testing.T) {
	if os.Getenv("GWDT_DIALOG_E2E") == "" {
		t.Skip("set GWDT_DIALOG_E2E=1 to run the real-Chrome dialog test")
	}
	cfg := DefaultConfig()
	cfg.ChromeHeadless = true
	cfg.KillStaleChromeOnStartup = false
	cfg.ChromeIdleTimeoutSeconds = 0
	cfg.ChromeMaxLifetimeSeconds = 0
	logger := NewLogger("error", "")
	pm := NewPageManager(cfg, logger)
	defer pm.Shutdown()

	id, _, _, err := pm.New(NewPageParams{URL: "data:text/html,<title>dialog-e2e</title><p>ok</p>", Headless: true})
	if err != nil {
		t.Fatalf("open page: %v", err)
	}
	e, err := pm.Get(id)
	if err != nil {
		t.Fatalf("get page: %v", err)
	}

	start := time.Now()
	var alertOut any
	if err := runCDP(e.Ctx, chromedp.Evaluate(`alert("hello from e2e")`, &alertOut)); err != nil {
		t.Fatalf("evaluate alert: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("alert blocked the page for %s; dialog handling is not working", elapsed)
	}

	var confirmed bool
	if err := chromedp.Run(e.Ctx, chromedp.ActionFunc(func(c context.Context) error {
		return chromedp.Evaluate(`confirm("delete?")`, &confirmed).Do(c)
	})); err != nil {
		t.Fatalf("evaluate confirm: %v", err)
	}
	if confirmed {
		t.Fatal("confirm() should be auto-dismissed (false), not accepted")
	}

	// 对话框处理完之后页面仍然可用。
	var title string
	if err := runCDP(e.Ctx, chromedp.Title(&title)); err != nil {
		t.Fatalf("page unusable after dialogs: %v", err)
	}
	out, err := inspectDialog(e)
	if err != nil {
		t.Fatalf("inspectDialog: %v", err)
	}
	m, ok := out.(map[string]any)
	if !ok || m["count"] == 0 {
		t.Fatalf("inspectDialog = %#v, want at least one recorded dialog", out)
	}
}
