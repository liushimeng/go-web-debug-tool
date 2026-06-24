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
