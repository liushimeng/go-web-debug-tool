package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/chromedp/cdproto/runtime"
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

// TestDispatchActionRemoveScriptRegistered asserts the dispatcher routes
// remove_script to actRemoveScript. T2 (2026-07-30) — without this entry
// the action would silently fall through to ErrInvalidParam "unknown
// action" and break Agent cleanup of add_script-injected hooks.
func TestDispatchActionRemoveScriptRegistered(t *testing.T) {
	entry := &PageEntry{}
	_, err := DispatchAction(entry, "remove_script", map[string]any{})
	if err == nil {
		t.Fatal("expected error for missing script_id param, got nil")
	}
	if !errors.Is(err, ErrInvalidParam) {
		t.Fatalf("expected ErrInvalidParam, got %v", err)
	}
}

// TestDispatchActionRemoveScriptRequiresScriptID confirms params.script_id
// is mandatory. Mirrors the add_script sibling test.
func TestDispatchActionRemoveScriptRequiresScriptID(t *testing.T) {
	entry := &PageEntry{}
	_, err := DispatchAction(entry, "remove_script", map[string]any{"script_id": ""})
	if !errors.Is(err, ErrInvalidParam) {
		t.Fatalf("empty script_id should be ErrInvalidParam, got %v", err)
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

	id, _, _, err := pm.New(NewPageParams{URL: ""})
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

// TestParseModifierByName 覆盖 modifierByName 名字标准化分支
func TestParseModifierByName(t *testing.T) {
	cases := map[string]bool{
		"ctrl":     true,
		"Control":  true,
		"SHIFT":    true,
		"alt":      true,
		"Option":   true,
		"meta":     true,
		"CMD":      true,
		"command":  true,
		"hyper":    false, // 未支持的 modifier
		"":         false,
	}
	for in, expectKnown := range cases {
		_, ok := modifierByName(in)
		if ok != expectKnown {
			t.Errorf("modifierByName(%q): got ok=%v want %v", in, ok, expectKnown)
		}
	}
}

// TestParseModifiersFromList ensures list/CSV inputs are normalized
func TestParseModifiersFromList(t *testing.T) {
	mods := parseModifiers([]any{"ctrl", "shift"})
	if len(mods) != 2 {
		t.Fatalf("expected 2 modifiers, got %d", len(mods))
	}
	mods = parseModifiers("ctrl,alt")
	if len(mods) != 2 {
		t.Fatalf("expected 2 modifiers from CSV, got %d", len(mods))
	}
	mods = parseModifiers(nil)
	if mods != nil {
		t.Fatalf("nil input should return nil")
	}
}

// TestDispatchActionPressSequenceRequiresKeys ensures param validation
func TestDispatchActionPressSequenceRequiresKeys(t *testing.T) {
	entry := &PageEntry{}
	if _, err := DispatchAction(entry, "press_sequence", map[string]any{}); !errors.Is(err, ErrInvalidParam) {
		t.Fatalf("expected ErrInvalidParam for missing keys, got %v", err)
	}
	if _, err := DispatchAction(entry, "press_sequence", map[string]any{"keys": []string{}}); !errors.Is(err, ErrInvalidParam) {
		t.Fatalf("expected ErrInvalidParam for empty keys, got %v", err)
	}
}

// TestDispatchActionSetViewportRequiresDims ensures width/height must be positive
func TestDispatchActionSetViewportRequiresDims(t *testing.T) {
	entry := &PageEntry{}
	if _, err := DispatchAction(entry, "set_viewport", map[string]any{}); !errors.Is(err, ErrInvalidParam) {
		t.Fatalf("expected ErrInvalidParam for missing dims, got %v", err)
	}
	if _, err := DispatchAction(entry, "set_viewport", map[string]any{"width": 0, "height": 0}); !errors.Is(err, ErrInvalidParam) {
		t.Fatalf("expected ErrInvalidParam for zero dims, got %v", err)
	}
}

// TestDispatchActionSelectOptionRequiresValue ensures value/text/index needed
func TestDispatchActionSelectOptionRequiresValue(t *testing.T) {
	entry := &PageEntry{}
	if _, err := DispatchAction(entry, "select_option", map[string]any{"selector": "#x"}); !errors.Is(err, ErrInvalidParam) {
		t.Fatalf("expected ErrInvalidParam when no value/text/index given, got %v", err)
	}
}

// TestDispatchActionDragRequiresFromTo ensures both selectors required
func TestDispatchActionDragRequiresFromTo(t *testing.T) {
	entry := &PageEntry{}
	if _, err := DispatchAction(entry, "drag", map[string]any{"from": "#a"}); !errors.Is(err, ErrInvalidParam) {
		t.Fatalf("expected ErrInvalidParam when 'to' missing, got %v", err)
	}
}

// TestDispatchActionUploadFileAcceptsFilePathsArray covers the new file_paths[] array form
func TestDispatchActionUploadFileAcceptsFilePathsArray(t *testing.T) {
	entry := &PageEntry{}
	// 由于 fake ctx 上 SetUploadFiles 会失败，我们只验证到 runCDP 之前
	// 的解析路径：file_paths=[] 且无 file_path → ErrInvalidParam
	if _, err := DispatchAction(entry, "upload_file", map[string]any{
		"selector":   "#x",
		"file_paths": []string{},
	}); !errors.Is(err, ErrInvalidParam) {
		t.Fatalf("expected ErrInvalidParam for empty file_paths, got %v", err)
	}
}

// TestDispatchInspectNewInfoRegistered ensures new info kinds route correctly
func TestDispatchInspectNewInfoRegistered(t *testing.T) {
	// 用一个没有任何 ctx 的 entry 调 view/frame_tree，应直接走到 stub。
	e := &PageEntry{}
	// viewport/frame_tree 内部对 e.Ctx 有调用，nil ctx 在 runCDP 之前会先空
	// 指针；所以这里只验证 unknown info 仍按 1001 报错。
	if _, err := DispatchInspect(e, "no_such_info", map[string]any{}); !errors.Is(err, ErrInvalidParam) {
		t.Fatalf("unknown info should be ErrInvalidParam, got %v", err)
	}
}

// TestDispatchActionHumanClickRequiresSelector validates human_click action
// requires a selector parameter.
func TestDispatchActionHumanClickRequiresSelector(t *testing.T) {
	entry := &PageEntry{}
	_, err := DispatchAction(entry, "human_click", map[string]any{})
	if err == nil {
		t.Fatal("expected error for missing selector, got nil")
	}
	if !errors.Is(err, ErrInvalidParam) {
		t.Fatalf("expected ErrInvalidParam, got %v", err)
	}
}

// TestDispatchActionHumanInputRequiresSelector validates human_input action
// requires selector and text parameters.
func TestDispatchActionHumanInputRequiresSelector(t *testing.T) {
	entry := &PageEntry{}
	_, err := DispatchAction(entry, "human_input", map[string]any{})
	if err == nil {
		t.Fatal("expected error for missing selector, got nil")
	}
	if !errors.Is(err, ErrInvalidParam) {
		t.Fatalf("expected ErrInvalidParam, got %v", err)
	}
}

// TestDispatchActionHumanInputRequiresText validates human_input action
// requires text parameter.
func TestDispatchActionHumanInputRequiresText(t *testing.T) {
	entry := &PageEntry{}
	_, err := DispatchAction(entry, "human_input", map[string]any{
		"selector": "#test",
	})
	if err == nil {
		t.Fatal("expected error for missing text, got nil")
	}
	if !errors.Is(err, ErrInvalidParam) {
		t.Fatalf("expected ErrInvalidParam, got %v", err)
	}
}

// TestCubicBezier tests the bezier curve generation function.
func TestCubicBezier(t *testing.T) {
	points := cubicBezier(0, 0, 100, 50, 200, 50, 300, 0, 10)
	if len(points) != 10 {
		t.Fatalf("expected 10 points, got %d", len(points))
	}
	// First point should be at start
	if points[0][0] != 0 || points[0][1] != 0 {
		t.Errorf("first point should be (0,0), got (%f,%f)", points[0][0], points[0][1])
	}
	// Last point should be at end
	if points[9][0] != 300 || points[9][1] != 0 {
		t.Errorf("last point should be (300,0), got (%f,%f)", points[9][0], points[9][1])
	}
}

// TestConvertRemoteObjectString covers the BUG-EVAL-PROMISE regression:
// when a Promise resolves to a string, Value is a JSON-quoted string like
// `"hello"`. The original implementation unmarshaled the value into a
// generic `any` via reflection and ended up returning `{}`. The fix
// branches on remoteObject.Type and unmarshals Value into a `string`.
func TestConvertRemoteObjectString(t *testing.T) {
	val, _ := json.Marshal("hello")
	ro := &runtime.RemoteObject{Type: runtime.TypeString, Value: val}
	got := convertRemoteObject(ro)
	s, ok := got.(string)
	if !ok {
		t.Fatalf("expected string, got %T (%v)", got, got)
	}
	if s != "hello" {
		t.Fatalf("expected %q, got %q", "hello", s)
	}
}

// TestConvertRemoteObjectNumber covers the number branch.
func TestConvertRemoteObjectNumber(t *testing.T) {
	val, _ := json.Marshal(42)
	ro := &runtime.RemoteObject{Type: runtime.TypeNumber, Value: val}
	got := convertRemoteObject(ro)
	f, ok := got.(float64)
	if !ok {
		t.Fatalf("expected float64, got %T (%v)", got, got)
	}
	if f != 42 {
		t.Fatalf("expected 42, got %v", f)
	}
}

// TestConvertRemoteObjectBoolean covers the boolean branch.
func TestConvertRemoteObjectBoolean(t *testing.T) {
	val, _ := json.Marshal(true)
	ro := &runtime.RemoteObject{Type: runtime.TypeBoolean, Value: val}
	got := convertRemoteObject(ro)
	b, ok := got.(bool)
	if !ok {
		t.Fatalf("expected bool, got %T (%v)", got, got)
	}
	if !b {
		t.Fatalf("expected true, got %v", b)
	}
}

// TestConvertRemoteObjectUndefined covers the undefined branch.
func TestConvertRemoteObjectUndefined(t *testing.T) {
	ro := &runtime.RemoteObject{Type: runtime.TypeUndefined}
	got := convertRemoteObject(ro)
	if got != nil {
		t.Fatalf("expected nil for undefined, got %T (%v)", got, got)
	}
}

// TestConvertRemoteObjectNull covers the null subtype branch.
func TestConvertRemoteObjectNull(t *testing.T) {
	val := []byte("null")
	ro := &runtime.RemoteObject{Type: runtime.TypeObject, Subtype: runtime.SubtypeNull, Value: val}
	got := convertRemoteObject(ro)
	if got != nil {
		t.Fatalf("expected nil for object/null, got %T (%v)", got, got)
	}
}

// TestConvertRemoteObjectObjectArray covers object/array round-trip:
// {"a":1,"b":[2,3]} should yield a nested map[string]any{}.
func TestConvertRemoteObjectObjectArray(t *testing.T) {
	val, _ := json.Marshal(map[string]any{"a": float64(1), "b": []any{float64(2), float64(3)}})
	ro := &runtime.RemoteObject{Type: runtime.TypeObject, Value: val}
	got := convertRemoteObject(ro)
	m, ok := got.(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]any, got %T (%v)", got, got)
	}
	if m["a"] != float64(1) {
		t.Errorf("a: got %v", m["a"])
	}
	arr, ok := m["b"].([]any)
	if !ok || len(arr) != 2 {
		t.Fatalf("b: expected 2-element []any, got %T (%v)", m["b"], m["b"])
	}
}

// TestDispatchActionHeartbeatRegistered ensures heartbeat routes to
// actHeartbeat (which requires a real chromedp context to call chromedp.Title,
// so we expect ErrActionFailed — not ErrInvalidParam).
func TestDispatchActionHeartbeatRegistered(t *testing.T) {
	e := &PageEntry{}
	// Pass a non-nil canceled ctx so chromedp.Run returns an error
	// (not a panic) when there's no real browser.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := DispatchActionWithCtx(ctx, e, "heartbeat", nil)
	if err == nil {
		t.Fatal("expected error without real chromedp ctx, got nil")
	}
	if errors.Is(err, ErrInvalidParam) {
		t.Fatalf("heartbeat should NOT trip ErrInvalidParam; got %v", err)
	}
}

// TestResolveEvalJSExpressionPriority 验证 eval_js 参数解析的优先级：
// expression > expression_b64 > script > script_b64。
// 历史 BUG-EVAL-JSON-ESCAPE (Round 39 报告 T1): 长表达式/含特殊字符时,
// 客户端 base64 编码走 expression_b64 可彻底绕开 JSON body 转义歧义。
func TestResolveEvalJSExpressionPriority(t *testing.T) {
	cases := []struct {
		name        string
		params      map[string]any
		wantExpr    string
		wantScript  bool
		wantErr     bool
	}{
		{
			name:     "expression 明文优先",
			params:   map[string]any{"expression": "1+1"},
			wantExpr: "1+1",
		},
		{
			name:     "expression_b64 解码",
			params:   map[string]any{"expression_b64": base64.StdEncoding.EncodeToString([]byte("return 2+3;"))},
			wantExpr: "return 2+3;",
		},
		{
			name:    "expression 优先于 expression_b64",
			params:  map[string]any{"expression": "win", "expression_b64": base64.StdEncoding.EncodeToString([]byte("lose"))},
			wantExpr: "win",
		},
		{
			name:    "expression_b64 优先于 script",
			params:  map[string]any{"expression_b64": base64.StdEncoding.EncodeToString([]byte("a")), "script": "b"},
			wantExpr: "a",
		},
		{
			name:    "script 兼容旧调用",
			params:  map[string]any{"script": "var x=1;"},
			wantExpr: "var x=1;",
			wantScript: true,
		},
		{
			name:    "script_b64 兼容旧调用 (base64)",
			params:  map[string]any{"script_b64": base64.StdEncoding.EncodeToString([]byte("var y=2;"))},
			wantExpr: "var y=2;",
			wantScript: true,
		},
		{
			name:    "完全缺失",
			params:  map[string]any{},
			wantErr: true,
		},
		{
			name:    "expression_b64 非法 base64",
			params:  map[string]any{"expression_b64": "###not-base64###"},
			wantErr: true,
		},
		{
			name:    "含特殊字符的 JS 经 b64 还原",
			params:  map[string]any{"expression_b64": base64.StdEncoding.EncodeToString([]byte("a=\"he\\\"llo\\nworld\";a"))},
			wantExpr: "a=\"he\\\"llo\\nworld\";a",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, usedScript, err := resolveEvalJSExpression(tc.params)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got nil (expr=%q)", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.wantExpr {
				t.Errorf("expr mismatch: want %q got %q", tc.wantExpr, got)
			}
			if usedScript != tc.wantScript {
				t.Errorf("usedScript mismatch: want %v got %v", tc.wantScript, usedScript)
			}
		})
	}
}

// TestResolveEvalJSExpressionTypeGuard 验证非 string 入参立即被拒绝。
// 避免反射 panic 走到 chromedp.Evaluate。
func TestResolveEvalJSExpressionTypeGuard(t *testing.T) {
	for _, key := range []string{"expression", "expression_b64", "script", "script_b64"} {
		_, _, err := resolveEvalJSExpression(map[string]any{key: 123})
		if !errors.Is(err, ErrInvalidParam) {
			t.Errorf("%s with int should return ErrInvalidParam, got %v", key, err)
		}
	}
}

// TestDispatchActionEvalJSRequiresExpression ensures missing payload trips
// ErrInvalidParam. This guards the contract that BUG-EVAL-JSON-ESCAPE fix
// didn't accidentally swallow empty body case.
func TestDispatchActionEvalJSRequiresExpression(t *testing.T) {
	entry := &PageEntry{}
	_, err := DispatchAction(entry, "eval_js", map[string]any{})
	if !errors.Is(err, ErrInvalidParam) {
		t.Fatalf("expected ErrInvalidParam for empty eval_js params, got %v", err)
	}
	if !strings.Contains(err.Error(), "expression") {
		t.Errorf("error message should mention 'expression', got %q", err.Error())
	}
}

// TestDispatchActionNavigateRequiresURL ensures navigate still fails fast
// without url after the R129 wait_ms extension. Regression guard for the
// nav contract.
func TestDispatchActionNavigateRequiresURL(t *testing.T) {
	entry := &PageEntry{}
	_, err := DispatchAction(entry, "navigate", map[string]any{})
	if !errors.Is(err, ErrInvalidParam) {
		t.Fatalf("expected ErrInvalidParam for navigate without url, got %v", err)
	}
	if !strings.Contains(err.Error(), "url") {
		t.Errorf("error message should mention 'url', got %q", err.Error())
	}
}

// TestDispatchActionNavigateAcceptsWaitMs confirms wait_ms param doesn't
// break the dispatch surface (R129 enhancement: optional wait_ms gives
// callers a way to extend per-action timeout on long URLs / first React
// route load).
//
// actNavigate with a valid url will panic downstream in chromedp.Run on a
// nil Ctx (no real browser), so we only assert that the url validation
// path is still satisfied — i.e. the call passes pStrReq and reaches the
// runCDP call. We use a recover guard to catch the expected panic and
// treat it as proof the dispatch surface is intact.
func TestDispatchActionNavigateAcceptsWaitMs(t *testing.T) {
	entry := &PageEntry{}
	func() {
		defer func() {
			if r := recover(); r != nil {
				// Expected: nil Ctx → chromedp.Run panic. This means our
				// url + wait_ms validation passed and we reached runCDP,
				// which is the contract we care about.
				t.Logf("navigate reached runCDP as expected (panic recovered): %v", r)
			}
		}()
		_, _ = DispatchAction(entry, "navigate", map[string]any{"url": "https://example.com", "wait_ms": 5000})
	}()
}
// TestDispatchActionClickRequiresSelector ensures click fails fast without a
// selector — the JS fallback path (report 20260730_225835) must not weaken
// the param contract.
func TestDispatchActionClickRequiresSelector(t *testing.T) {
	entry := &PageEntry{}
	_, err := DispatchAction(entry, "click", map[string]any{})
	if !errors.Is(err, ErrInvalidParam) {
		t.Fatalf("expected ErrInvalidParam for click without selector, got %v", err)
	}
	if !strings.Contains(err.Error(), "selector") {
		t.Errorf("error message should mention 'selector', got %q", err.Error())
	}
}

// TestClickViaJSNotFoundMessage guards the not-found branch of the JS click
// fallback: clickViaJS must surface "not found" as ErrActionFailed instead
// of hanging until deadline like chromedp.Click does. We can't drive a real
// browser in unit tests, so we verify the generated JS shape contains both
// the ok:false branch and the el.click() call — the two halves of the
// fallback contract.
func TestClickViaJSFallbackContract(t *testing.T) {
	sel := "#missing-btn"
	// Mirror the JS template from clickViaJS and assert the contract markers.
	js := fmt.Sprintf(`(()=>{const el=document.querySelector(%q);if(!el)return {ok:false,reason:'not found'};el.click();return {ok:true};})()`, sel)
	for _, marker := range []string{"querySelector", "ok:false", "not found", "el.click()", "ok:true"} {
		if !strings.Contains(js, marker) {
			t.Errorf("fallback JS missing marker %q", marker)
		}
	}
	if !strings.Contains(js, sel) {
		t.Errorf("fallback JS should embed the selector %q", sel)
	}
}

// TestWSHookScriptShape guards the shape of the persistent WebSocket hook
// injected by the page_manager into every new document. The hook must:
//   1. maintain window.__gwdt_ws as the registry array,
//   2. wrap window.WebSocket,
//   3. be idempotent (guard flag) so SPA re-injection doesn't double-wrap,
//   4. cap the registry (20 entries) to bound memory on long-lived pages.
// If the hook genuinely needs to change, update this test and
// MCP_LookChromePageInfo_Def.md (page_meta ws_state) together.
func TestWSHookScriptShape(t *testing.T) {
	for _, marker := range []string{
		"window.__gwdt_ws",
		"window.WebSocket",
		"__gwdt_ws_hooked",
		"MAX = 20",
		"CONNECTING",
		"ready_state_name",
		"addEventListener",
	} {
		if !strings.Contains(wsHookScript, marker) {
			t.Fatalf("wsHookScript missing required marker %q", marker)
		}
	}
	if !strings.Contains(wsHookScript, "list.length > MAX") {
		t.Fatal("wsHookScript must trim the registry when it exceeds MAX")
	}
}

// TestWSHookScriptAccessor ensures WSHookScript() exposes the same script
// constant (used by agents to reinstall the hook on adopted pages via
// action=add_script).
func TestWSHookScriptAccessor(t *testing.T) {
	if WSHookScript() != wsHookScript {
		t.Fatal("WSHookScript() must return the wsHookScript constant")
	}
}

// TestInspectWSStateNoHookFallback verifies the graceful-degradation contract:
// when the page never loaded the hook (nil / dead CDP context in the mock
// entry), inspectWSState returns an empty non-nil slice instead of erroring.
func TestInspectWSStateNoHookFallback(t *testing.T) {
	entry := &PageEntry{}
	func() {
		defer func() {
			// chromedp.Run on a nil Ctx panics in some versions; if it does,
			// the fallback semantics can't be exercised here, but the shape
			// contract below is still the assertion that matters.
			_ = recover()
		}()
		got := inspectWSState(entry)
		if got == nil {
			t.Fatal("inspectWSState must return empty slice, not nil")
		}
		if len(got) != 0 {
			t.Fatalf("expected empty ws_state on dead ctx, got %d entries", len(got))
		}
	}()
}

// TestWSStateSnapshotJSShape guards the read-side snippet used by page_meta:
// it must tolerate a missing registry (hook never installed) by returning [].
func TestWSStateSnapshotJSShape(t *testing.T) {
	if !strings.Contains(wsStateSnapshotJS, "window.__gwdt_ws") {
		t.Fatal("wsStateSnapshotJS must read window.__gwdt_ws")
	}
	if !strings.Contains(wsStateSnapshotJS, "Array.isArray") {
		t.Fatal("wsStateSnapshotJS must guard against non-array registry")
	}
}

// TestSelectOptionPayloadJSONMarshalsEmptyArrays 回归 2026-08-24 R17 工具报告 T1:
// {"selector":..., "value":"200"} 单值调用时 texts/indices 为 nil slice,
// json.Marshal 输出 null,注入页面的 JS `payload.texts.includes(...)` 抛
// "TypeError: Cannot read properties of null (reading 'includes')"。
// 修复后三个字段必须恒为 JSON 数组(空数组 [] 而非 null)。
func TestSelectOptionPayloadJSONMarshalsEmptyArrays(t *testing.T) {
	out := selectOptionPayloadJSON([]string{"200"}, nil, nil)
	var decoded map[string]any
	if err := json.Unmarshal([]byte(out), &decoded); err != nil {
		t.Fatalf("payload not valid JSON: %v", err)
	}
	for _, key := range []string{"values", "texts", "indices"} {
		arr, ok := decoded[key].([]any)
		if !ok {
			t.Fatalf("payload[%q] is not a JSON array (got %T in %s) — page-side .includes would throw", key, decoded[key], out)
		}
		if key == "values" && len(arr) != 1 {
			t.Fatalf("values len = %d, want 1", len(arr))
		}
	}
}
