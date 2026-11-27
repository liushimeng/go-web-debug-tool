package main

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// timeoutErr 模拟 chromedp 在等 load 事件时的上下文超时。
func timeoutErr() error {
	return context.DeadlineExceeded
}

func TestNavigateWithFallback_Success(t *testing.T) {
	probeCalled := false
	ex := navExecutor{
		navigate: func(ctx context.Context) error { return nil },
		probe: func(ctx context.Context) (string, string, bool, error) {
			probeCalled = true
			return "complete", "https://example.com/", true, nil
		},
	}
	loadTimeout, err := navigateWithFallback(context.Background(), "p_test", 5, ex, nil)
	if err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if loadTimeout {
		t.Fatal("loadTimeout = true, want false")
	}
	if probeCalled {
		t.Fatal("probe should not run when navigation succeeded")
	}
}

// 非超时类失败（DNS 解析失败、连接被拒）不应回落探测：探测同样会失败，
// 直接把原始错误上抛，错误语义更准确。
func TestNavigateWithFallback_NonTimeoutErrorIsNotProbed(t *testing.T) {
	probeCalled := false
	want := errors.New("page load error net::ERR_NAME_NOT_RESOLVED")
	ex := navExecutor{
		navigate: func(ctx context.Context) error { return want },
		probe: func(ctx context.Context) (string, string, bool, error) {
			probeCalled = true
			return "loading", "https://example.com/", false, nil
		},
	}
	_, err := navigateWithFallback(context.Background(), "p_test", 5, ex, nil)
	if !errors.Is(err, want) {
		t.Fatalf("err = %v, want %v", err, want)
	}
	if probeCalled {
		t.Fatal("probe should not run for non-timeout errors")
	}
}

// load 事件超时但主文档已提交 → 按可用处理，返回 loadTimeout=true。
func TestNavigateWithFallback_TimeoutButDocumentCommitted(t *testing.T) {
	ex := navExecutor{
		navigate: func(ctx context.Context) error { return timeoutErr() },
		probe: func(ctx context.Context) (string, string, bool, error) {
			return "loading", "https://example.com/", true, nil
		},
	}
	var warned bool
	loadTimeout, err := navigateWithFallback(context.Background(), "p_test", 5, ex, func(format string, args ...any) {
		warned = true
	})
	if err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if !loadTimeout {
		t.Fatal("loadTimeout = false, want true")
	}
	if !warned {
		t.Fatal("expected a warning to be emitted")
	}
}

// load 事件超时且文档没有提交 → 仍然按失败处理。
func TestNavigateWithFallback_TimeoutAndDocumentNotCommitted(t *testing.T) {
	ex := navExecutor{
		navigate: func(ctx context.Context) error { return timeoutErr() },
		probe: func(ctx context.Context) (string, string, bool, error) {
			return "loading", "about:blank", false, nil
		},
	}
	loadTimeout, err := navigateWithFallback(context.Background(), "p_test", 5, ex, nil)
	if err == nil {
		t.Fatal("err = nil, want navigation failure")
	}
	if loadTimeout {
		t.Fatal("loadTimeout = true, want false")
	}
}

// 探测本身失败 → 保留原始超时错误，并附带探测失败原因。
func TestNavigateWithFallback_ProbeError(t *testing.T) {
	ex := navExecutor{
		navigate: func(ctx context.Context) error { return timeoutErr() },
		probe: func(ctx context.Context) (string, string, bool, error) {
			return "", "", false, errors.New("probe boom")
		},
	}
	_, err := navigateWithFallback(context.Background(), "p_test", 5, ex, nil)
	if err == nil {
		t.Fatal("err = nil, want error")
	}
	if !strings.Contains(err.Error(), "probe boom") {
		t.Fatalf("err = %v, want it to mention the probe failure", err)
	}
}

func TestNavCommitted(t *testing.T) {
	cases := []struct {
		name       string
		readyState string
		hasRoot    bool
		url        string
		want       bool
	}{
		{"complete with root", "complete", true, "https://example.com/", true},
		{"loading but root exists", "loading", true, "https://example.com/", true},
		{"interactive without root", "interactive", false, "https://example.com/", true},
		{"about blank is not committed", "complete", true, "about:blank", false},
		{"empty url is not committed", "complete", true, "", false},
		{"loading without root", "loading", false, "https://example.com/", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := navCommitted(tc.readyState, tc.hasRoot, tc.url)
			if got != tc.want {
				t.Fatalf("navCommitted(%q, %v, %q) = %v, want %v",
					tc.readyState, tc.hasRoot, tc.url, got, tc.want)
			}
		})
	}
}
