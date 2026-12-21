package main

import (
	"context"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/cdproto/target"
)

// ── 请求方法回填 ──────────────────────────────────────────────────────────

func TestRequestMethodBridge(t *testing.T) {
	e := &PageEntry{console: newRing[ConsoleEvent](4), network: newRing[NetworkEvent](8)}
	e.mu.Lock()
	e.rememberRequestMethod("1.2", "POST")
	e.pushResponse("1.2", "https://a.example/api", e.requestMethod("1.2"), 200, "OK", "application/json", "")
	e.pushResponse("1.3", "https://a.example/other", e.requestMethod("1.3"), 200, "OK", "text/html", "")
	e.mu.Unlock()

	events := e.NetworkSnapshot()
	if len(events) != 2 {
		t.Fatalf("want 2 events, got %d", len(events))
	}
	if events[0].Method != "POST" || events[0].Phase != "response" || events[0].FrameURL != "" {
		t.Fatalf("response event should carry method from request phase: %+v", events[0])
	}
	if events[1].Method != "" {
		t.Fatalf("unknown request id should leave method empty: %+v", events[1])
	}
}

func TestRequestMethodTableIsBounded(t *testing.T) {
	e := &PageEntry{}
	for i := 0; i < reqMethodsMaxEntries+10; i++ {
		e.rememberRequestMethod(string(rune(i)), "GET")
	}
	if len(e.reqMethods) > reqMethodsMaxEntries {
		t.Fatalf("method table not bounded: %d", len(e.reqMethods))
	}
	e.rememberRequestMethod("", "GET")
	e.rememberRequestMethod("x", "")
	if _, ok := e.reqMethods[""]; ok {
		t.Fatal("empty key should be ignored")
	}
	if _, ok := e.reqMethods["x"]; ok {
		t.Fatal("empty method should be ignored")
	}
}

// ── iframe 探针事件写回 ───────────────────────────────────────────────────

func newProbeEntry() *PageEntry {
	return &PageEntry{console: newRing[ConsoleEvent](8), network: newRing[NetworkEvent](8)}
}

func TestFrameProbeEventsRoutedToParent(t *testing.T) {
	pm := NewPageManager(DefaultConfig(), nil)
	parent := newProbeEntry()
	probe := &frameProbe{parent: parent, id: "T1", depth: 1}

	pm.handleFrameProbeEvent(probe, nil, &network.EventRequestWillBeSent{
		RequestID: "9.1",
		Request:   &network.Request{Method: "POST", URL: "https://frame.example/api/list"},
		Type:      network.ResourceTypeXHR,
	})
	// iframe 文档的响应会把探针记录的 frame_url 更新为实际地址
	pm.handleFrameProbeEvent(probe, nil, &network.EventResponseReceived{
		RequestID: "9.0",
		Response:  &network.Response{URL: "https://frame.example/page.html", Status: 200, MimeType: "text/html"},
		Type:      network.ResourceTypeDocument,
	})
	pm.handleFrameProbeEvent(probe, nil, &network.EventResponseReceived{
		RequestID: "9.1",
		Response:  &network.Response{URL: "https://frame.example/api/list", Status: 200, MimeType: "application/json"},
		Type:      network.ResourceTypeXHR,
	})
	// 静态资源不采
	pm.handleFrameProbeEvent(probe, nil, &network.EventResponseReceived{
		RequestID: "9.2",
		Response:  &network.Response{URL: "https://frame.example/logo.png", Status: 200, MimeType: "image/png"},
		Type:      network.ResourceTypeImage,
	})
	// console：只收 error / assert
	pm.handleFrameProbeEvent(probe, nil, &runtime.EventConsoleAPICalled{Type: runtime.APITypeLog, Args: []*runtime.RemoteObject{{Value: []byte(`"noise"`)}}})
	pm.handleFrameProbeEvent(probe, nil, &runtime.EventConsoleAPICalled{Type: runtime.APITypeError, Args: []*runtime.RemoteObject{{Value: []byte(`"boom"`)}}})

	events := parent.NetworkSnapshot()
	if len(events) != 2 {
		t.Fatalf("want 2 response events (document + xhr), got %d", len(events))
	}
	api := events[1]
	if api.URL != "https://frame.example/api/list" {
		t.Fatalf("unexpected event order/urls: %+v", events)
	}
	if api.Method != "POST" {
		t.Fatalf("iframe response should carry method from its request phase: %+v", api)
	}
	if api.FrameURL != "https://frame.example/page.html" {
		t.Fatalf("frame_url should be the iframe document url: %+v", api)
	}
	if events[0].Method != "" {
		t.Fatalf("document response was not preceded by a request event, method should stay empty: %+v", events[0])
	}

	cons := parent.ConsoleSnapshot()
	if len(cons) != 1 || cons[0].Type != "error" || !strings.HasPrefix(cons[0].Text, "[iframe] ") {
		t.Fatalf("only console errors from iframes should be captured: %+v", cons)
	}
}

func TestInspectNetworkExposesMethodAndFrameURL(t *testing.T) {
	e := newProbeEntry()
	e.mu.Lock()
	e.pushResponse("1", "https://frame.example/api", "GET", 200, "OK", "application/json", "https://frame.example/")
	e.pushResponse("2", "https://top.example/api", "GET", 200, "OK", "application/json", "")
	e.mu.Unlock()

	got, err := inspectNetwork(e, map[string]any{"method": "get"})
	if err != nil {
		t.Fatal(err)
	}
	events := got.(map[string]any)["events"].([]map[string]any)
	if len(events) != 2 {
		t.Fatalf("method filter should match both events, got %d", len(events))
	}
	if events[0]["method"] != "GET" {
		t.Fatalf("method missing on response event: %+v", events[0])
	}
	if events[0]["frame_url"] != "https://frame.example/" {
		t.Fatalf("iframe event should carry frame_url: %+v", events[0])
	}
	if _, ok := events[1]["frame_url"]; ok {
		t.Fatalf("main-frame event should not carry frame_url: %+v", events[1])
	}
}

// ── 探针登记 / 回收 ───────────────────────────────────────────────────────

func TestFrameProbeBookkeeping(t *testing.T) {
	e := &PageEntry{}
	if !e.reserveFrameProbe("A", 1) {
		t.Fatal("first reserve should succeed")
	}
	if e.reserveFrameProbe("A", 1) {
		t.Fatal("duplicate reserve should fail")
	}
	ctx, cancel := context.WithCancel(context.Background())
	if !e.setFrameProbeContext("A", ctx, cancel) {
		t.Fatal("set context should succeed while reserved")
	}
	if e.setFrameProbeContext("B", ctx, cancel) {
		t.Fatal("set context for unreserved target should fail")
	}

	slot := e.takeFrameProbe("A")
	if slot == nil || slot.depth != 1 || slot.cancel == nil {
		t.Fatalf("take should return the registered slot: %+v", slot)
	}
	if e.takeFrameProbe("A") != nil {
		t.Fatal("second take should return nil (stop is idempotent)")
	}
	cancel()
}

func TestFrameProbeCaps(t *testing.T) {
	e := &PageEntry{}
	for i := 0; i < frameProbeMaxPerParent; i++ {
		if !e.reserveFrameProbe(target.ID(string(rune('A'+i))), 1) {
			t.Fatalf("reserve #%d should succeed", i)
		}
	}
	if e.reserveFrameProbe("overflow", 1) {
		t.Fatal("per-parent cap not enforced")
	}
	// 腾出位置后累计上限仍然生效
	e2 := &PageEntry{frameProbeTotal: frameProbeMaxTotal}
	if e2.reserveFrameProbe("X", 1) {
		t.Fatal("total cap not enforced")
	}
}

func TestCancelFrameProbesCancelsRegisteredContexts(t *testing.T) {
	e := &PageEntry{}
	ctx, cancel := context.WithCancel(context.Background())
	e.reserveFrameProbe("A", 1)
	e.setFrameProbeContext("A", ctx, cancel)
	// 还没登记取消函数的占位也要被清掉
	e.reserveFrameProbe("B", 1)

	e.cancelFrameProbes()
	deadline := time.Now().Add(2 * time.Second)
	for ctx.Err() == nil && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if ctx.Err() == nil {
		t.Fatal("registered probe context should be cancelled")
	}
	if e.frameProbeCount() != 0 {
		t.Fatalf("probe table should be empty, got %d", e.frameProbeCount())
	}
}

func TestOnChildTargetAttachedIgnoresNonIframesAndStubContexts(t *testing.T) {
	pm := NewPageManager(DefaultConfig(), nil)
	parent := newProbeEntry()
	parent.Ctx = context.Background() // 非 chromedp 上下文：探针应当放弃，而不是拉起 Chrome

	pm.onChildTargetAttached(parent, &target.EventAttachedToTarget{TargetInfo: &target.Info{Type: "page", TargetID: "P"}}, 1)
	pm.onChildTargetAttached(parent, &target.EventAttachedToTarget{TargetInfo: &target.Info{Type: "worker", TargetID: "W"}}, 1)
	pm.onChildTargetAttached(parent, &target.EventAttachedToTarget{TargetInfo: &target.Info{Type: "iframe", TargetID: "TOO-DEEP"}}, frameProbeMaxDepth+1)
	if parent.frameProbeCount() != 0 || parent.frameProbeTotal != 0 {
		t.Fatalf("non-iframe / too-deep targets must not create probes: %d/%d", parent.frameProbeCount(), parent.frameProbeTotal)
	}

	pm.onChildTargetAttached(parent, &target.EventAttachedToTarget{TargetInfo: &target.Info{Type: "iframe", TargetID: "F1"}}, 1)
	deadline := time.Now().Add(2 * time.Second)
	for parent.frameProbeCount() != 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if parent.frameProbeCount() != 0 {
		t.Fatal("probe on a stub context should be released")
	}

	// 同一 target 重复附着只登记一次
	pm.onChildTargetAttached(parent, &target.EventAttachedToTarget{TargetInfo: &target.Info{Type: "iframe", TargetID: "F2"}}, 1)
	pm.onChildTargetAttached(parent, &target.EventAttachedToTarget{TargetInfo: &target.Info{Type: "iframe", TargetID: "F2"}}, 1)
	if parent.frameProbeTotal != 2 {
		t.Fatalf("duplicate attach should reserve once (total want 2, got %d)", parent.frameProbeTotal)
	}
}

// ── 浏览器级 / 页面级 User-Agent ─────────────────────────────────────────

func TestBrowserLevelUserAgent(t *testing.T) {
	prev := chromeMajorVersion
	chromeMajorVersion = func() string { return "147" }
	defer func() { chromeMajorVersion = prev }()
	stealthUAOnce = sync.Once{}

	cases := []struct {
		name string
		opts CreatePageOpts
		want string
	}{
		{"anti_detect + headless", CreatePageOpts{AntiDetect: true, Headless: true},
			"Mozilla/5.0 (" + stealthPlatform(goruntime.GOOS, goruntime.GOARCH) + ") AppleWebKit/537.36 (KHTML, like Gecko) Chrome/147.0.0.0 Safari/537.36"},
		{"anti_detect + headful (no flag)", CreatePageOpts{AntiDetect: true, Headless: false}, ""},
		{"anti_detect off", CreatePageOpts{AntiDetect: false, Headless: true}, ""},
		{"config default_user_agent wins", CreatePageOpts{AntiDetect: true, Headless: true, LaunchUserAgent: "MyAgent/1.0"}, "MyAgent/1.0"},
		{"request user_agent is page-level only", CreatePageOpts{AntiDetect: false, Headless: true, UserAgent: "ReqAgent/1.0"}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := browserLevelUserAgent(c.opts); got != c.want {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}
}

func stealthPlatform(goos, goarch string) string {
	switch goos {
	case "darwin":
		return "Macintosh; Intel Mac OS X 10_15_7"
	case "windows":
		return "Windows NT 10.0; Win64; x64"
	case "linux":
		if goarch == "arm64" {
			return "X11; Linux aarch64"
		}
		return "X11; Linux x86_64"
	}
	return ""
}

func TestStealthUserAgentFor(t *testing.T) {
	cases := []struct{ goos, goarch, major, want string }{
		{"linux", "amd64", "147", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/147.0.0.0 Safari/537.36"},
		{"linux", "arm64", "131", "Mozilla/5.0 (X11; Linux aarch64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"},
		{"darwin", "arm64", "147", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/147.0.0.0 Safari/537.36"},
		{"windows", "amd64", "147", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/147.0.0.0 Safari/537.36"},
		{"linux", "amd64", "", ""},
		{"linux", "amd64", "not-a-version", ""},
		{"freebsd", "amd64", "147", ""},
	}
	for _, c := range cases {
		if got := stealthUserAgentFor(c.goos, c.goarch, c.major); got != c.want {
			t.Errorf("stealthUserAgentFor(%s,%s,%q) = %q, want %q", c.goos, c.goarch, c.major, got, c.want)
		}
	}
	for _, ua := range []string{stealthUserAgentFor("linux", "amd64", "147"), stealthUserAgentFor("darwin", "amd64", "147")} {
		if strings.Contains(ua, "Headless") {
			t.Fatalf("stealth UA must not contain Headless: %q", ua)
		}
	}
}

func TestHeadlessStealthUserAgentCachesProbe(t *testing.T) {
	prev := chromeMajorVersion
	calls := 0
	chromeMajorVersion = func() string { calls++; return "150" }
	defer func() { chromeMajorVersion = prev }()
	stealthUAOnce = sync.Once{}
	if goruntime.GOOS == "windows" {
		t.Skip("windows 不生成默认 UA")
	}
	first := headlessStealthUserAgent()
	second := headlessStealthUserAgent()
	if first != second || !strings.Contains(first, "Chrome/150.0.0.0") {
		t.Fatalf("unexpected UA: %q / %q", first, second)
	}
	if calls != 1 {
		t.Fatalf("chrome version should be probed once per process, got %d", calls)
	}
}

func TestPageUserAgentOverride(t *testing.T) {
	native := "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) HeadlessChrome/147.0.0.0 Safari/537.36"
	cases := []struct {
		name   string
		opts   CreatePageOpts
		native string
		want   string
	}{
		{"explicit request UA wins", CreatePageOpts{UserAgent: "Req/1.0"}, native, "Req/1.0"},
		{"anti_detect strips Headless", CreatePageOpts{AntiDetect: true}, native, strings.Replace(native, "HeadlessChrome", "Chrome", 1)},
		{"anti_detect off keeps native", CreatePageOpts{AntiDetect: false}, native, ""},
		{"already clean native UA -> no override", CreatePageOpts{AntiDetect: true}, strings.Replace(native, "HeadlessChrome", "Chrome", 1), ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := pageUserAgentOverride(c.opts, c.native); got != c.want {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}
}

// ── -u / -d 的 PID 文件 ───────────────────────────────────────────────────

func TestStopPIDFileUsesConfiguredOrOverridePort(t *testing.T) {
	cfg := DefaultConfig()
	cfg.PIDFile = ""
	cfg.ListenPort = 29004 // 被旧版 -u 顺延过的配置
	if got := stopPIDFile(cfg, 0); got != "./GoWebDebugTool.29004.pid" {
		t.Fatalf("without --port the configured port decides: %q", got)
	}
	// 实例实际监听 28999：--port 28999 -u 必须能找到它的 PID 文件
	if got := stopPIDFile(cfg, 28999); got != "./GoWebDebugTool.28999.pid" {
		t.Fatalf("--port override must decide: %q", got)
	}
	cfg.PIDFile = "./custom.pid"
	if got := stopPIDFile(cfg, 28999); got != "./custom.pid" {
		t.Fatalf("custom pid_file must be kept: %q", got)
	}
	if !strings.HasPrefix(filepath.Base(stopPIDFile(DefaultConfig(), 28999)), "GoWebDebugTool.28999.pid") {
		t.Fatal("unexpected pid file name")
	}
}
