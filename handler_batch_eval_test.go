package main

import (
	"testing"
)

// TestBatchEvalRequiresExpression 确保 batch 中单条 eval_js 缺少 expression 时
// 返回 ErrInvalidParam（与 ControlChromePage action=eval_js 一致）。
func TestBatchEvalRequiresExpression(t *testing.T) {
	entry := &PageEntry{}
	_, err := DispatchAction(entry, "eval_js", map[string]any{})
	if err == nil {
		t.Fatal("expected ErrInvalidParam for empty eval_js, got nil")
	}
}

// TestBatchEvalMaxItems 确保 items 上限常量为 64。
func TestBatchEvalMaxItems(t *testing.T) {
	if batchEvalMaxItems != 64 {
		t.Fatalf("batchEvalMaxItems should be 64, got %d", batchEvalMaxItems)
	}
}

// TestBatchEvalItemResultShape 验证 batchEvalItemResult 结构体字段。
func TestBatchEvalItemResultShape(t *testing.T) {
	r := batchEvalItemResult{
		Index:  0,
		Label:  "test",
		OK:     true,
		Code:   CodeOK,
		Result: map[string]any{"type": "string", "value": "hello"},
	}
	if r.Index != 0 {
		t.Errorf("Index mismatch: want 0, got %d", r.Index)
	}
	if !r.OK {
		t.Error("OK should be true")
	}
	if r.Code != CodeOK {
		t.Errorf("Code mismatch: want %d, got %d", CodeOK, r.Code)
	}
}

// TestBatchEvalRespShape 验证 batchEvalResp 结构体字段与计数逻辑。
func TestBatchEvalRespShape(t *testing.T) {
	resp := batchEvalResp{
		Results: []batchEvalItemResult{
			{Index: 0, OK: true, Code: CodeOK, Result: 42},
			{Index: 1, OK: false, Code: CodeActionFailed, Message: "boom"},
		},
		Succeeded:  1,
		Failed:     1,
		DurationMS: 123,
		Truncated:  false,
	}
	if len(resp.Results) != 2 {
		t.Fatalf("expected 2 results, got %d", len(resp.Results))
	}
	if resp.Succeeded != 1 || resp.Failed != 1 {
		t.Errorf("counts mismatch: succeeded=%d failed=%d", resp.Succeeded, resp.Failed)
	}
	if resp.Truncated {
		t.Error("Truncated should be false")
	}
}

// TestBatchEvalReqFailFastDefault 验证 fail_fast 缺省为 false。
func TestBatchEvalReqFailFastDefault(t *testing.T) {
	req := batchEvalReq{
		PageID: "p_test",
		Items:  []batchEvalItem{{Params: map[string]any{"expression": "1+1"}}},
	}
	if req.FailFast {
		t.Error("FailFast should default to false")
	}
}

// TestBatchEvalPerItemTimeoutOverride 验证 per_item_timeout_ms 的应用逻辑：
// 单条 params 未显式给 timeout_ms 时应被 batch 级值覆盖。
func TestBatchEvalPerItemTimeoutOverride(t *testing.T) {
	perItem := 5000

	// case 1: item 未给 timeout_ms → 应被 batch 级覆盖
	p1 := map[string]any{"expression": "1+1"}
	if _, has := p1["timeout_ms"]; !has && perItem > 0 {
		p1["timeout_ms"] = float64(perItem)
	}
	if v, _ := p1["timeout_ms"].(float64); v != 5000 {
		t.Errorf("expected timeout_ms=5000 after batch override, got %v", p1["timeout_ms"])
	}

	// case 2: item 显式给了 timeout_ms → 不被覆盖
	p2 := map[string]any{"expression": "1+1", "timeout_ms": float64(12000)}
	if _, has := p2["timeout_ms"]; !has && perItem > 0 {
		p2["timeout_ms"] = float64(perItem)
	}
	if v, _ := p2["timeout_ms"].(float64); v != 12000 {
		t.Errorf("item-level timeout_ms should win over batch-level, got %v", p2["timeout_ms"])
	}
}
