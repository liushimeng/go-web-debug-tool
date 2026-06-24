package main

import (
	"context"
	"errors"

	"github.com/chromedp/chromedp"
)

// runCDP runs the given chromedp tasks, retrying once on a transient
// disconnect/context.Canceled. If the second attempt still fails, returns
// ErrCDPDisconnected (wrapped).
func runCDP(ctx context.Context, tasks ...chromedp.Action) error {
	err := chromedp.Run(ctx, tasks...)
	if err == nil {
		return nil
	}
	if !isDisconnect(err) {
		return err
	}
	// one retry
	err2 := chromedp.Run(ctx, tasks...)
	if err2 == nil {
		return nil
	}
	if isDisconnect(err2) {
		return ErrCDPDisconnected
	}
	return err2
}

func isDisconnect(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	// chromedp wraps disconnects in a "websocket: close" / "context canceled"
	// — we treat any unknown error as non-disconnect, only retry the explicit
	// cancellation cases above.
	return false
}
