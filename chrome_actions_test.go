package main

import (
	"errors"
	"testing"
)

// TestDispatchActionAddScriptRegistered asserts the dispatcher routes the
// `add_script` action verb to actAddScript. We can't call the real CDP path
// without a live Chrome, so we exercise only the validation branch that
// fires before runCDP — which is enough to confirm the dispatcher entry.
func TestDispatchActionAddScriptRegistered(t *testing.T) {
	entry := &PageEntry{}
	_, err := DispatchAction(entry, "add_script", map[string]any{})
	if err == nil {
		t.Fatal("expected error for missing script param, got nil")
	}
	if !errors.Is(err, ErrInvalidParam) {
		t.Fatalf("expected ErrInvalidParam, got %v", err)
	}
}

// TestDispatchActionAddScriptRequiresScript confirms the params.script key
// is mandatory. Any other validation error would mask a regression where
// the field name silently changed.
func TestDispatchActionAddScriptRequiresScript(t *testing.T) {
	entry := &PageEntry{}
	_, err := DispatchAction(entry, "add_script", map[string]any{"script": ""})
	if !errors.Is(err, ErrInvalidParam) {
		t.Fatalf("empty script should be ErrInvalidParam, got %v", err)
	}
}

// TestAntiDetectWebdriverScriptShape guards the constant the page_manager
// injects at startup. Changing its shape silently could break anti-detect
// guarantees; if you genuinely need to change it, update this test and the
// docs together.
func TestAntiDetectWebdriverScriptShape(t *testing.T) {
	want := "Object.defineProperty(navigator, 'webdriver', {get: () => false, configurable: true});"
	if antiDetectWebdriverScript != want {
		t.Fatalf("antiDetectWebdriverScript drifted\nwant: %s\ngot:  %s", want, antiDetectWebdriverScript)
	}
}

// TestCreatePageOptsAntiDetectRoundTrip verifies the new field round-trips
// through the public New() entry without panicking on the fake ctx.
func TestCreatePageOptsAntiDetectRoundTrip(t *testing.T) {
	pm := newTestPM(t)
	defer pm.Shutdown()

	id, _, _, err := pm.New("", false, "")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if id == "" {
		t.Fatal("empty id")
	}
	// We don't assert on internal AntiDetect propagation here (the fake
	// createCtx ignores opts) — the goal is that adding the field didn't
	// break the public flow. The unit test on antiDetectWebdriverScript
	// covers the injected constant.
}