package main

import (
	"context"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
)

// skipNoChrome 在没有可用 Chrome/Chromium 的环境跳过真实浏览器测试。
func skipNoChrome(t *testing.T) {
	t.Helper()
	for _, name := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser", "chrome", "Google Chrome"} {
		if _, err := exec.LookPath(name); err == nil {
			return
		}
	}
	// macOS 常见安装路径
	for _, p := range []string{
		"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
		"/Applications/Chromium.app/Contents/MacOS/Chromium",
	} {
		if _, err := os.Stat(p); err == nil {
			return
		}
	}
	t.Skip("no Chrome/Chromium binary found; skipping real-browser test")
}

// TestDebugSharedAllocReuse 直接驱动真实 defaultCreateCtx，验证同一 profile
// 下第二次建页复用同一 Chrome（修复前会触发 SingletonLock 2001）。
func TestSharedAllocReuse(t *testing.T) {
	skipNoChrome(t)
	profile := "/tmp/gwdt-debug-profile-" + time.Now().Format("150405")
	defer os.RemoveAll(profile)

	opts := CreatePageOpts{
		Headless:    true,
		NoSandbox:   true, // 沙箱受限环境（容器/CI/macOS 非 GUI 会话）必需
		UserDataDir: profile,
		Width:       1280,
		Height:      800,
		AntiDetect:  true,
		PageTimeout: 30 * time.Second,
	}

	root, rootCancel := context.WithCancel(context.Background())
	defer rootCancel()

	// 第一次建页：启动 Chrome
	ctx1, pageCancel1, allocCancel1, err := defaultCreateCtx(root, opts)
	if err != nil {
		t.Fatalf("first createCtx: %v", err)
	}
	t.Logf("first OK: allocCancel1=%v", allocCancel1 != nil)

	// 第二次建页：应复用同一 Chrome
	ctx2, pageCancel2, allocCancel2, err := defaultCreateCtx(root, opts)
	if err != nil {
		t.Fatalf("second createCtx (reuse): %v", err)
	}
	t.Logf("second OK: allocCancel2=%v", allocCancel2 != nil)

	// 两次返回的 allocCancel 应为同一函数值（hasAllocSibling 依赖）
	if funcPtr(allocCancel1) != funcPtr(allocCancel2) {
		t.Errorf("allocCancel func ptr differ: %x vs %x", funcPtr(allocCancel1), funcPtr(allocCancel2))
	} else {
		t.Logf("allocCancel shared: funcPtr=%x", funcPtr(allocCancel1))
	}

	// 各自独立开一个 tab 并导航
	if err := chromedp.Run(ctx1, chromedp.Navigate("https://example.com")); err != nil {
		t.Errorf("tab1 navigate: %v", err)
	}
	if err := chromedp.Run(ctx2, chromedp.Navigate("https://example.com")); err != nil {
		t.Errorf("tab2 navigate: %v", err)
	}

	pageCancel1()
	pageCancel2()
	allocCancel1() // 关闭共享 Chrome
	time.Sleep(300 * time.Millisecond)

	// 第三次建页：前一个 Chrome 已死，应能重新拉起
	ctx3, pageCancel3, _, err := defaultCreateCtx(root, opts)
	if err != nil {
		t.Fatalf("third createCtx (fresh after close): %v", err)
	}
	if err := chromedp.Run(ctx3, chromedp.Navigate("https://example.com")); err != nil {
		t.Errorf("tab3 navigate: %v", err)
	}
	pageCancel3()
}
