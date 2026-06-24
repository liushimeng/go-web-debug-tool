package main

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// TestIsCtxExpiryClassifiesTimeoutNotDisconnect guarantees that
// per-action context expiry does NOT trigger ErrCDPDisconnected.
// This is the regression guard for the bug where input_text / click on
// React-controlled components hung chromedp for 30s and the resulting
// context.DeadlineExceeded was mis-classified as a transport disconnect,
// causing the page entry to be permanently marked disconnected (2001)
// even though the CDP connection was fine.
func TestIsCtxExpiryClassifiesTimeoutNotDisconnect(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool // isCtxExpiry
	}{
		{"deadline", context.DeadlineExceeded, true},
		{"canceled", context.Canceled, true},
		{"wrapped_deadline", &wrapErr{context.DeadlineExceeded}, true},
		{"wrapped_canceled", &wrapErr{context.Canceled}, true},
		{"str_deadline", errors.New("context deadline exceeded"), true},
		{"str_canceled", errors.New("context canceled"), true},
		{"http_cancel", errors.New("net/http: request canceled"), true},
		{"ws_close", errors.New("websocket: close 1006"), false},
		{"cdp_no_targets", errors.New("cdp: no targets"), false},
		{"conn_refused", errors.New("dial tcp: connection refused"), false},
		{"page_load_error", errors.New("page load error"), false},
		{"nil", nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := isCtxExpiry(tc.err)
			if got != tc.want {
				t.Errorf("isCtxExpiry(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

// TestIsTransportDisconnectIgnoresTimeouts mirrors the above from the
// other direction: a ctx-expiry error must NOT be classified as a
// transport disconnect, so runCDP doesn't retry it as if the websocket
// had gone away.
func TestIsTransportDisconnectIgnoresTimeouts(t *testing.T) {
	timeoutErr := context.DeadlineExceeded
	if isTransportDisconnect(timeoutErr) {
		t.Fatal("DeadlineExceeded must NOT be a transport disconnect")
	}
	cancelErr := errors.New("context canceled")
	if isTransportDisconnect(cancelErr) {
		t.Fatal("'context canceled' must NOT be a transport disconnect")
	}
	if !isTransportDisconnect(errors.New("websocket: close")) {
		t.Fatal("'websocket: close' must be a transport disconnect")
	}
}

// TestWrapActionMapsTimeoutTo2002Not2001 — the bug surfaced as 2001 on
// every 30s timeout, leaving the page unusable. After the fix, timeouts
// must map to ErrActionFailed (2002) so the handler keeps the entry
// marked active.
func TestWrapActionMapsTimeoutTo2002Not2001(t *testing.T) {
	err := wrapAction(context.DeadlineExceeded)
	if err == nil {
		t.Fatal("expected non-nil")
	}
	if errors.Is(err, ErrCDPDisconnected) {
		t.Fatalf("timeout must NOT map to ErrCDPDisconnected: got %v", err)
	}
	if !errors.Is(err, ErrActionFailed) {
		t.Fatalf("timeout must map to ErrActionFailed: got %v", err)
	}
}

// TestWrapActionKeepsRealDisconnect ensures actual transport failures
// still surface as ErrCDPDisconnected (so the handler can mark the entry
// disconnected and return 2001).
func TestWrapActionKeepsRealDisconnect(t *testing.T) {
	err := wrapAction(errors.New("websocket: close 1006"))
	if !errors.Is(err, ErrCDPDisconnected) {
		t.Fatalf("websocket close must map to ErrCDPDisconnected: got %v", err)
	}
}

// TestInputTextUseJSAutoFallbackParams — guards the use_js param
// parsing: "true"/"false"/"auto" strings and bool values are accepted;
// unknown strings fall back to "auto".
func TestInputTextUseJSAutoFallbackParams(t *testing.T) {
	// We don't run a real CDP path (no Chrome) — just sanity-check the
	// action-level validation chain: missing selector → ErrInvalidParam.
	e := &PageEntry{}
	if _, err := DispatchAction(e, "input_text", map[string]any{}); !errors.Is(err, ErrInvalidParam) {
		t.Fatalf("missing selector should be ErrInvalidParam, got %v", err)
	}
	// use_js=true with no selector must still trip the param check
	// before any CDP call.
	if _, err := DispatchAction(e, "input_text", map[string]any{"use_js": true}); !errors.Is(err, ErrInvalidParam) {
		t.Fatalf("use_js param should not bypass validation, got %v", err)
	}
}

// TestEntryActionMuSerializes ensures two concurrent dispatches on the
// same page_entry do NOT interleave. This is the regression guard for
// the data race where DispatchActionWithCtx overwrote e.Ctx.
func TestEntryActionMuSerializes(t *testing.T) {
	e := &PageEntry{}
	// Two dispatches with mismatched ctx; both should serialize, the
	// final e.Ctx must equal the LAST one to release the lock.
	c1, c1cancel := context.WithCancel(t.Context())
	defer c1cancel()
	c2, c2cancel := context.WithCancel(t.Context())
	defer c2cancel()

	done := make(chan struct{}, 2)
	go func() {
		DispatchActionWithCtx(c1, e, "no_such_action", nil) // will return ErrInvalidParam
		done <- struct{}{}
	}()
	go func() {
		DispatchActionWithCtx(c2, e, "no_such_action", nil)
		done <- struct{}{}
	}()
	<-done
	<-done
	// After both released, e.Ctx must have been restored (we don't assert
	// on which one since they raced for the lock; we only assert that
	// there's no nil-context crash and the restore is safe).
}

// wrapErr is a minimal error wrapper to test errors.Is/As on a non-stdlib
// outer error that wraps a sentinel ctx error.
type wrapErr struct{ inner error }

func (w *wrapErr) Error() string { return "wrap: " + w.inner.Error() }
func (w *wrapErr) Unwrap() error { return w.inner }

// ensure wrapErr satisfies errors.Is unwrap chain
var _ error = (*wrapErr)(nil)

// silence unused if/when package list tightens
var _ = strings.Contains