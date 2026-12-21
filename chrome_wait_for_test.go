package main

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func stubWaitProbe(t *testing.T, probes []waitProbe, probeErr error) *int {
	t.Helper()
	calls := 0
	previous := waitForProbe
	waitForProbe = func(ctx context.Context, e *PageEntry, conditionJSON string) (waitProbe, error) {
		if probeErr != nil {
			return waitProbe{}, probeErr
		}
		index := calls
		if index >= len(probes) {
			index = len(probes) - 1
		}
		calls++
		return probes[index], nil
	}
	t.Cleanup(func() { waitForProbe = previous })
	return &calls
}

func TestWaitForParseConditionTopLevelAndReady(t *testing.T) {
	cond, err := parseWaitCondition(map[string]any{
		"timeout_ms": 5000.0, "poll_ms": 200.0,
		"ready": map[string]any{"selector": "#results", "challenge": true, "title_not_match": "just a moment"},
	})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if cond.Selector != "#results" || !cond.Challenge || cond.TitleNotMatch != "just a moment" {
		t.Fatalf("unexpected condition: %+v", cond)
	}
	if cond.ReadyState != "" {
		t.Fatalf("ready_state should be empty, got %q", cond.ReadyState)
	}
	// 顶层与 ready 同时给：ready 覆盖同名键，其它顶层键保留
	cond, err = parseWaitCondition(map[string]any{
		"selector": "#top", "url_contains": "bing.com",
		"ready": map[string]any{"selector": "#nested"},
	})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if cond.Selector != "#nested" || cond.URLContains != "bing.com" {
		t.Fatalf("ready should override: %+v", cond)
	}
}

func TestWaitForParseConditionRejectsInvalid(t *testing.T) {
	cases := []map[string]any{
		{},                         // 没有条件
		{"ready_state": "loading"}, // 非法 ready_state
		{"title_not_match": "("},   // 非法正则
		{"selector": 123},          // 非字符串
		{"challenge": "yes"},       // 非布尔
		{"ready": map[string]any{"text": "x", "ready_state": "done"}},
	}
	for _, params := range cases {
		if _, err := parseWaitCondition(params); !errors.Is(err, ErrInvalidParam) {
			t.Fatalf("params %v: expected ErrInvalidParam, got %v", params, err)
		}
	}
	cond, err := parseWaitCondition(map[string]any{"challenge": true})
	if err != nil || !cond.Challenge || cond.Empty() {
		t.Fatalf("challenge alone is a valid condition: %+v %v", cond, err)
	}
}

func TestWaitForPollsUntilMatched(t *testing.T) {
	calls := stubWaitProbe(t, []waitProbe{
		{Matched: false, Failures: []string{"selector not found: #results"}},
		{Matched: false, Failures: []string{"selector not found: #results"}},
		{Matched: true, URL: "https://cn.bing.com/images/search?q=x", Title: "x - 搜索 图片", ReadyState: "complete"},
	}, nil)
	raw, err := actWaitFor(context.Background(), &PageEntry{}, map[string]any{
		"selector": "#results", "poll_ms": 100.0, "timeout_ms": 5000.0,
	})
	if err != nil {
		t.Fatalf("actWaitFor: %v", err)
	}
	result, ok := raw.(map[string]any)
	if !ok || result["matched"] != true || result["title"] != "x - 搜索 图片" {
		t.Fatalf("unexpected result: %#v", raw)
	}
	if waited, _ := result["waited_ms"].(int64); waited < 150 {
		t.Fatalf("expected at least two poll intervals, waited_ms=%v", waited)
	}
	if *calls != 3 {
		t.Fatalf("expected 3 probes, got %d", *calls)
	}
}

func TestWaitForTimesOutWithLastFailures(t *testing.T) {
	stubWaitProbe(t, []waitProbe{{Matched: false, Failures: []string{"challenge_title=Just a moment..."}}}, nil)
	started := time.Now()
	_, err := actWaitFor(context.Background(), &PageEntry{}, map[string]any{
		"challenge": true, "poll_ms": 100.0, "timeout_ms": 350.0,
	})
	if !errors.Is(err, ErrActionFailed) {
		t.Fatalf("expected ErrActionFailed on timeout, got %v", err)
	}
	if !strings.Contains(err.Error(), "challenge_title=Just a moment") {
		t.Fatalf("timeout error should carry last failures: %v", err)
	}
	if time.Since(started) > 3*time.Second {
		t.Fatalf("timeout took too long: %s", time.Since(started))
	}
}

func TestWaitForProbeErrorIsReportedOnTimeout(t *testing.T) {
	stubWaitProbe(t, nil, errors.New("cdp disconnected"))
	_, err := actWaitFor(context.Background(), &PageEntry{}, map[string]any{
		"text": "done", "poll_ms": 100.0, "timeout_ms": 250.0,
	})
	if !errors.Is(err, ErrActionFailed) || !strings.Contains(err.Error(), "cdp disconnected") {
		t.Fatalf("expected probe error surfaced, got %v", err)
	}
}

func TestWaitForHonorsContextCancel(t *testing.T) {
	stubWaitProbe(t, []waitProbe{{Matched: false, Failures: []string{"x"}}}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(120 * time.Millisecond)
		cancel()
	}()
	started := time.Now()
	_, err := actWaitFor(ctx, &PageEntry{}, map[string]any{"text": "never", "poll_ms": 100.0, "timeout_ms": 30000.0})
	if err == nil {
		t.Fatal("expected cancel error")
	}
	if time.Since(started) > 2*time.Second {
		t.Fatalf("cancel not honored promptly: %s", time.Since(started))
	}
}

func TestWaitForPollFloor(t *testing.T) {
	calls := stubWaitProbe(t, []waitProbe{{Matched: false}, {Matched: true}}, nil)
	started := time.Now()
	if _, err := actWaitFor(context.Background(), &PageEntry{}, map[string]any{"text": "x", "poll_ms": 1.0, "timeout_ms": 5000.0}); err != nil {
		t.Fatalf("actWaitFor: %v", err)
	}
	if *calls != 2 || time.Since(started) < 90*time.Millisecond {
		t.Fatalf("poll_ms below floor should be clamped to %d ms (calls=%d, elapsed=%s)", waitMinPollMS, *calls, time.Since(started))
	}
}

// TestWaitForDispatchRegistered 确认分派表登记了 wait_for：缺条件应报参数错误而不是 unknown action。
func TestWaitForDispatchRegistered(t *testing.T) {
	_, err := DispatchAction(&PageEntry{}, "wait_for", map[string]any{})
	if !errors.Is(err, ErrInvalidParam) {
		t.Fatalf("expected ErrInvalidParam for empty wait_for, got %v", err)
	}
	if strings.Contains(err.Error(), "unknown action") {
		t.Fatalf("wait_for not registered: %v", err)
	}
}

// TestWaitPredicateMatchesPluginCheck 断言 CDP 谓词与插件 check 共用同一套挑战常量与条件名：
// 两侧任一改动而没同步另一侧，这里必须失败。
func TestWaitPredicateMatchesPluginCheck(t *testing.T) {
	source, err := os.ReadFile("chrome_plugin_none_cdp/page_operation.js")
	if err != nil {
		t.Fatalf("read page_operation.js: %v", err)
	}
	plugin := string(source)
	if !strings.Contains(plugin, waitChallengeTitleRE) {
		t.Fatal("page_operation.js CHALLENGE_TITLE 与 chrome_wait_for.go 不一致")
	}
	if !strings.Contains(plugin, waitChallengeSelector) || !strings.Contains(waitPredicateJS, waitChallengeSelector) {
		t.Fatal("CHALLENGE_SELECTOR 两侧不一致")
	}
	for _, key := range []string{"ready_state", "url_contains", "text", "selector_visible", "selector_absent", "title_contains", "title_not_match", "challenge"} {
		if !strings.Contains(plugin, "condition."+key) || !strings.Contains(waitPredicateJS, "condition."+key) {
			t.Fatalf("condition %q missing on one side", key)
		}
	}
	for _, failure := range []string{"selector not found: ", "selector still present: ", "challenge_selector present", "title_not_match regex invalid"} {
		if !strings.Contains(plugin, failure) || !strings.Contains(waitPredicateJS, failure) {
			t.Fatalf("failure text %q missing on one side", failure)
		}
	}
}
