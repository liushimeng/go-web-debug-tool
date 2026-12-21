package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/page"
)

func jsonMarshal(v any) (string, error) {
	b, err := json.Marshal(v)
	return string(b), err
}

func contains(s, sub string) bool { return strings.Contains(s, sub) }

// TestDialogOpeningRecordsAndCaps 验证对话框记录：类型、文案、自动处理方式与上限。
func TestDialogOpeningRecordsAndCaps(t *testing.T) {
	pm := NewPageManager(DefaultConfig(), nil)
	e := &PageEntry{ID: "p_test", Ctx: context.Background()}

	pm.handleDialogOpening(e, &page.EventJavascriptDialogOpening{
		Type:    page.DialogTypeAlert,
		Message: "hello",
		URL:     "https://example.com/",
	})
	pm.handleDialogOpening(e, &page.EventJavascriptDialogOpening{
		Type:    page.DialogTypeConfirm,
		Message: "delete?",
	})
	pm.handleDialogOpening(e, &page.EventJavascriptDialogOpening{
		Type:    page.DialogTypeBeforeunload,
		Message: "leave?",
	})
	// prompt 带默认输入
	pm.handleDialogOpening(e, &page.EventJavascriptDialogOpening{
		Type:          page.DialogTypePrompt,
		Message:       "name?",
		DefaultPrompt: "guest",
	})

	got := e.DialogSnapshot()
	if len(got) != 4 {
		t.Fatalf("want 4 dialogs, got %d", len(got))
	}
	if got[0].Type != "alert" || got[0].Message != "hello" || got[0].Handled != "auto_dismiss" {
		t.Errorf("alert record = %+v", got[0])
	}
	if got[1].Handled != "auto_dismiss" {
		t.Errorf("confirm should be auto-dismissed, got %q", got[1].Handled)
	}
	if got[2].Handled != "auto_accept" {
		t.Errorf("beforeunload should be auto-accepted, got %q", got[2].Handled)
	}
	if got[3].DefaultPrompt != "guest" {
		t.Errorf("prompt default = %q", got[3].DefaultPrompt)
	}
	if got[0].Timestamp.IsZero() {
		t.Error("dialog timestamp should be set")
	}

	// 上限：超过 dialogRingCap 只保留最近 20 条
	for i := 0; i < dialogRingCap+5; i++ {
		pm.handleDialogOpening(e, &page.EventJavascriptDialogOpening{Type: page.DialogTypeAlert, Message: "x"})
	}
	if got := e.DialogSnapshot(); len(got) != dialogRingCap {
		t.Fatalf("want %d dialogs after overflow, got %d", dialogRingCap, len(got))
	}
}

// TestDialogClosedMarksLast 验证 javascriptDialogClosed 会把最后一条记录标成 closed。
func TestDialogClosedMarksLast(t *testing.T) {
	e := &PageEntry{ID: "p_test", Ctx: context.Background()}
	e.dialogs = append(e.dialogs, DialogEvent{Type: "alert", Message: "a"})
	e.recordDialogClosed()
	if got := e.DialogSnapshot(); len(got) != 1 || got[0].Handled != "closed" {
		t.Fatalf("want last dialog marked closed, got %+v", got)
	}
	// 没有记录时不能 panic
	empty := &PageEntry{ID: "p_empty", Ctx: context.Background()}
	empty.recordDialogClosed()
	if got := empty.DialogSnapshot(); len(got) != 0 {
		t.Fatalf("want no dialogs, got %d", len(got))
	}
}

// TestInspectDialogShape 验证 info=dialog 的返回结构。
func TestInspectDialogShape(t *testing.T) {
	e := &PageEntry{ID: "p_test", Ctx: context.Background()}
	e.dialogs = append(e.dialogs, DialogEvent{Type: "alert", Message: "hi", Handled: "auto_dismiss"})
	out, err := inspectDialog(e)
	if err != nil {
		t.Fatalf("inspectDialog: %v", err)
	}
	m, ok := out.(map[string]any)
	if !ok {
		t.Fatalf("inspectDialog returned %T", out)
	}
	if m["count"] != 1 {
		t.Errorf("count = %v", m["count"])
	}
	if list, ok := m["dialogs"].([]DialogEvent); !ok || len(list) != 1 {
		t.Errorf("dialogs = %#v", m["dialogs"])
	}
}

// TestDialogEventJSONRoundTrip 固定住 info=dialog 的 JSON 字段名（调用方按字段名解析）。
func TestDialogEventJSONRoundTrip(t *testing.T) {
	d := DialogEvent{
		Timestamp: time.Unix(0, 0).UTC(),
		Type:      "confirm",
		Message:   "sure?",
		URL:       "https://example.com/x",
		Handled:   "auto_dismiss",
	}
	raw, err := jsonMarshal(d)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	for _, key := range []string{`"type"`, `"message"`, `"url"`, `"handled"`, `"timestamp"`} {
		if !contains(raw, key) {
			t.Errorf("json %s missing key %s", raw, key)
		}
	}
}
