package main

import (
	"context"
	"errors"
	"strings"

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
	// 增强：检查 chromedp 常见的断开错误
	errStr := err.Error()
	if strings.Contains(errStr, "websocket: close") ||
		strings.Contains(errStr, "cdp: no targets") ||
		strings.Contains(errStr, "context canceled") ||
		strings.Contains(errStr, "connection refused") ||
		strings.Contains(errStr, "net/http: request canceled") ||
		strings.Contains(errStr, "page load error") {
		return true
	}
	return false
}
