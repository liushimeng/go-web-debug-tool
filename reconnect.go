package main

import (
	"context"
	"errors"
	"strings"

	"github.com/chromedp/chromedp"
)

// runCDP runs the given chromedp tasks. On a genuine transport-level
// disconnect (websocket close / target gone / connection refused) we retry
// once with the same context. On a context lifecycle error (Canceled /
// DeadlineExceeded) we DO NOT retry — the ctx is already dead and a second
// chromedp.Run would return `context canceled` immediately; instead we
// surface the underlying ctx error so wrapAction can map it to
// ErrActionFailed (2002), not ErrCDPDisconnected (2001). That keeps the
// page registry usable after a per-action timeout.
func runCDP(ctx context.Context, tasks ...chromedp.Action) error {
	err := chromedp.Run(ctx, tasks...)
	if err == nil {
		return nil
	}
	// Per-action context expiry — DO NOT retry, DO NOT call this a disconnect.
	if isCtxExpiry(err) {
		return err
	}
	if !isTransportDisconnect(err) {
		return err
	}
	// Genuine transport hiccup — try once more.
	err2 := chromedp.Run(ctx, tasks...)
	if err2 == nil {
		return nil
	}
	if isCtxExpiry(err2) {
		return err2
	}
	if isTransportDisconnect(err2) {
		return ErrCDPDisconnected
	}
	return err2
}

// isCtxExpiry reports whether err is a context cancellation/timeout. These
// errors look like disconnects (chromedp.Run on a dead ctx returns
// "context canceled"), but they are NOT proof the CDP connection is gone.
func isCtxExpiry(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	// chromedp wraps ctx errors as strings in some paths.
	es := err.Error()
	return strings.Contains(es, "context canceled") ||
		strings.Contains(es, "context deadline exceeded") ||
		strings.Contains(es, "net/http: request canceled")
}

// isTransportDisconnect reports whether err looks like the underlying CDP
// websocket / process actually went away. Excludes ctx expiry — caller
// must check isCtxExpiry first.
func isTransportDisconnect(err error) bool {
	if err == nil {
		return false
	}
	es := err.Error()
	return strings.Contains(es, "websocket: close") ||
		strings.Contains(es, "cdp: no targets") ||
		strings.Contains(es, "connection refused") ||
		strings.Contains(es, "page load error")
}

// isDisconnect is kept for backwards-compatible callers that genuinely want
// "should we mark this page disconnected?" Returns true ONLY for transport
// failures, not for per-action ctx expiry.
func isDisconnect(err error) bool {
	return isTransportDisconnect(err)
}
