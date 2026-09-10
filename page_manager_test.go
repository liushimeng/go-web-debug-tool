package main

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/fetch"
	"github.com/chromedp/cdproto/network"
)

// fakeCreateCtx returns a benign context.Background-derived ctx with no real
// browser. The page_manager will try to navigate; we use empty URL to skip.
// Both pageCancel and allocCancel are wired so cleanupEntry's
// hasAllocSibling path is exercised; tests that need to verify alloc-level
// teardown should make the allocCancel unique per page (use newCancel below).
func fakeCreateCtx(parent context.Context, opts CreatePageOpts) (context.Context, context.CancelFunc, context.CancelFunc, error) {
	ctx, pageCancel := context.WithCancel(parent)
	allocCtx, allocCancel := context.WithCancel(parent)
	_ = allocCtx // distinct allocator per page → hasAllocSibling returns false → allocCancel always fires on cleanup
	return ctx, pageCancel, allocCancel, nil
}

// sharedFakeCreateCtx returns a single shared allocator for every page it
// creates — used to verify that hasAllocSibling logic keeps Chrome alive
// while at least one entry remains.
func sharedFakeCreateCtx(sharedAlloc context.Context, sharedAllocCancel context.CancelFunc) CreateCtxFunc {
	return func(parent context.Context, opts CreatePageOpts) (context.Context, context.CancelFunc, context.CancelFunc, error) {
		ctx, pageCancel := context.WithCancel(sharedAlloc)
		return ctx, pageCancel, sharedAllocCancel, nil
	}
}

func newTestPM(t *testing.T) *PageManager {
	t.Helper()
	cfg := DefaultConfig()
	cfg.MaxPages = 4
	pm := NewPageManager(cfg, nil)
	pm.SetCreateCtx(fakeCreateCtx)
	return pm
}

func TestPageMintAndGet(t *testing.T) {
	pm := newTestPM(t)
	defer pm.Shutdown()

	// URL is "" → page_manager skips the chromedp.Run navigate.
	id, _, _, err := pm.New(NewPageParams{URL: ""})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if id == "" {
		t.Fatal("empty id")
	}

	e, err := pm.Get(id)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if e.ID != id {
		t.Errorf("ID mismatch: %s vs %s", e.ID, id)
	}
	if e.State != PageStateActive {
		t.Errorf("expected active state, got %q", e.State)
	}
}

func TestPageList(t *testing.T) {
	pm := newTestPM(t)
	defer pm.Shutdown()

	id1, _, _, _ := pm.New(NewPageParams{URL: ""})
	id2, _, _, _ := pm.New(NewPageParams{URL: ""})
	pages := pm.List()
	if len(pages) != 2 {
		t.Fatalf("want 2 pages, got %d", len(pages))
	}
	found := map[string]bool{id1: false, id2: false}
	for _, p := range pages {
		found[p.PageID] = true
	}
	for id, ok := range found {
		if !ok {
			t.Errorf("missing page %s in list", id)
		}
	}
}

func TestPageClose(t *testing.T) {
	pm := newTestPM(t)
	defer pm.Shutdown()

	id, _, _, _ := pm.New(NewPageParams{URL: ""})
	if err := pm.Close(id); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := pm.Get(id); err == nil {
		t.Error("Get after Close should error")
	}
	if err := pm.Close(id); err == nil {
		t.Error("double Close should error")
	}
}

func TestPageMaxPages(t *testing.T) {
	pm := newTestPM(t)
	defer pm.Shutdown()

	for i := 0; i < 4; i++ {
		if _, _, _, err := pm.New(NewPageParams{URL: ""}); err != nil {
			t.Fatalf("mint %d: %v", i, err)
		}
	}
	if _, _, _, err := pm.New(NewPageParams{URL: ""}); err == nil {
		t.Error("expected ErrMaxPages on 5th mint")
	}
}

// TestNewCleansPageAfterNavigateFailure 回归验证：导航失败的页面会被立即清理，
// 不会以 disconnected 状态占用 max_pages 配额或残留在 List 响应中。
func TestNewCleansPageAfterNavigateFailure(t *testing.T) {
	pm := newTestPM(t)
	defer pm.Shutdown()

	orig := pm.createCtx
	pm.createCtx = func(root context.Context, opts CreatePageOpts) (context.Context, context.CancelFunc, context.CancelFunc, error) {
		ctx, cancel := context.WithCancel(root)
		cancel()
		return ctx, cancel, func() {}, nil
	}
	defer func() { pm.createCtx = orig }()

	id, _, _, err := pm.New(NewPageParams{URL: "https://example.invalid/"})
	if !errors.Is(err, ErrCDPDisconnected) {
		t.Fatalf("New error = %v, want ErrCDPDisconnected", err)
	}
	if id == "" {
		t.Fatal("New should return the generated id even when navigation fails")
	}
	if _, err := pm.Get(id); err == nil {
		t.Fatal("Get after navigate failure should error")
	}
	if pages := pm.List(); len(pages) != 0 {
		t.Fatalf("List after navigate failure = %d pages, want 0", len(pages))
	}
}

func TestConsoleAndNetworkBuffers(t *testing.T) {
	e := &PageEntry{
		console: newRing[ConsoleEvent](500),
		network: newRing[NetworkEvent](500),
	}
	for i := 0; i < 600; i++ {
		e.console.push(ConsoleEvent{Text: "x"})
		e.network.push(NetworkEvent{URL: "u"})
	}
	if got := len(e.ConsoleSnapshot()); got != 500 {
		t.Errorf("console snapshot size: want 500, got %d", got)
	}
	if got := len(e.NetworkSnapshot()); got != 500 {
		t.Errorf("network snapshot size: want 500, got %d", got)
	}
}

// TestHandlePageClosed 验证 handlePageClosed 正确从注册表移除 entry 并释放资源。
func TestHandlePageClosed(t *testing.T) {
	pm := newTestPM(t)
	defer pm.Shutdown()

	id, _, _, err := pm.New(NewPageParams{URL: ""})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	e, err := pm.Get(id)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	// 验证 entry 在 map 中
	if _, ok := pm.entries[id]; !ok {
		t.Fatal("entry should be in map before close")
	}

	pm.handlePageClosed(e, closeReasonAPI)

	// 验证 entry 已从 map 移除
	pm.mu.RLock()
	_, ok := pm.entries[id]
	pm.mu.RUnlock()
	if ok {
		t.Error("entry should not be in map after handlePageClosed")
	}

	// 验证状态已更新
	if e.State != PageStateClosed {
		t.Errorf("expected state closed, got %q", e.State)
	}
}

// TestHandlePageClosedIdempotent 验证多次调用 handlePageClosed 不会 panic。
func TestHandlePageClosedIdempotent(t *testing.T) {
	pm := newTestPM(t)
	defer pm.Shutdown()

	id, _, _, err := pm.New(NewPageParams{URL: ""})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	e, err := pm.Get(id)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}

	// 第一次调用：正常清理
	pm.handlePageClosed(e, closeReasonTargetDestroyed)
	// 第二次调用：应幂等返回，不 panic
	pm.handlePageClosed(e, closeReasonTargetDestroyed)

	// 验证 entry 已从 map 移除
	if _, err := pm.Get(id); err == nil {
		t.Error("Get after double handlePageClosed should error")
	}
}

// TestListCleansDeadContexts 验证 List() 会自动清理 context 已取消的 entry。
func TestListCleansDeadContexts(t *testing.T) {
	pm := newTestPM(t)
	defer pm.Shutdown()

	id, _, _, err := pm.New(NewPageParams{URL: ""})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	e, err := pm.Get(id)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}

	// 手动取消 context 模拟页面已被外部关闭
	e.Cancel()

	// List 应该检测到并清理
	pages := pm.List()
	if len(pages) != 0 {
		t.Errorf("List should return 0 pages after cleanup, got %d", len(pages))
	}

	// 验证 entry 已从 map 移除
	if _, err := pm.Get(id); err == nil {
		t.Error("Get after dead context cleanup should error")
	}
}

// TestCloseReasonDistinction 验证不同关闭原因被正确传递。
func TestCloseReasonDistinction(t *testing.T) {
	// 验证常量值互不相同
	reasons := map[closeReason]bool{}
	for _, r := range []closeReason{closeReasonAPI, closeReasonCloseTab, closeReasonTargetDestroyed} {
		if reasons[r] {
			t.Errorf("duplicate close reason: %s", r)
		}
		reasons[r] = true
	}
	if len(reasons) != 3 {
		t.Errorf("expected 3 distinct close reasons, got %d", len(reasons))
	}
}

// TestCleanupEntryCancelsJitter 验证 cleanupEntry 会停止鼠标抖动 goroutine。
func TestCleanupEntryCancelsJitter(t *testing.T) {
	pm := newTestPM(t)
	defer pm.Shutdown()

	id, _, _, err := pm.New(NewPageParams{URL: ""})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	e, err := pm.Get(id)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}

	// 模拟启用了 jitter
	jitterCtx, jitterCancel := context.WithCancel(context.Background())
	e.jitterCancel = jitterCancel

	// 清理 entry
	pm.mu.Lock()
	delete(pm.entries, id)
	pm.mu.Unlock()
	pm.cleanupEntry(e, closeReasonAPI)

	// 验证 jitter context 已被取消
	if jitterCtx.Err() == nil {
		t.Error("jitter context should be cancelled after cleanup")
	}

	// 验证状态
	if e.State != PageStateClosed {
		t.Errorf("expected state closed, got %q", e.State)
	}
}

// newTestPMWithConfig returns a PageManager with explicit overrides so we can
// shrink janitor intervals without sleeping for minutes in unit tests.
func newTestPMWithConfig(t *testing.T, mutate func(*Config)) *PageManager {
	t.Helper()
	cfg := DefaultConfig()
	cfg.MaxPages = 4
	cfg.ChromeIdleTimeoutSeconds = 1
	cfg.ChromeMaxLifetimeSeconds = 1
	cfg.ChromeZombieScanIntervalSeconds = 1
	if mutate != nil {
		mutate(cfg)
	}
	pm := NewPageManager(cfg, nil)
	pm.SetCreateCtx(fakeCreateCtx)
	return pm
}

// TestJanitorIdleTimeout 验证闲置 entry 在 chrome_idle_timeout_seconds 后被自动清理。
func TestJanitorIdleTimeout(t *testing.T) {
	pm := newTestPMWithConfig(t, nil)
	defer pm.Shutdown()
	pm.StartJanitor()

	id, _, _, err := pm.New(NewPageParams{URL: ""})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	// 闲置 1.2s 后 janitor 应回收
	time.Sleep(1300 * time.Millisecond)

	if _, err := pm.Get(id); err == nil {
		t.Error("expected idle entry to be cleaned by janitor")
	}
}

// TestJanitorMaxLifetime 验证 entry 超过 chrome_max_lifetime_seconds 后被强制回收。
func TestJanitorMaxLifetime(t *testing.T) {
	pm := newTestPMWithConfig(t, nil)
	defer pm.Shutdown()
	pm.StartJanitor()

	id, _, _, err := pm.New(NewPageParams{URL: ""})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	// 把 LastUsedAt 推到当前，模拟"高频调用但进程寿命超限"
	e, _ := pm.Get(id)
	e.LastUsedAt = time.Now()

	time.Sleep(1300 * time.Millisecond)

	if _, err := pm.Get(id); err == nil {
		t.Error("expected lifetime-expired entry to be cleaned by janitor")
	}
}

// TestJanitorZombieScan 验证 janitor 主动清理 Ctx 已死的 entry。
func TestJanitorZombieScan(t *testing.T) {
	pm := newTestPMWithConfig(t, nil)
	defer pm.Shutdown()
	pm.StartJanitor()

	id, _, _, err := pm.New(NewPageParams{URL: ""})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	e, _ := pm.Get(id)
	// 模拟 CDP 已断
	e.Cancel()
	// 把 LastUsedAt 推到当前避免被 idle 路径先收走
	e.LastUsedAt = time.Now()

	time.Sleep(1300 * time.Millisecond)

	if _, err := pm.Get(id); err == nil {
		t.Error("expected zombie entry to be cleaned by janitor")
	}
}

// TestJanitorDisabled 验证 janitor 整体禁用时不清理任何 entry。
func TestJanitorDisabled(t *testing.T) {
	pm := newTestPMWithConfig(t, func(c *Config) {
		c.ChromeZombieScanIntervalSeconds = 0
		c.ChromeIdleTimeoutSeconds = 0
		c.ChromeMaxLifetimeSeconds = 0
	})
	defer pm.Shutdown()
	pm.StartJanitor()

	id, _, _, err := pm.New(NewPageParams{URL: ""})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	time.Sleep(800 * time.Millisecond)
	if _, err := pm.Get(id); err != nil {
		t.Errorf("janitor disabled but entry was cleaned: %v", err)
	}
}

// TestAllocRefCountLastLeaver 验证引用计数：同 allocator 共享的多个 entry，
// 第一个关闭不应触发 allocCancel；最后一个关闭才触发 allocCancel。
func TestAllocRefCountLastLeaver(t *testing.T) {
	sharedAlloc, sharedCancel := context.WithCancel(context.Background())
	pm := NewPageManager(DefaultConfig(), nil)
	pm.SetCreateCtx(sharedFakeCreateCtx(sharedAlloc, sharedCancel))
	defer pm.Shutdown()

	id1, _, _, err := pm.New(NewPageParams{URL: ""})
	if err != nil {
		t.Fatalf("New id1: %v", err)
	}
	id2, _, _, err := pm.New(NewPageParams{URL: ""})
	if err != nil {
		t.Fatalf("New id2: %v", err)
	}

	// 关第一个：sharedCancel 不应被触发
	if err := pm.Close(id1); err != nil {
		t.Fatalf("Close id1: %v", err)
	}
	if sharedAlloc.Err() != nil {
		t.Errorf("shared allocator cancelled prematurely after first Close")
	}

	// 关第二个：此时 sharedCancel 才会触发
	if err := pm.Close(id2); err != nil {
		t.Fatalf("Close id2: %v", err)
	}
	if sharedAlloc.Err() == nil {
		t.Error("shared allocator should be cancelled after last Close")
	}
}

// TestAllocRefCountDistinct 验证不共享 allocator 时，每次 cleanup 都触发 allocCancel。
func TestAllocRefCountDistinct(t *testing.T) {
	pm := newTestPM(t)
	defer pm.Shutdown()

	id, _, _, err := pm.New(NewPageParams{URL: ""})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	e, _ := pm.Get(id)
	allocCtx, allocCancel := context.WithCancel(context.Background())
	e.AllocCancel = allocCancel

	if err := pm.Close(id); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if allocCtx.Err() == nil {
		t.Error("allocCancel should fire when no other entry shares the allocator")
	}
}

// TestStartJanitorIdempotent 验证 StartJanitor 重复调用幂等。
func TestStartJanitorIdempotent(t *testing.T) {
	pm := newTestPMWithConfig(t, nil)
	defer pm.Shutdown()
	pm.StartJanitor()
	pm.StartJanitor() // 第二次应直接返回，不应 panic 或启动两个 goroutine

	pm.mu.RLock()
	stops := 0
	if pm.janitorStop != nil {
		stops = 1
	}
	pm.mu.RUnlock()
	if stops != 1 {
		t.Errorf("expected single janitorStop channel, got %d", stops)
	}
}

// TestDispatchFetchCommandNonBlocking 验证 §20260910-01 修复：
// ListenTarget 回调运行在 CDP 连接读循环上，资源拦截的 Continue/Fail 派发
// 必须异步进行；handleRequestPaused 若同步等待派发完成（旧 bug：
// chromedp.Run 在回调内执行 → 互等死锁 → 主文档永远 paused），本测试会失败。
func TestDispatchFetchCommandNonBlocking(t *testing.T) {
	pm := newTestPM(t)
	defer pm.Shutdown()

	id, _, _, err := pm.New(NewPageParams{URL: "", BlockResources: []string{"image"}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	e, err := pm.Get(id)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if e.blockResources["Image"] != true {
		t.Fatalf("blockResources map not populated: %v", e.blockResources)
	}

	// 用会阻塞的桩 hook 模拟「命令响应迟迟不返回」的场景。
	orig := dispatchFetchCommand
	defer func() { dispatchFetchCommand = orig }()
	release := make(chan struct{})
	called := make(chan struct{}, 1)
	dispatchFetchCommand = func(pm *PageManager, e *PageEntry, blocked bool, requestID fetch.RequestID, url, resourceType string) {
		called <- struct{}{}
		<-release
	}

	done := make(chan struct{})
	go func() {
		pm.handleRequestPaused(e, &fetch.EventRequestPaused{
			RequestID:    "req-test-1",
			Request:      &network.Request{URL: "https://example.com/a.png"},
			ResourceType: network.ResourceType("Image"),
		})
		close(done)
	}()

	select {
	case <-called:
	case <-time.After(2 * time.Second):
		t.Fatal("dispatchFetchCommand not called")
	}
	select {
	case <-done:
		t.Fatal("handleRequestPaused blocked on dispatch (deadlock regression)")
	case <-time.After(300 * time.Millisecond):
		// 300ms 未完成 → 回调未被派发阻塞，符合预期
	}
	close(release)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("handleRequestPaused never returned after release")
	}
}

// TestHandleRequestPausedBlockDecision 验证拦截决策矩阵：
// 命中 blockResources 的类型派发 blocked=true，其余（含主文档 Document）blocked=false。
func TestHandleRequestPausedBlockDecision(t *testing.T) {
	pm := newTestPM(t)
	defer pm.Shutdown()

	id, _, _, err := pm.New(NewPageParams{URL: "", BlockResources: []string{"image", "font"}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	e, err := pm.Get(id)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}

	orig := dispatchFetchCommand
	defer func() { dispatchFetchCommand = orig }()
	var mu sync.Mutex
	got := map[string]bool{}
	dispatchFetchCommand = func(pm *PageManager, e *PageEntry, blocked bool, requestID fetch.RequestID, url, resourceType string) {
		mu.Lock()
		got[resourceType] = blocked
		mu.Unlock()
	}

	for _, rt := range []network.ResourceType{"Image", "Font", "Document", "Script"} {
		pm.handleRequestPaused(e, &fetch.EventRequestPaused{
			RequestID:    fetch.RequestID("req-" + string(rt)),
			Request:      &network.Request{URL: "https://example.com/x"},
			ResourceType: rt,
		})
	}

	mu.Lock()
	defer mu.Unlock()
	want := map[string]bool{"Image": true, "Font": true, "Document": false, "Script": false}
	for rt, blocked := range want {
		if got[rt] != blocked {
			t.Errorf("resourceType %s: blocked=%v, want %v", rt, got[rt], blocked)
		}
	}
}
