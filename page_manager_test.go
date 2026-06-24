package main

import (
	"context"
	"testing"
)

// fakeCreateCtx returns a benign context.Background-derived ctx with no real
// browser. The page_manager will try to navigate; we use empty URL to skip.
func fakeCreateCtx(parent context.Context, opts CreatePageOpts) (context.Context, context.CancelFunc, error) {
	ctx, cancel := context.WithCancel(parent)
	return ctx, cancel, nil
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
