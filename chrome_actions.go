package main

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

// DispatchAction routes the action verb to its implementation.
//
// Each action receives the params map from the request body. We try to be
// lenient with types: e.g. coordinates may arrive as float64 (JSON number).
func DispatchAction(e *PageEntry, action string, params map[string]any) (any, error) {
	return DispatchActionWithCtx(e.Ctx, e, action, params)
}

// DispatchActionWithCtx 使用指定的 context 执行 action，支持超时控制。
func DispatchActionWithCtx(ctx context.Context, e *PageEntry, action string, params map[string]any) (any, error) {
	if params == nil {
		params = map[string]any{}
	}
	// 使用传入的 ctx 替换 e.Ctx，用于超时控制
	origCtx := e.Ctx
	e.Ctx = ctx
	defer func() { e.Ctx = origCtx }()

	switch action {
	case "click":
		return actClick(e, params)
	case "right_click":
		return actRightClick(e, params)
	case "double_click":
		return actDoubleClick(e, params)
	case "hover":
		return actHover(e, params)
	case "scroll":
		return actScroll(e, params)
	case "key_press":
		return actKeyPress(e, params)
	case "input_text":
		return actInputText(e, params)
	case "upload_file":
		return actUploadFile(e, params)
	case "new_tab":
		return actNewTab(e, params)
	case "navigate":
		return actNavigate(e, params)
	case "back":
		return actHistory(e, -1)
	case "forward":
		return actHistory(e, +1)
	case "reload":
		return actReload(e, params)
	case "wait":
		return actWait(e, params)
	case "eval_js":
		return actEvalJS(e, params)
	case "add_script":
		return actAddScript(e, params)
	case "set_cookie":
		return actSetCookie(e, params)
	case "screenshot":
		return actScreenshot(e, params)
	}
	return nil, fmt.Errorf("%w: unknown action %q", ErrInvalidParam, action)
}

// ---------------------------------------------------------------------------
// param helpers
// ---------------------------------------------------------------------------

func pStr(p map[string]any, key string) (string, bool) {
	v, ok := p[key]
	if !ok {
		return "", false
	}
	s, ok := v.(string)
	return s, ok
}

func pStrReq(p map[string]any, key string) (string, error) {
	v, ok := pStr(p, key)
	if !ok || v == "" {
		return "", fmt.Errorf("%w: params.%s is required", ErrInvalidParam, key)
	}
	return v, nil
}

func pNum(p map[string]any, key string) (float64, bool) {
	v, ok := p[key]
	if !ok {
		return 0, false
	}
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	}
	return 0, false
}

// ---------------------------------------------------------------------------
// element-targeted actions
// ---------------------------------------------------------------------------

func actClick(e *PageEntry, p map[string]any) (any, error) {
	sel, err := pStrReq(p, "selector")
	if err != nil {
		return nil, err
	}
	if err := runCDP(e.Ctx, chromedp.Click(sel, chromedp.ByQuery)); err != nil {
		return nil, wrapAction(err)
	}
	return map[string]any{"clicked": sel}, nil
}

func actRightClick(e *PageEntry, p map[string]any) (any, error) {
	sel, err := pStrReq(p, "selector")
	if err != nil {
		return nil, err
	}
	// chromedp has no native right-click helper; dispatch a mouseEvent.
	err = runCDP(e.Ctx,
		chromedp.WaitVisible(sel, chromedp.ByQuery),
		chromedp.ActionFunc(func(ctx context.Context) error {
			var x, y float64
			boxJS := fmt.Sprintf(`(()=>{const el=document.querySelector(%q);const r=el.getBoundingClientRect();return [r.left+r.width/2,r.top+r.height/2];})()`, sel)
			var coords []float64
			if err := chromedp.Evaluate(boxJS, &coords).Do(ctx); err != nil {
				return err
			}
			if len(coords) != 2 {
				return fmt.Errorf("selector not found: %s", sel)
			}
			x, y = coords[0], coords[1]
			down := input.DispatchMouseEvent(input.MousePressed, x, y).
				WithButton(input.Right).WithClickCount(1)
			up := input.DispatchMouseEvent(input.MouseReleased, x, y).
				WithButton(input.Right).WithClickCount(1)
			if err := down.Do(ctx); err != nil {
				return err
			}
			return up.Do(ctx)
		}),
	)
	if err != nil {
		return nil, wrapAction(err)
	}
	return map[string]any{"right_clicked": sel}, nil
}

func actDoubleClick(e *PageEntry, p map[string]any) (any, error) {
	sel, err := pStrReq(p, "selector")
	if err != nil {
		return nil, err
	}
	err = runCDP(e.Ctx, chromedp.DoubleClick(sel, chromedp.ByQuery))
	if err != nil {
		return nil, wrapAction(err)
	}
	return map[string]any{"double_clicked": sel}, nil
}

func actHover(e *PageEntry, p map[string]any) (any, error) {
	sel, err := pStrReq(p, "selector")
	if err != nil {
		return nil, err
	}
	js := fmt.Sprintf(`(()=>{const el=document.querySelector(%q);if(!el)return false;const r=el.getBoundingClientRect();const ev=new MouseEvent('mouseover',{bubbles:true,clientX:r.left+r.width/2,clientY:r.top+r.height/2});el.dispatchEvent(ev);return true;})()`, sel)
	var ok bool
	if err := runCDP(e.Ctx, chromedp.Evaluate(js, &ok)); err != nil {
		return nil, wrapAction(err)
	}
	if !ok {
		return nil, fmt.Errorf("%w: selector not found: %s", ErrActionFailed, sel)
	}
	return map[string]any{"hovered": sel}, nil
}

// ---------------------------------------------------------------------------
// scroll / keys / text
// ---------------------------------------------------------------------------

func actScroll(e *PageEntry, p map[string]any) (any, error) {
	dy, _ := pNum(p, "delta_y")
	dx, _ := pNum(p, "delta_x")
	js := fmt.Sprintf("window.scrollBy(%f,%f);", dx, dy)
	if err := runCDP(e.Ctx, chromedp.Evaluate(js, nil)); err != nil {
		return nil, wrapAction(err)
	}
	return map[string]any{"scrolled_x": dx, "scrolled_y": dy}, nil
}

func actKeyPress(e *PageEntry, p map[string]any) (any, error) {
	key, err := pStrReq(p, "key")
	if err != nil {
		return nil, err
	}
	if err := runCDP(e.Ctx, chromedp.KeyEvent(key)); err != nil {
		return nil, wrapAction(err)
	}
	return map[string]any{"key": key}, nil
}

func actInputText(e *PageEntry, p map[string]any) (any, error) {
	sel, err := pStrReq(p, "selector")
	if err != nil {
		return nil, err
	}
	text, _ := pStr(p, "text")

	// 支持 clear 参数，默认 true
	clearField := true
	if v, ok := p["clear"]; ok {
		if b, ok2 := v.(bool); ok2 {
			clearField = b
		}
	}

	var tasks []chromedp.Action
	if clearField {
		tasks = append(tasks, chromedp.Clear(sel, chromedp.ByQuery))
	}
	tasks = append(tasks, chromedp.SendKeys(sel, text, chromedp.ByQuery))

	if err := runCDP(e.Ctx, tasks...); err != nil {
		return nil, wrapAction(err)
	}
	return map[string]any{"selector": sel, "text": text, "clear": clearField}, nil
}

func actUploadFile(e *PageEntry, p map[string]any) (any, error) {
	sel, err := pStrReq(p, "selector")
	if err != nil {
		return nil, err
	}
	file, err := pStrReq(p, "file_path")
	if err != nil {
		return nil, err
	}
	if err := runCDP(e.Ctx, chromedp.SetUploadFiles(sel, []string{file}, chromedp.ByQuery)); err != nil {
		return nil, wrapAction(err)
	}
	return map[string]any{"selector": sel, "file_path": file}, nil
}

// ---------------------------------------------------------------------------
// navigation
// ---------------------------------------------------------------------------

func actNewTab(e *PageEntry, p map[string]any) (any, error) {
	url, err := pStrReq(p, "url")
	if err != nil {
		return nil, err
	}
	// open via window.open in JS — chromedp's target.Created listener will
	// see the new tab, and the handler diff will surface it as spawned_page_id.
	js := fmt.Sprintf(`(()=>{const w=window.open(%q,'_blank');return !!w;})()`, url)
	var ok bool
	if err := runCDP(e.Ctx, chromedp.Evaluate(js, &ok)); err != nil {
		return nil, wrapAction(err)
	}
	return map[string]any{"opened": ok, "url": url}, nil
}

func actNavigate(e *PageEntry, p map[string]any) (any, error) {
	url, err := pStrReq(p, "url")
	if err != nil {
		return nil, err
	}
	e.LastURL = url
	if err := runCDP(e.Ctx, chromedp.Navigate(url)); err != nil {
		return nil, wrapAction(err)
	}
	return map[string]any{"url": url}, nil
}

func actHistory(e *PageEntry, delta int) (any, error) {
	var js string
	if delta < 0 {
		js = "history.back();"
	} else {
		js = "history.forward();"
	}
	if err := runCDP(e.Ctx, chromedp.Evaluate(js, nil)); err != nil {
		return nil, wrapAction(err)
	}
	return map[string]any{"delta": delta}, nil
}

func actReload(e *PageEntry, _ map[string]any) (any, error) {
	if err := runCDP(e.Ctx, chromedp.Reload()); err != nil {
		return nil, wrapAction(err)
	}
	return map[string]any{"reloaded": true}, nil
}

func actWait(e *PageEntry, p map[string]any) (any, error) {
	if sel, ok := pStr(p, "selector"); ok && sel != "" {
		timeout := 10 * time.Second
		if t, ok := pNum(p, "timeout_ms"); ok && t > 0 {
			timeout = time.Duration(t) * time.Millisecond
		}
		ctx, cancel := context.WithTimeout(e.Ctx, timeout)
		defer cancel()
		if err := runCDP(ctx, chromedp.WaitVisible(sel, chromedp.ByQuery)); err != nil {
			return nil, wrapAction(err)
		}
		return map[string]any{"waited_for": sel}, nil
	}
	if ms, ok := pNum(p, "duration_ms"); ok && ms > 0 {
		time.Sleep(time.Duration(ms) * time.Millisecond)
		return map[string]any{"slept_ms": ms}, nil
	}
	return nil, fmt.Errorf("%w: wait requires selector or duration_ms", ErrInvalidParam)
}

func actEvalJS(e *PageEntry, p map[string]any) (any, error) {
	// 兼容文档中的 expression 字段和旧版 script 字段
	script, err := pStrReq(p, "expression")
	if err != nil {
		script, err = pStrReq(p, "script")
		if err != nil {
			return nil, err
		}
	}
	var result any
	if err := runCDP(e.Ctx, chromedp.Evaluate(script, &result)); err != nil {
		return nil, wrapAction(err)
	}
	return result, nil
}

// actAddScript installs a script via Page.addScriptToEvaluateOnNewDocument,
// so it runs before every navigation's first script. Returns the CDP
// identifier so the Agent can later remove / replace it (currently no
// remove action — but the id is useful for debugging).
//
// Use this for anti-detection tweaks that need to survive reload:
//   * redefining navigator.webdriver
//   * fixing navigator.languages / navigator.plugins
//   * stubbing window.chrome.runtime
//
// This is the page-level companion to the startup flags added by
// defaultCreateCtx; on a freshly-minted page the same webdriver shim is
// already installed by the page_manager. Use add_script when you want to
// layer additional stealth on top, or when you adopted an existing tab.
func actAddScript(e *PageEntry, p map[string]any) (any, error) {
	script, err := pStrReq(p, "script")
	if err != nil {
		return nil, err
	}
	var identifier page.ScriptIdentifier
	if err := runCDP(e.Ctx, chromedp.ActionFunc(func(ctx context.Context) error {
		var innerErr error
		identifier, innerErr = page.AddScriptToEvaluateOnNewDocument(script).Do(ctx)
		return innerErr
	})); err != nil {
		return nil, wrapAction(err)
	}
	return map[string]any{"script_id": string(identifier)}, nil
}

func actSetCookie(e *PageEntry, p map[string]any) (any, error) {
	name, err := pStrReq(p, "name")
	if err != nil {
		return nil, err
	}
	value, _ := pStr(p, "value")
	domain, _ := pStr(p, "domain")
	path, _ := pStr(p, "path")
	if path == "" {
		path = "/"
	}
	exp, _ := pNum(p, "expires")
	cp := network.SetCookie(name, value).
		WithPath(path)
	if domain != "" {
		cp = cp.WithDomain(domain)
	}
	if exp > 0 {
		t := cdp.TimeSinceEpoch(time.Unix(int64(exp), 0))
		cp = cp.WithExpires(&t)
	}
	if err := runCDP(e.Ctx, cp); err != nil {
		return nil, wrapAction(err)
	}
	return map[string]any{"name": name}, nil
}

func actScreenshot(e *PageEntry, p map[string]any) (any, error) {
	// Delegate to inspect-screenshot for code-reuse.
	data, err := DispatchInspect(e, "screenshot", p)
	if err != nil {
		return nil, wrapAction(err)
	}
	return data, nil
}

// wrapAction tags a chromedp error with our action error sentinel so the
// HTTP handler can map it to a code 2002 / 2001.
func wrapAction(err error) error {
	if err == nil {
		return nil
	}
	if isDisconnect(err) || err == ErrCDPDisconnected {
		return fmt.Errorf("%w: %v", ErrCDPDisconnected, err)
	}
	return fmt.Errorf("%w: %v", ErrActionFailed, err)
}

// Unused but kept to silence "imported and not used" if the action helpers
// drop their last user.
var _ = page.Reload
