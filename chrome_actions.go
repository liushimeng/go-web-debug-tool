package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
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
//
// 同时持有 entry.actionMu，保证同一 page_id 上的并发请求串行化——
// chromedp 在同一个 browser context 上并发 Run() 是不安全的（既会互相
// 打断对方，又会把对方传入的 ctx 互相覆盖）。锁释放后所有 action
// 副作用都对其他请求可见。
func DispatchActionWithCtx(ctx context.Context, e *PageEntry, action string, params map[string]any) (any, error) {
	if params == nil {
		params = map[string]any{}
	}
	// 录制类动作不能走下面的统一 actionMu：record 期间要逐步执行其它 action，
	// stop 的合成时间也可能远长于 page_timeout_seconds（见 chrome_recording.go）。
	switch action {
	case "start_recording":
		return startRecording(e, params)
	case "stop_recording":
		return stopRecording(e, params)
	case "recording_status":
		return recordingStatus(e)
	case "record":
		return actRecordScript(ctx, e, params)
	}
	e.actionMu.Lock()
	defer e.actionMu.Unlock()

	// 用传入的 ctx 替换 e.Ctx，用于超时控制；锁内操作，外部并发不会撞到。
	origCtx := e.Ctx
	e.Ctx = ctx
	defer func() { e.Ctx = origCtx }()

	switch action {
	case "click":
		return actClick(e, params)
	case "human_click":
		return actHumanClick(e, params)
	case "right_click":
		return actRightClick(e, params)
	case "double_click":
		return actDoubleClick(e, params)
	case "hover":
		return actHover(e, params)
	case "scroll":
		return actScroll(e, params)
	case "scroll_to":
		return actScrollTo(e, params)
	case "key_press":
		return actKeyPress(e, params)
	case "press_sequence":
		return actPressSequence(e, params)
	case "input_text":
		return actInputText(e, params)
	case "human_input":
		return actHumanInput(e, params)
	case "clear_input":
		return actClearInput(e, params)
	case "upload_file":
		return actUploadFile(e, params)
	case "select_option":
		return actSelectOption(e, params)
	case "drag":
		return actDrag(e, params)
	case "new_tab":
		return actNewTab(e, params)
	case "close_tab":
		return actCloseTab(e, params)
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
	case "wait_for":
		// 条件轮询（与插件模式同词表，含挑战页就绪 challenge）；见 chrome_wait_for.go。
		return actWaitFor(ctx, e, params)
	case "eval_js":
		return actEvalJS(e, params)
	case "add_script":
		return actAddScript(e, params)
	case "remove_script":
		// T2 (2026-07-30): 允许按 add_script 返回的 identifier 移除注入脚本,
		// 避免反复 add_script 后无法清理(原方案只能 CloseChromePage 整个
		// 页面重建,损失登录态)。
		return actRemoveScript(e, params)
	case "set_cookie":
		return actSetCookie(e, params)
	case "delete_cookie":
		return actDeleteCookie(e, params)
	case "set_storage":
		return actSetStorage(e, params)
	case "clear_storage":
		return actClearStorage(e, params)
	case "set_viewport":
		return actSetViewport(e, params)
	case "clear_viewport":
		return actClearViewport(e, params)
	case "screenshot":
		return actScreenshot(e, params)
	case "heartbeat":
		return actHeartbeat(e, params)
	case "search_web":
		return actSearchWeb(e, params)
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
	// 可选 timeout_ms：单击触发后端 API + cookie set + React re-render 时,
	// 整个链路经常超过默认 page_timeout_seconds(60s),显式拉长点击子 ctx。
	// 默认 15s 而非吃满整个 action 预算——旧实现不传 timeout_ms 时
	// chromedp.Click 直接用满 page_timeout_seconds,ctx 过期后 JS fallback
	// 在同一个死 ctx 上立刻失败(实测报错 "chromedp click timed out and
	// js fallback failed: context deadline exceeded",fallback 形同虚设);
	// 15s 给坐标点击足够预算,又给 clickViaJS 留出独立余量。
	clickBudget := 15 * time.Second
	if v, ok := pNum(p, "timeout_ms"); ok && v > 0 {
		clickBudget = time.Duration(v) * time.Millisecond
	}
	// 录制时先把虚拟光标移过去再点：视频里能看到「光标到位 → 点击 → 页面响应」
	recordCursorTo(e, sel, true)
	cdpCtx, cancel := context.WithTimeout(e.Ctx, clickBudget)
	err = runCDP(cdpCtx, chromedp.Click(sel, chromedp.ByQuery))
	cancel()
	if err != nil {
		// click 在 React SPA 上偶发超时。根因是
		// chromedp.Click 内部链 WaitVisible→scrollIntoView→stable-wait
		// (等待元素连续两帧位置不变)→坐标点击;React 每次 re-render 都可能
		// unmount/位移元素,stable-wait 永远等不到稳定帧,把整次点击拖到
		// deadline。ctx 超时后自动回落到 JS el.click() 路径(合成 click
		// 事件冒泡,React 合成事件系统与原生 addEventListener 都能收到),
		// 与 input_text 的 use_js 默认策略(§95)同一思路。非超时错误
		// (selector 不存在/CDP 断线)保持原错误透出。
		if isCtxExpiry(err) {
			res, jsErr := clickViaJS(e, sel)
			if jsErr == nil {
				return res, nil
			}
			return nil, fmt.Errorf("%w: chromedp click timed out and js fallback failed: %v / %v",
				ErrActionFailed, err, jsErr)
		}
		return nil, wrapAction(err)
	}
	return map[string]any{"clicked": sel}, nil
}

// clickViaJS 用 querySelector + el.click() 合成点击,作为 chromedp.Click 的
// 超时回落路径。元素不存在时显式返回 not-found 错误,让上层把"点了个不存在的
// selector"与"stable-wait 超时"区分开(原路径 chromedp.Click 在元素缺失时
// 也会一路等到 deadline,错误信息无法区分两者)。
func clickViaJS(e *PageEntry, sel string) (any, error) {
	js := fmt.Sprintf(`(()=>{const el=document.querySelector(%q);if(!el)return {ok:false,reason:'not found'};el.click();return {ok:true};})()`, sel)
	// e.Ctx 此时通常已过期(chromedp.Click 刚把 action 预算耗尽,这正是
	// 触发 fallback 的前提);在死 ctx 上 Run 会立刻 context deadline
	// exceeded,fallback 形同虚设——实测 #clearBtn/#chatBtnOK 点击全部
	// 因此失败。context.WithoutCancel 保留 chromedp executor 但剥离已触发
	// 的取消信号,配 10s 独立预算;更外层仍有 handler 的
	// 2× page_timeout_seconds hardKill 兜底,不会无限挂起。
	ctx, cancel := context.WithTimeout(context.WithoutCancel(e.Ctx), 10*time.Second)
	defer cancel()
	var out map[string]any
	if err := runCDP(ctx, chromedp.Evaluate(js, &out)); err != nil {
		return nil, wrapAction(err)
	}
	if ok, _ := out["ok"].(bool); !ok {
		reason, _ := out["reason"].(string)
		return nil, fmt.Errorf("%w: %s", ErrActionFailed, reason)
	}
	return map[string]any{"clicked": sel, "mode": "js"}, nil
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

// actScroll 支持三种模式：
//  1. selector 非空 → 把元素滚到视口可见（scrollIntoView）
//  2. use_wheel=true → 触发真实 wheel 事件，delta_x/delta_y 单位是像素
//  3. 缺省 → 调用 window.scrollBy，delta_x/delta_y 是 CSS 像素
func actScroll(e *PageEntry, p map[string]any) (any, error) {
	if sel, ok := pStr(p, "selector"); ok && sel != "" {
		return actScrollTo(e, map[string]any{"selector": sel})
	}
	dy, _ := pNum(p, "delta_y")
	dx, _ := pNum(p, "delta_x")
	useWheel, _ := p["use_wheel"].(bool)
	if useWheel {
		// 通过真实 wheel 事件滚动，会被 SPA/手势识别框架识别
		js := fmt.Sprintf(
			`(()=>{window.dispatchEvent(new WheelEvent('wheel',{deltaX:%f,deltaY:%f,bubbles:true,cancelable:true}));return {x:window.scrollX,y:window.scrollY};})()`,
			dx, dy)
		var out map[string]any
		if err := runCDP(e.Ctx, chromedp.Evaluate(js, &out)); err != nil {
			return nil, wrapAction(err)
		}
		return map[string]any{"mode": "wheel", "delta_x": dx, "delta_y": dy, "scroll": out}, nil
	}
	js := fmt.Sprintf("window.scrollBy(%f,%f);", dx, dy)
	if err := runCDP(e.Ctx, chromedp.Evaluate(js, nil)); err != nil {
		return nil, wrapAction(err)
	}
	return map[string]any{"mode": "scrollBy", "delta_x": dx, "delta_y": dy}, nil
}

// actScrollTo 把元素滚动到视口可见
func actScrollTo(e *PageEntry, p map[string]any) (any, error) {
	sel, err := pStrReq(p, "selector")
	if err != nil {
		return nil, err
	}
	block := "center"
	if b, ok := pStr(p, "block"); ok && b != "" {
		block = b
	}
	js := fmt.Sprintf(
		`(()=>{const el=document.querySelector(%q);if(!el)return false;el.scrollIntoView({block:%q,inline:'nearest',behavior:'auto'});const r=el.getBoundingClientRect();return {x:Math.round(r.x),y:Math.round(r.y),w:Math.round(r.width),h:Math.round(r.height)};})()`,
		sel, block)
	var out any
	if err := runCDP(e.Ctx, chromedp.Evaluate(js, &out)); err != nil {
		return nil, wrapAction(err)
	}
	if m, ok := out.(map[string]any); ok && len(m) == 0 {
		return nil, fmt.Errorf("%w: selector not found: %s", ErrActionFailed, sel)
	}
	if out == false {
		return nil, fmt.Errorf("%w: selector not found: %s", ErrActionFailed, sel)
	}
	return map[string]any{"selector": sel, "block": block, "rect": out}, nil
}

func actKeyPress(e *PageEntry, p map[string]any) (any, error) {
	key, err := pStrReq(p, "key")
	if err != nil {
		return nil, err
	}
	mods := parseModifiers(p["modifiers"])
	// 旧实现把 "Enter"/"Tab"/"ArrowDown" 等键名
	// 直接喂给 chromedp.KeyEvent,在很多页面里被当成字面文本输入
	// (search 输入框值变成 "k3EnterEnter")。根因是 chromedp.KeyEvent 用
	// SendKeys 路径,对未在字符表里的键名退化为字面字符。修复:把常见
	// 特殊键名映射到 CDP Input.dispatchKeyEvent 的 keyDown/keyUp 事件,
	// 同时携带 windowsVirtualKeyCode + nativeVirtualKeyCode,浏览器与
	// 框架才能正确识别为 Enter/Tab/ArrowDown 等系统按键。
	//
	// 对未识别的键名仍走 chromedp.KeyEvent(它是字符输入的合理路径,如
	// "a"/"1"/"中文" 等),保持向后兼容。
	if vk, nativeVK, keyStr, ok := lookupSpecialKey(key); ok {
		return dispatchSpecialKey(e, keyStr, vk, nativeVK, mods)
	}
	var actions []chromedp.Action
	if len(mods) > 0 {
		actions = append(actions, chromedp.KeyEvent(key, chromedp.KeyModifiers(mods...)))
	} else {
		actions = append(actions, chromedp.KeyEvent(key))
	}
	if err := runCDP(e.Ctx, actions...); err != nil {
		return nil, wrapAction(err)
	}
	return map[string]any{"key": key, "modifiers": mods, "mode": "sendkeys"}, nil
}

// specialKey 描述一个需要走 CDP keyDown/keyUp 路径的特殊键。
// keyStr 是给 Input.dispatchKeyEvent 的 "key"/"code" 字符串(影响 KeyboardEvent.key);
// windowsVirtualKeyCode 是 Windows 虚拟键码(nativeVirtualKeyCode 通常设相同值)。
type specialKey struct {
	keyStr        string
	windowsVKCode int64
	nativeVKCode  int64
}

// specialKeyTable 收录 Agent 自动化测试最常用的非字符按键。
// 命名与 KeyboardEvent.key 一致:Enter / Tab / Escape / Backspace / Delete /
// ArrowUp/Down/Left/Right / Home / End / PageUp / PageDown / Space /
// F1-F12 / Insert 等。其它键名(capslock/printscreen/multimediakey 等)
// 不在 Agent 常用范围,继续走 chromedp.KeyEvent 字面字符路径,行为
// 与修复前一致,避免误改。
//
// 虚拟键码取自 W3C UI Events KeyboardEvent code 表(Windows 平台);
// nativeVirtualKeyCode 在 Windows 平台同 windowsVirtualKeyCode,跨平台
// 的差异由浏览器侧处理。
var specialKeyTable = map[string]specialKey{
	// 编辑 / 表单
	"enter":       {keyStr: "Enter", windowsVKCode: 13, nativeVKCode: 13},
	"return":      {keyStr: "Enter", windowsVKCode: 13, nativeVKCode: 13}, // 别名
	"numpadenter": {keyStr: "Enter", windowsVKCode: 13, nativeVKCode: 13},
	"tab":         {keyStr: "Tab", windowsVKCode: 9, nativeVKCode: 9},
	"escape":      {keyStr: "Escape", windowsVKCode: 27, nativeVKCode: 27},
	"esc":         {keyStr: "Escape", windowsVKCode: 27, nativeVKCode: 27}, // 别名
	"backspace":   {keyStr: "Backspace", windowsVKCode: 8, nativeVKCode: 8},
	"delete":      {keyStr: "Delete", windowsVKCode: 46, nativeVKCode: 46},
	"del":         {keyStr: "Delete", windowsVKCode: 46, nativeVKCode: 46}, // 别名
	"insert":      {keyStr: "Insert", windowsVKCode: 45, nativeVKCode: 45},
	"space":       {keyStr: " ", windowsVKCode: 32, nativeVKCode: 32},
	// 方向键
	"arrowup":    {keyStr: "ArrowUp", windowsVKCode: 38, nativeVKCode: 38},
	"arrowdown":  {keyStr: "ArrowDown", windowsVKCode: 40, nativeVKCode: 40},
	"arrowleft":  {keyStr: "ArrowLeft", windowsVKCode: 37, nativeVKCode: 37},
	"arrowright": {keyStr: "ArrowRight", windowsVKCode: 39, nativeVKCode: 39},
	"up":         {keyStr: "ArrowUp", windowsVKCode: 38, nativeVKCode: 38},    // 别名
	"down":       {keyStr: "ArrowDown", windowsVKCode: 40, nativeVKCode: 40},  // 别名
	"left":       {keyStr: "ArrowLeft", windowsVKCode: 37, nativeVKCode: 37},  // 别名
	"right":      {keyStr: "ArrowRight", windowsVKCode: 39, nativeVKCode: 39}, // 别名
	// 导航
	"home":     {keyStr: "Home", windowsVKCode: 36, nativeVKCode: 36},
	"end":      {keyStr: "End", windowsVKCode: 35, nativeVKCode: 35},
	"pageup":   {keyStr: "PageUp", windowsVKCode: 33, nativeVKCode: 33},
	"pagedown": {keyStr: "PageDown", windowsVKCode: 34, nativeVKCode: 34},
	// F1-F12(Agent 偶尔需要触发快捷键)
	"f1":  {keyStr: "F1", windowsVKCode: 112, nativeVKCode: 112},
	"f2":  {keyStr: "F2", windowsVKCode: 113, nativeVKCode: 113},
	"f3":  {keyStr: "F3", windowsVKCode: 114, nativeVKCode: 114},
	"f4":  {keyStr: "F4", windowsVKCode: 115, nativeVKCode: 115},
	"f5":  {keyStr: "F5", windowsVKCode: 116, nativeVKCode: 116},
	"f6":  {keyStr: "F6", windowsVKCode: 117, nativeVKCode: 117},
	"f7":  {keyStr: "F7", windowsVKCode: 118, nativeVKCode: 118},
	"f8":  {keyStr: "F8", windowsVKCode: 119, nativeVKCode: 119},
	"f9":  {keyStr: "F9", windowsVKCode: 120, nativeVKCode: 120},
	"f10": {keyStr: "F10", windowsVKCode: 121, nativeVKCode: 121},
	"f11": {keyStr: "F11", windowsVKCode: 122, nativeVKCode: 122},
	"f12": {keyStr: "F12", windowsVKCode: 123, nativeVKCode: 123},
}

// lookupSpecialKey 大小写不敏感查询特殊键表。返回 (vk, nativeVK, keyStr, ok)。
// 调用方根据 ok 决定走 CDP keyDown/keyUp 还是回落到 chromedp.KeyEvent。
func lookupSpecialKey(name string) (int64, int64, string, bool) {
	k, ok := specialKeyTable[strings.ToLower(strings.TrimSpace(name))]
	if !ok {
		return 0, 0, "", false
	}
	return k.windowsVKCode, k.nativeVKCode, k.keyStr, true
}

// dispatchSpecialKey 通过 CDP Input.dispatchKeyEvent 直接发送 keyDown/keyUp,
// 携带 windowsVirtualKeyCode + nativeVirtualKeyCode,确保浏览器把它识别为
// 系统按键而非字面字符。modifiers 通过 WithModifiers 字段一并下发。
func dispatchSpecialKey(e *PageEntry, keyStr string, vk, nativeVK int64, mods []input.Modifier) (any, error) {
	err := runCDP(e.Ctx, chromedp.ActionFunc(func(ctx context.Context) error {
		down := input.DispatchKeyEvent(input.KeyDown).
			WithKey(keyStr).
			WithCode(keyStr).
			WithWindowsVirtualKeyCode(vk).
			WithNativeVirtualKeyCode(nativeVK)
		if len(mods) > 0 {
			down = down.WithModifiers(input.Modifier(mods[0]) | aggregateModifiers(mods[1:]))
		}
		if err := down.Do(ctx); err != nil {
			return err
		}
		up := input.DispatchKeyEvent(input.KeyUp).
			WithKey(keyStr).
			WithCode(keyStr).
			WithWindowsVirtualKeyCode(vk).
			WithNativeVirtualKeyCode(nativeVK)
		if len(mods) > 0 {
			up = up.WithModifiers(input.Modifier(mods[0]) | aggregateModifiers(mods[1:]))
		}
		return up.Do(ctx)
	}))
	if err != nil {
		return nil, wrapAction(err)
	}
	return map[string]any{
		"key":              keyStr,
		"modifiers":        mods,
		"mode":             "keyevent",
		"windows_vk":       vk,
		"native_vk":        nativeVK,
		"original_request": keyStr,
	}, nil
}

// aggregateModifiers 把多个 input.Modifier 用位或合并。CDP 的 WithModifiers
// 只接受单个整数,因此调用方需要自行做 OR。空切片返回 0。
func aggregateModifiers(mods []input.Modifier) input.Modifier {
	var out input.Modifier
	for _, m := range mods {
		out |= m
	}
	return out
}

// actPressSequence 按顺序触发按键序列，如 "Tab Tab Enter" 或 ["Control+A","Delete"]
func actPressSequence(e *PageEntry, p map[string]any) (any, error) {
	raw, ok := p["keys"]
	if !ok || raw == nil {
		return nil, fmt.Errorf("%w: params.keys is required (string or string[])", ErrInvalidParam)
	}
	var keyList []string
	switch v := raw.(type) {
	case string:
		// 空格分隔
		keyList = strings.Fields(v)
	case []any:
		for _, item := range v {
			s, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("%w: keys must be string or string array", ErrInvalidParam)
			}
			keyList = append(keyList, s)
		}
	case []string:
		keyList = append(keyList, v...)
	default:
		return nil, fmt.Errorf("%w: keys must be string or string array", ErrInvalidParam)
	}
	if len(keyList) == 0 {
		return nil, fmt.Errorf("%w: params.keys cannot be empty", ErrInvalidParam)
	}

	// 单条使用 modifiers 字段；多条时建议调用方在每条里写明 (如 "Control+A")
	// 同样的特殊键误识别问题也存在于
	// press_sequence。沿用 actKeyPress 的特殊键表,识别到 Enter/Tab/
	// ArrowDown 等键名时,直接走 dispatchSpecialKey(per-key CDP keyDown/keyUp),
	// 否则走 chromedp.KeyEvent 字符路径。
	var actions []chromedp.Action
	for _, k := range keyList {
		// 允许 "Control+A" 这种内联 modifier 写法
		parts := strings.SplitN(k, "+", 2)
		main := parts[0]
		modifiers := []input.Modifier{}
		if len(parts) == 2 {
			for _, m := range strings.Split(parts[0], "-") {
				if mod, ok := modifierByName(m); ok {
					modifiers = append(modifiers, mod)
				}
			}
			main = parts[1]
		}
		if vk, nativeVK, keyStr, ok := lookupSpecialKey(main); ok {
			actions = append(actions, chromedp.ActionFunc(func(ctx context.Context) error {
				down := input.DispatchKeyEvent(input.KeyDown).
					WithKey(keyStr).
					WithCode(keyStr).
					WithWindowsVirtualKeyCode(vk).
					WithNativeVirtualKeyCode(nativeVK)
				if len(modifiers) > 0 {
					down = down.WithModifiers(aggregateModifiers(modifiers))
				}
				if err := down.Do(ctx); err != nil {
					return err
				}
				up := input.DispatchKeyEvent(input.KeyUp).
					WithKey(keyStr).
					WithCode(keyStr).
					WithWindowsVirtualKeyCode(vk).
					WithNativeVirtualKeyCode(nativeVK)
				if len(modifiers) > 0 {
					up = up.WithModifiers(aggregateModifiers(modifiers))
				}
				return up.Do(ctx)
			}))
			continue
		}
		if len(modifiers) > 0 {
			actions = append(actions, chromedp.KeyEvent(main, chromedp.KeyModifiers(modifiers...)))
		} else {
			actions = append(actions, chromedp.KeyEvent(main))
		}
	}
	if err := runCDP(e.Ctx, actions...); err != nil {
		return nil, wrapAction(err)
	}
	return map[string]any{"keys": keyList, "count": len(keyList), "mode": "mixed"}, nil
}

// parseModifiers 把 ["ctrl","shift"] / "ctrl,shift" 标准化为 input.Modifier
func parseModifiers(v any) []input.Modifier {
	if v == nil {
		return nil
	}
	var names []string
	switch x := v.(type) {
	case string:
		for _, s := range strings.Split(x, ",") {
			s = strings.TrimSpace(s)
			if s != "" {
				names = append(names, s)
			}
		}
	case []any:
		for _, item := range x {
			if s, ok := item.(string); ok {
				names = append(names, s)
			}
		}
	case []string:
		names = append(names, x...)
	}
	out := make([]input.Modifier, 0, len(names))
	for _, n := range names {
		if mod, ok := modifierByName(n); ok {
			out = append(out, mod)
		}
	}
	return out
}

// modifierByName 把字符串名映射到 input.Modifier 常量。
// 支持 "ctrl"/"control"/"shift"/"alt"/"option"/"meta"/"cmd"/"command"，
// 大小写不敏感。
func modifierByName(name string) (input.Modifier, bool) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "ctrl", "control":
		return input.ModifierCtrl, true
	case "shift":
		return input.ModifierShift, true
	case "alt", "option":
		return input.ModifierAlt, true
	case "meta", "cmd", "command":
		return input.ModifierMeta, true
	}
	return 0, false
}

func actInputText(e *PageEntry, p map[string]any) (any, error) {
	sel, err := pStrReq(p, "selector")
	if err != nil {
		return nil, err
	}
	text, _ := pStr(p, "text")

	// 录制时把光标移到输入框，观众能跟上「在这里输入」的视线
	recordCursorTo(e, sel, false)

	// 支持 clear 参数，默认 true
	clearField := true
	if v, ok := p["clear"]; ok {
		if b, ok2 := v.(bool); ok2 {
			clearField = b
		}
	}

	// wait_ms:在执行赋值前,先等 selector 出现;主要用于动态加载的输入框
	// (验证码 iframe、SPA 懒加载表单等)。验证码输入框
	// 经常是 SPA 异步注入,直接 querySelector 拿到 null → 2002。给 caller
	// 一个"等到出现再赋值"的口子。默认 0(不等),最大 10s。
	waitMS := 0
	if v, ok := p["wait_ms"]; ok {
		switch n := v.(type) {
		case float64:
			waitMS = int(n)
		case int:
			waitMS = n
		case int64:
			waitMS = int(n)
		}
	}
	if waitMS < 0 {
		waitMS = 0
	}
	if waitMS > 10000 {
		waitMS = 10000
	}
	if waitMS > 0 {
		waitForSelectorViaJS(e, sel, waitMS)
	}

	// stable_ms:赋值后等 React/Vue 受控 input 的 state 同步稳定再返回。
	// 仅对 use_js=true / use_js=auto(走 JS 路径后)生效;use_js=false 走
	// chromedp.SendKeys 时,React 每次 onChange 都会触发 stable-wait,
	// 等待窗口会被 SendKeys 内部吞掉,这里的稳定等待无法叠加。
	// 主要解决 2026-08-31 辩论比赛测试报告 §3.2 React 受控组件场景:
	// 调用方连续 input_text + click submit 时,React onChange→setState→
	// re-render 链路有几 ms 延迟,submit 时拿到的可能是旧 state → 400。
	// 默认 0(不等);>0 时在 inputTextViaJS 返回后调用一次 JS 轮询,
	// 等 el.value === 期望值(或 React state 已稳定),最多等 stable_ms。
	stableMS := 0
	if v, ok := p["stable_ms"]; ok {
		switch n := v.(type) {
		case float64:
			stableMS = int(n)
		case int:
			stableMS = n
		case int64:
			stableMS = int(n)
		}
	}
	if stableMS < 0 {
		stableMS = 0
	}
	if stableMS > 10000 {
		stableMS = 10000
	}

	// use_js 字段：
	//   "true"  (默认) 强制走 JS 路径，跳过 SendKeys。
	//             旧默认"auto"先 SendKeys 后回落到
	//             JS，在 React 受控 input 上第一次触发 onChange→re-render
	//             时,SPA 会 unmount 掉原 <input>,后续 selector lookup 失败;
	//             不仅 fail,而且打日志时丢失原始错误。直接走 JS 设置
	//             React 的原生 setter (见 inputTextViaJS) 一次性注入整个
	//             值,完全绕过受控组件同步链路,且比"先尝试再回落"快 ~5s。
	//   "auto"  先尝试 chromedp.SendKeys；若因 ctx 超时失败则自动回落到
	//             JS 路径(React/Vue 受控输入兼容)。当检测到 React DevTools
	//             hook 时直接跳过 SendKeys 走 JS 路径。
	//   "false" 强制走 SendKeys，不回落（保留旧行为以便调试）
	// use_js 也接受 bool（true → "true"；false → "false"）。
	useJS := "true"
	if v, ok := p["use_js"]; ok {
		if b, ok2 := v.(bool); ok2 {
			if b {
				useJS = "true"
			} else {
				useJS = "false"
			}
		} else if s, ok2 := v.(string); ok2 {
			s = strings.ToLower(strings.TrimSpace(s))
			if s == "true" || s == "false" || s == "auto" {
				useJS = s
			}
		}
	}

	if useJS == "true" {
		res, err := inputTextViaJS(e, sel, text, clearField)
		if err != nil {
			return nil, err
		}
		if stableMS > 0 {
			waitInputStableViaJS(e, sel, text, stableMS)
		}
		return res, nil
	}

	// auto 模式：先检测是否是 React/Vue 受控 input 框架；如果是，直接走 JS 路径。
	// 历史 BUG-INPUT-TEXT-REACT：SendKeys 在 React 受控 input 上每输入一个字符
	// 触发 onChange→re-render→stable-wait 死循环，直到整个 page_timeout_seconds
	// (默认 30s) 才超时，把整个 action 拖到 2002/timeout。检测到 React 时直接
	// 跳过 SendKeys，避免这种阻塞。
	if useJS == "auto" {
		isReact, derr := detectReactFramework(e)
		if derr == nil && isReact {
			res, err := inputTextViaJS(e, sel, text, clearField)
			if err != nil {
				return nil, err
			}
			if stableMS > 0 {
				waitInputStableViaJS(e, sel, text, stableMS)
			}
			return res, nil
		}
	}

	// 默认 SendKeys 路径；用较短子 ctx（5s）执行，避免 React 死循环拖到整个
	// page_timeout_seconds。失败后 auto 模式回落 JS；其它错误保持原错误透出。
	var tasks []chromedp.Action
	if clearField {
		tasks = append(tasks, chromedp.Clear(sel, chromedp.ByQuery))
	}
	tasks = append(tasks, chromedp.SendKeys(sel, text, chromedp.ByQuery))

	if useJS == "auto" {
		sendCtx, cancel := context.WithTimeout(e.Ctx, 5*time.Second)
		err = runCDP(sendCtx, tasks...)
		cancel()
	} else {
		err = runCDP(e.Ctx, tasks...)
	}
	if err == nil {
		// SendKeys 成功后,如果调用方要求等 state 稳定,执行一次 JS 端轮询
		// (use_js=false 也能享受同样的稳定等待,不需要 caller 显式调 wait)。
		if stableMS > 0 {
			waitInputStableViaJS(e, sel, text, stableMS)
		}
		return map[string]any{"selector": sel, "text": text, "clear": clearField, "mode": "sendkeys"}, nil
	}

	// auto 模式：ctx 超时 → JS 兜底（对 React/Vue 受控 input 有效）。
	// 其它错误（selector 未找到 / DOM 没准备好）保持原错误透出。
	if useJS == "auto" && isCtxExpiry(err) {
		res, jsErr := inputTextViaJS(e, sel, text, clearField)
		if jsErr == nil {
			if stableMS > 0 {
				waitInputStableViaJS(e, sel, text, stableMS)
			}
			return res, nil
		}
		return nil, fmt.Errorf("%w: sendkeys timed out and js fallback failed: %v / %v",
			ErrActionFailed, err, jsErr)
	}
	return nil, wrapAction(err)
}

// detectReactFramework 检测当前页面是否加载了 React/Vue 框架。
//
// 历史 BUG-INPUT-TEXT-REACT 兜底：React/Vue 受控 input 在 chromedp.SendKeys 时
// 会进入 stable-wait 死循环（每输入一字符都触发 onChange→re-render→
// WaitVisible 不稳定）。在调用 SendKeys 之前先做一次 JS 检测，可以避免
// 绝大多数 React 表单 30s 超时。
//
// 检测策略：
//   - React 18+：window.__REACT_DEVTOOLS_GLOBAL_HOOK__
//   - Vue 3：window.__VUE__
//
// 任意一个命中即视为受控 input 风险高，自动走 JS setter 路径。
func detectReactFramework(e *PageEntry) (bool, error) {
	var flag bool
	js := `(()=>{try{return !!(window.__REACT_DEVTOOLS_GLOBAL_HOOK__||window.__VUE__||window.React||window.Vue);}catch(e){return false;}})()`
	if err := runCDP(e.Ctx, chromedp.Evaluate(js, &flag)); err != nil {
		return false, err
	}
	return flag, nil
}

// inputTextViaJS 通过原生 JS 给元素赋值，并触发 React 友好的 input/change 事件。
//
// 关键点：必须用 Object.getOwnPropertyDescriptor(HTMLInputElement.prototype,
// 'value').set.call(el, v)，不能直接 el.value=v。后者会被 React 的 prototype
// getter 屏蔽（React 把 input value 改写为受控字段），从而 onChange 监听器
// 拿不到通知。原生 setter 才是 React 唯一认的"用户输入"信号。
//
// 验证码/动态注入的输入框常被包在 Shadow DOM 或同源
// iframe 内,顶层 document.querySelector 找不到 → 2002 action failed。
// 增加 deepSearch 路径: 递归穿透 open ShadowRoot + 同源 iframe 的 contentDocument。
// (跨源 iframe 仍需靠 caller 用 frame 切换或 wait,本路径不破跨源安全限制)
func inputTextViaJS(e *PageEntry, sel, text string, clearField bool) (any, error) {
	js := fmt.Sprintf(`(()=>{
function findDeep(root, sel){
  try{
    const el = root.querySelector(sel);
    if(el) return el;
    // Shadow DOM 递归
    const all = root.querySelectorAll('*');
    for(const n of all){
      if(n.shadowRoot){
        const r = findDeep(n.shadowRoot, sel);
        if(r) return r;
      }
    }
    // 同源 iframe 递归
    const frames = root.querySelectorAll('iframe');
    for(const f of frames){
      try{
        const doc = f.contentDocument;
        if(!doc) continue;
        const r = findDeep(doc, sel);
        if(r) return r;
      }catch(e){ /* 跨源 iframe 跳过 */ }
    }
  }catch(e){}
  return null;
}
const el = findDeep(document, %q);
if(!el)return {ok:false,reason:'not found'};
const tag=el.tagName;
const proto=tag==='TEXTAREA'?HTMLTextAreaElement.prototype:HTMLInputElement.prototype;
const desc=Object.getOwnPropertyDescriptor(proto,'value');
const set=desc&&desc.set?desc.set:function(e,v){e.value=v;};
if(%t){
  set.call(el,'');
  el.dispatchEvent(new Event('input',{bubbles:true}));
}
set.call(el,%q);
el.dispatchEvent(new Event('input',{bubbles:true}));
el.dispatchEvent(new Event('change',{bubbles:true}));
return {ok:true,value:el.value,tag:tag.toLowerCase()};
})()`, sel, clearField, text)
	var out map[string]any
	if err := runCDP(e.Ctx, chromedp.Evaluate(js, &out)); err != nil {
		return nil, wrapAction(err)
	}
	if ok, _ := out["ok"].(bool); !ok {
		reason, _ := out["reason"].(string)
		return nil, fmt.Errorf("%w: %s", ErrActionFailed, reason)
	}
	return map[string]any{"selector": sel, "text": text, "clear": clearField, "mode": "js", "applied_value": out["value"]}, nil
}

// waitForSelectorViaJS 在 actInputText 真正赋值前,先用 polling 等 selector 出现。
//
// 历史 BUG-INPUT-CAPTCHA-WAIT: 验证码输入框 / SPA 懒加载表单
// 经常是异步注入的,直接 querySelector 拿到 null。给 caller 一个 wait_ms 旋钮,
// 在 JS 端用 setTimeout 轮询,首次出现即返回(<=waitMS)。匹配 inputTextViaJS
// 的 deepSearch 语义(穿透 ShadowRoot + 同源 iframe),不要让 caller 再写
// 重复的 wait_for 脚本。失败时(超时)只记日志,不阻断后续 input_text 流程
// (caller 通常自己已经知道要 retry)。
func waitForSelectorViaJS(e *PageEntry, sel string, waitMS int) {
	js := fmt.Sprintf(`(()=>new Promise((resolve)=>{
function find(root,s){
  try{
    const el=root.querySelector(s);
    if(el)return el;
    const all=root.querySelectorAll('*');
    for(const n of all){
      if(n.shadowRoot){const r=find(n.shadowRoot,s);if(r)return r;}
    }
    const fs=root.querySelectorAll('iframe');
    for(const f of fs){
      try{const d=f.contentDocument;if(!d)continue;const r=find(d,s);if(r)return r;}catch(e){}
    }
  }catch(e){}
  return null;
}
const deadline=Date.now()+%d;
(function poll(){
  if(find(document,%q))return resolve(true);
  if(Date.now()>=deadline)return resolve(false);
  setTimeout(poll,80);
})();
}))()`, waitMS, sel)
	var out bool
	_ = runCDP(e.Ctx, chromedp.Evaluate(js, &out))
}

// waitInputStableViaJS 赋值后等 input value 与期望值稳定一致(应对 React 受控
// 组件 onChange→setState→re-render 链路有几 ms 延迟的场景)。
//
// 历史 2026-08-31 辩论比赛测试报告 §3.2: React 受控 input + 立即 click submit,
// onChange 触发的 setState 还没 commit 就被 submit 读取,导致表单 state 落后。
// 该函数在 JS 端 polling el.value === expectedValue,最多等 stableMS ms;
// 提前一致就立刻返回,不阻断后续操作。失败时(超时)只记日志,不影响
// actInputText 的返回值(调用方通常已经知道可能要 retry)。
//
// 注意:对 use_js=false (chromedp.SendKeys) 路径同样生效——SendKeys 内部已经
// 会等受控 input 稳定,但本函数再补一道稳定检查,避免 SendKeys 完成后
// caller 立即 click 时的 state 半同步问题。
func waitInputStableViaJS(e *PageEntry, sel, expected string, stableMS int) {
	if stableMS <= 0 {
		return
	}
	js := fmt.Sprintf(`(()=>new Promise((resolve)=>{
function find(root,s){
  try{
    const el=root.querySelector(s);
    if(el)return el;
    const all=root.querySelectorAll('*');
    for(const n of all){
      if(n.shadowRoot){const r=find(n.shadowRoot,s);if(r)return r;}
    }
    const fs=root.querySelectorAll('iframe');
    for(const f of fs){
      try{const d=f.contentDocument;if(!d)continue;const r=find(d,s);if(r)return r;}catch(e){}
    }
  }catch(e){}
  return null;
}
const expected=%q;
const deadline=Date.now()+%d;
let stableCount=0;
let lastVal=null;
(function poll(){
  const el=find(document,%q);
  if(!el){if(Date.now()>=deadline)return resolve(false);return setTimeout(poll,50);}
  const v=el.value||'';
  if(v===expected){
    stableCount++;
    // 连续两帧一致视为稳定,避免单次 flicker 假阳性
    if(stableCount>=2)return resolve(true);
  }else{
    stableCount=0;
    lastVal=v;
  }
  if(Date.now()>=deadline)return resolve(false);
  setTimeout(poll,50);
})();
}))()`, expected, stableMS, sel)
	var out bool
	_ = runCDP(e.Ctx, chromedp.Evaluate(js, &out))
}

func actUploadFile(e *PageEntry, p map[string]any) (any, error) {
	sel, err := pStrReq(p, "selector")
	if err != nil {
		return nil, err
	}

	// 优先支持 file_paths 数组；兼容旧版 file_path 字符串
	var files []string
	if raw, ok := p["file_paths"]; ok && raw != nil {
		switch v := raw.(type) {
		case []any:
			for _, item := range v {
				s, ok := item.(string)
				if !ok {
					return nil, fmt.Errorf("%w: file_paths must be a string array", ErrInvalidParam)
				}
				files = append(files, s)
			}
		case []string:
			files = append(files, v...)
		}
	}
	if len(files) == 0 {
		file, err := pStrReq(p, "file_path")
		if err != nil {
			return nil, err
		}
		files = append(files, file)
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("%w: file_path or file_paths is required", ErrInvalidParam)
	}
	if err := runCDP(e.Ctx, chromedp.SetUploadFiles(sel, files, chromedp.ByQuery)); err != nil {
		return nil, wrapAction(err)
	}
	return map[string]any{"selector": sel, "file_paths": files, "count": len(files)}, nil
}

// actClearInput 清空输入框/可编辑区域的内容。select/checkbox 不适用。
func actClearInput(e *PageEntry, p map[string]any) (any, error) {
	sel, err := pStrReq(p, "selector")
	if err != nil {
		return nil, err
	}
	if err := runCDP(e.Ctx, chromedp.Clear(sel, chromedp.ByQuery)); err != nil {
		return nil, wrapAction(err)
	}
	return map[string]any{"selector": sel, "cleared": true}, nil
}

// selectOptionPayloadJSON 序列化 select_option 的 option 匹配条件。
// nil slice 必须输出 [] 而非 null —— 注入页面的 JS 直接调用
// payload.values.includes(...),null 会抛
// "TypeError: Cannot read properties of null (reading 'includes')"
// (历史 bug: {"value":"200"} 单值调用即触发,
// texts/indices 为 nil)。
func selectOptionPayloadJSON(values []string, texts []string, indices []int) string {
	if values == nil {
		values = []string{}
	}
	if texts == nil {
		texts = []string{}
	}
	if indices == nil {
		indices = []int{}
	}
	payload, _ := json.Marshal(map[string]any{
		"values":  values,
		"texts":   texts,
		"indices": indices,
	})
	return string(payload)
}

// actSelectOption 选中 <select> 里的 option。value 支持按 value/text/index。
//
//	params: {"selector":"#city","value":"Shanghai"}
//	params: {"selector":"#city","text":"上海"}
//	params: {"selector":"#city","index":2}
//	params: {"selector":"#city","values":["a","b"]}  // 多选
//	params: {"selector":"#city","value":"Shanghai","wait_stable":false}
//	  wait_stable (bool, 默认 true): 选中后等待 DOM 稳定(最多 3s)再返回。
//
// 对「先选用户、再异步填充模型选项」的 React
//
//	联动下拉,select_option 多次返回 2002 context deadline exceeded(即使
//	客户端超时放宽至 100s),且超时后目标 value 未被设置(疑 React 重渲染
//	冲刷)。wait_stable=false 跳过稳定等待,立刻返回已设置结果,让 caller
//	自行决定后续策略(如 eval_js 验证)。
func actSelectOption(e *PageEntry, p map[string]any) (any, error) {
	sel, err := pStrReq(p, "selector")
	if err != nil {
		return nil, err
	}
	// 收集 values / texts / indices（先做参数校验，再做 CDP 调用）
	var values []string
	if raw, ok := p["values"]; ok && raw != nil {
		switch v := raw.(type) {
		case []any:
			for _, x := range v {
				if s, ok := x.(string); ok {
					values = append(values, s)
				}
			}
		case []string:
			values = append(values, v...)
		}
	}
	if v, ok := pStr(p, "value"); ok && v != "" {
		values = append(values, v)
	}
	var texts []string
	if v, ok := pStr(p, "text"); ok && v != "" {
		texts = append(texts, v)
	}
	var indices []int
	if raw, ok := p["indices"]; ok && raw != nil {
		switch v := raw.(type) {
		case []any:
			for _, x := range v {
				switch n := x.(type) {
				case float64:
					indices = append(indices, int(n))
				case int:
					indices = append(indices, n)
				}
			}
		case []int:
			indices = append(indices, v...)
		case int:
			indices = append(indices, v)
		}
	}
	if idx, ok := p["index"]; ok {
		switch n := idx.(type) {
		case float64:
			indices = append(indices, int(n))
		case int:
			indices = append(indices, n)
		}
	}

	if len(values) == 0 && len(texts) == 0 && len(indices) == 0 {
		return nil, fmt.Errorf("%w: one of value/values/text/indices/index is required", ErrInvalidParam)
	}

	// wait_stable: 默认 true。false 时跳过稳定等待,立刻返回已设置结果。
	waitStable := true
	if v, ok := p["wait_stable"]; ok {
		if b, ok := v.(bool); ok {
			waitStable = b
		}
	}

	if err := runCDP(e.Ctx, chromedp.WaitVisible(sel, chromedp.ByQuery)); err != nil {
		return nil, wrapAction(err)
	}

	payload := selectOptionPayloadJSON(values, texts, indices)
	// 稳定等待策略:
	//   - 选中后记录当前 DOM 子树快照(outerHTML 长度 + 子节点数 + 选中态),
	//     每 150ms 重采一次,连续两次一致视为稳定。
	//   - 最多等 3s(远低于 page_timeout_seconds 默认 60s),超时即返回当前
	//     已设置结果 + stable:false 标记,避免把整次 action 拖到 2002。
	//   - wait_stable=false 时跳过等待,直接返回选中结果。
	stableJS := ""
	if waitStable {
		stableJS = `
const _snap=()=>{const h=el.outerHTML;const selCount=el.querySelectorAll('option:checked').length;return [h.length,el.children.length,selCount].join(',');};
let _prev=null,_stableCount=0,_deadline=Date.now()+3000;
(function waitStable(){
  const s=_snap();
  if(s===_prev){_stableCount++;}else{_stableCount=0;_prev=s;}
  if(_stableCount>=2||Date.now()>=_deadline)return;
  setTimeout(waitStable,150);
})();
const _stableAt=Date.now();`
	}
	js := fmt.Sprintf(`(()=>{const el=document.querySelector(%q);if(!el||el.tagName!=='SELECT')return {ok:false,reason:'not a select'};const payload=%s;
const set=[];el.querySelectorAll('option').forEach((o,i)=>{if(payload.values.includes(o.value)||payload.texts.includes(o.text)||payload.indices.includes(i))set.push(o);});
if(!set.length)return {ok:false,reason:'no matching option',total:el.options.length};
set.forEach(o=>{o.selected=true;});
el.dispatchEvent(new Event('input',{bubbles:true}));el.dispatchEvent(new Event('change',{bubbles:true}));
%s
return {ok:true,selected:set.map(o=>({value:o.value,text:o.text,index:o.index})),total:el.options.length,wait_stable:%t};})()`,
		sel, string(payload), stableJS, waitStable)
	var out map[string]any
	if err := runCDP(e.Ctx, chromedp.Evaluate(js, &out)); err != nil {
		return nil, wrapAction(err)
	}
	if ok, _ := out["ok"].(bool); !ok {
		reason, _ := out["reason"].(string)
		return nil, fmt.Errorf("%w: %s", ErrActionFailed, reason)
	}
	return out, nil
}

// actDrag 把 source 元素拖到 target 元素上。支持自定义 dataTransfer payload。
//
//	params: {"from":"#a","to":"#b"}
//	params: {"from":"#a","to":"#b","drop_effect":"move","data":{"text/plain":"hello"}}
func actDrag(e *PageEntry, p map[string]any) (any, error) {
	from, err := pStrReq(p, "from")
	if err != nil {
		return nil, err
	}
	to, err := pStrReq(p, "to")
	if err != nil {
		return nil, err
	}
	dropEffect, _ := pStr(p, "drop_effect")
	if dropEffect == "" {
		dropEffect = "move"
	}
	dataPairs := make([][]string, 0)
	if raw, ok := p["data"]; ok && raw != nil {
		if m, ok := raw.(map[string]any); ok {
			for k, v := range m {
				dataPairs = append(dataPairs, []string{k, fmt.Sprintf("%v", v)})
			}
		}
	}
	payload := []byte("[]")
	if len(dataPairs) > 0 {
		payload, _ = json.Marshal(dataPairs)
	}
	js := fmt.Sprintf(`(()=>{const a=document.querySelector(%q);const b=document.querySelector(%q);if(!a||!b)return {ok:false,reason:'selector not found'};
const dt=new DataTransfer();const payload=%s;for(const p of payload){try{dt.setData(p[0],p[1]);}catch(e){}};
const fire=(el,type,opts)=>{const r=el.getBoundingClientRect();const cx=r.left+r.width/2;const cy=r.top+r.height/2;const ev=new DragEvent(type,{bubbles:true,cancelable:true,clientX:cx,clientY:cy,dataTransfer:dt});el.dispatchEvent(ev);};
fire(a,'dragstart',null);fire(b,'dragenter',null);fire(b,'dragover',null);fire(b,'drop',null);fire(a,'dragend',null);
return {ok:true,drop_effect:%q};})()`, from, to, string(payload), dropEffect)
	var out map[string]any
	if err := runCDP(e.Ctx, chromedp.Evaluate(js, &out)); err != nil {
		return nil, wrapAction(err)
	}
	if ok, _ := out["ok"].(bool); !ok {
		reason, _ := out["reason"].(string)
		return nil, fmt.Errorf("%w: %s", ErrActionFailed, reason)
	}
	return out, nil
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

// actCloseTab 主动关闭当前标签页（CDP 层级），调用方应随后在 dispatcher
// 同步从 page_manager 移除。返回关闭前 page 的 url/title 供日志。
func actCloseTab(e *PageEntry, _ map[string]any) (any, error) {
	url := e.LastURL
	title := e.Title
	err := runCDP(e.Ctx, chromedp.ActionFunc(func(ctx context.Context) error {
		return page.Close().Do(ctx)
	}))
	if err != nil {
		return nil, wrapAction(err)
	}
	e.setPageState(PageStateClosed)
	return map[string]any{"closed": true, "url": url, "title": title}, nil
}

func actNavigate(e *PageEntry, p map[string]any) (any, error) {
	url, err := pStrReq(p, "url")
	if err != nil {
		return nil, err
	}
	e.LastURL = url
	// navigate 到长 URL / 首次加载 React 路由时偶发
	// context deadline exceeded。可选 wait_ms 给调用方一个显式等待入口;
	// 默认仍走 e.Ctx(由 page_timeout_seconds 控制)。
	cdpCtx := e.Ctx
	if v, ok := pNum(p, "wait_ms"); ok && v > 0 {
		var cancel context.CancelFunc
		cdpCtx, cancel = context.WithTimeout(e.Ctx, time.Duration(v)*time.Millisecond)
		defer cancel()
	}
	// 记录导航前的地址：用于判断「导航是否真的提交了」。
	prevURL := ""
	_ = runCDP(e.Ctx, chromedp.Location(&prevURL))
	if err := runCDP(cdpCtx, chromedp.Navigate(url)); err != nil {
		// load 事件超时 ≠ 页面打不开：主文档可能早已提交（某个第三方资源
		// 连接挂起）。回落探测一次，文档已提交就按成功返回。
		if isCtxExpiry(err) {
			probeCtx, cancelProbe := context.WithTimeout(e.Ctx, navigateProbeTimeout)
			defer cancelProbe()
			var title, current string
			readyState, currentURL, hasRoot, probeErr := probeDocumentState(probeCtx, &title, &current)
			if probeErr == nil && navCommitted(readyState, hasRoot, currentURL) && currentURL != prevURL {
				return map[string]any{
					"url":          url,
					"load_timeout": true,
					"ready_state":  readyState,
				}, nil
			}
		}
		return nil, wrapAction(err)
	}
	return map[string]any{"url": url}, nil
}

// actSearchWeb 执行搜索引擎检索，返回结构化结果（标题/URL/摘要）。
//
// 2026-09-11 工具使用报告（UseReport/工具使用问题报告_20260911_搜索能力内聚与结果提取质量.md）：
// 原 gwdt_search.sh 检索方案存在三个问题——(1) bing 对长中文查询返回泛化词条、
// 且按整页文本截取导致结果漂移；(2) baidu 触发安全验证时无检测、直接返回空结果；
// (3) 导航/等待/提取链路由调用方脚本维护，脆弱且重复。本 action 将检索链路内聚到
// 工具内部：构造 URL → 导航(wait_ms) → 结构化提取(#b_results / #content_left)
// → 验证码检测(安全验证/robot 关键词) → 返回 JSON。
//
// params:
//
//	engine:      "bing"(默认) | "baidu"
//	query:       必填，搜索关键词
//	wait_ms:     导航等待毫秒，默认 10000
//	max_results: 最多返回条数，默认 8，上限 20
//
// 返回:
//
//	{engine, query, status:"ok"|"verify"|"no_results", verify_text, results:[{title,url,snippet}]}
func actSearchWeb(e *PageEntry, p map[string]any) (any, error) {
	query, err := pStrReq(p, "query")
	if err != nil {
		return nil, err
	}
	engine := "bing"
	if v, ok := pStr(p, "engine"); ok && v != "" {
		engine = strings.ToLower(v)
	}
	if engine != "bing" && engine != "baidu" {
		return nil, fmt.Errorf("%w: params.engine must be bing or baidu", ErrInvalidParam)
	}
	waitMS := 10000.0
	if v, ok := pNum(p, "wait_ms"); ok && v > 0 {
		waitMS = v
	}
	maxResults := 8
	if v, ok := pNum(p, "max_results"); ok && v > 0 {
		maxResults = int(v)
		if maxResults > 20 {
			maxResults = 20
		}
	}

	q := url.QueryEscape(query)
	var target string
	if engine == "baidu" {
		target = "https://www.baidu.com/s?wd=" + q + "&ie=utf-8"
	} else {
		target = "https://cn.bing.com/search?q=" + q + "&mkt=zh-CN&setlang=zh-CN"
	}

	// 1) 导航（wait_ms 控制 CDP 上下文预算）
	cdpCtx := e.Ctx
	var cancel context.CancelFunc
	cdpCtx, cancel = context.WithTimeout(e.Ctx, time.Duration(waitMS)*time.Millisecond)
	defer cancel()
	if err := runCDP(cdpCtx, chromedp.Navigate(target)); err != nil {
		return nil, wrapAction(err)
	}

	// 2) 等待渲染稳定后再提取
	time.Sleep(1500 * time.Millisecond)

	// 3) 结构化提取 + 验证码检测（JS 一次性完成，返回 JSON 字符串）
	extractJS := `(()=>{
	  const bodyTxt=(document.body&&document.body.innerText)||'';
	  const isVerify=/安全验证|请完成下方验证|输入验证码|验证失败|unusual traffic|robot/i.test(bodyTxt.slice(0,800));
	  const out=[];
	  const host=location.hostname;
	  if(host.indexOf('bing')>=0){
	    document.querySelectorAll('#b_results > li.b_algo').forEach(li=>{
	      const a=li.querySelector('h2 a');
	      if(!a) return;
	      const s=li.querySelector('.b_caption p, .b_lineclamp2, p');
	      out.push({title:(a.innerText||'').trim().slice(0,150),url:a.href,snippet:(s?s.innerText:'').trim().slice(0,240)});
	    });
	  } else if(host.indexOf('baidu')>=0){
	    document.querySelectorAll('#content_left .result, #content_left .c-container').forEach(el=>{
	      const a=el.querySelector('h3 a');
	      if(!a) return;
	      const s=el.querySelector('.c-abstract, .content-right_8Zs40');
	      out.push({title:(a.innerText||'').trim().slice(0,150),url:a.href,snippet:(s?s.innerText:'').trim().slice(0,240)});
	    });
	  } else {
	    document.querySelectorAll('a').forEach(a=>{
	      if(out.length>=30) return;
	      const t=(a.innerText||'').trim();
	      if(t.length>=10) out.push({title:t.slice(0,150),url:a.href,snippet:''});
	    });
	  }
	  return JSON.stringify({status:isVerify?'verify':'ok',results:out});
	})()`

	var raw *runtime.RemoteObject
	var exc *runtime.ExceptionDetails
	evalErr := runCDP(e.Ctx, chromedp.ActionFunc(func(ctx context.Context) error {
		var inner error
		raw, exc, inner = runtime.Evaluate(extractJS).WithReturnByValue(true).Do(ctx)
		return inner
	}))
	if evalErr != nil {
		return nil, wrapAction(evalErr)
	}
	if exc != nil {
		return nil, fmt.Errorf("%w: %s", ErrActionFailed, exc.Exception.Description)
	}
	if raw == nil {
		return nil, fmt.Errorf("%w: empty remote object", ErrActionFailed)
	}
	strVal := convertRemoteObject(raw)
	jsonStr, ok := strVal.(string)
	if !ok {
		return nil, fmt.Errorf("%w: unexpected extract result type %T", ErrActionFailed, strVal)
	}

	var parsed struct {
		Status  string `json:"status"`
		Results []struct {
			Title   string `json:"title"`
			URL     string `json:"url"`
			Snippet string `json:"snippet"`
		} `json:"results"`
	}
	if err := json.Unmarshal([]byte(jsonStr), &parsed); err != nil {
		return nil, fmt.Errorf("%w: parse extract result: %v", ErrActionFailed, err)
	}
	if len(parsed.Results) > maxResults {
		parsed.Results = parsed.Results[:maxResults]
	}
	if parsed.Status != "verify" && len(parsed.Results) == 0 {
		parsed.Status = "no_results"
	}
	verifyText := ""
	if parsed.Status == "verify" {
		verifyText = "搜索引擎安全验证页（滑块/验证码），建议稍后重试或更换引擎"
	}
	return map[string]any{
		"engine":      engine,
		"query":       query,
		"status":      parsed.Status,
		"verify_text": verifyText,
		"results":     parsed.Results,
	}, nil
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

// actEvalJS 在页面上下文执行 JS 表达式并返回序列化的结果。
//
// 设计要点（与历史 BUG 对齐）：
//   - 同时支持 params.expression（优先）和 params.script（兼容旧调用）。
//   - 所有路径统一走 CDP Runtime.evaluate + WithReturnByValue(true)，返回结果
//     严格按 remoteObject.Type 分支处理（convertRemoteObject）：
//   - string → 返回 Value 字符串（不再误序列化为 {}，修复 BUG-EVAL-PROMISE）
//   - number/boolean → 转为 float64/bool
//   - undefined → nil
//   - object 且 subtype=="null" → nil
//   - 其它 object → json.Unmarshal(remoteObject.Value) 还原为 Go 类型
//   - params.await_promise=true 时额外启用 awaitPromise=true 等待 Promise resolve。
//   - params.script 是按"多语句脚本"语义接收的；当 usedScript 时，自动包装为
//     `(async()=>{ ... })()` 以支持 top-level await（修复 BUG-EVAL-TOP-LEVEL-AWAIT）。
//   - 长表达式/包含特殊字符(\/\"\n/控制字符)时，强烈建议使用 params.expression_b64 /
//     params.script_b64：服务端会先 base64 解码得到原始 JS 再执行。完全绕过 JSON body
//     转义对反斜杠/引号/换行的歧义。优先级：expression > expression_b64 > script > script_b64。
//     （修复 BUG-EVAL-JSON-ESCAPE）
//
// BUG-R82-P1-NEW: 此前 await_promise=false 路径走 chromedp.Evaluate
// 反射，对 string / number / boolean 原始值会错误序列化为 {}（chromedp 反射把
// RemoteObject.Value 当对象反序列化，原始类型走 default 分支丢信息）。修复：统一走
// CDP Runtime.evaluate + WithReturnByValue(true) + convertRemoteObject，按 Type 分支
// 正确还原。
func actEvalJS(e *PageEntry, p map[string]any) (any, error) {
	expression, usedScript, err := resolveEvalJSExpression(p)
	if err != nil {
		return nil, err
	}
	awaitPromise := false
	if v, ok := p["await_promise"]; ok {
		if b, ok := v.(bool); ok {
			awaitPromise = b
		}
	}

	// script 字段若包含 top-level await，必须包成 async IIFE。
	if usedScript {
		expression = "(async()=>{\n" + expression + "\n})()"
	}

	// 统一走 CDP Runtime.evaluate + WithReturnByValue(true)，由 convertRemoteObject
	// 按 RemoteObject.Type 分支正确还原 string/number/boolean/object，避免 chromedp.Evaluate
	// 反射路径对原始类型错误序列化为 {}。
	expArg := runtime.Evaluate(expression).WithReturnByValue(true)
	if awaitPromise {
		expArg = expArg.WithAwaitPromise(true)
	}

	// 可选 timeout_ms：覆盖默认的 page_timeout_seconds 软超时。
	// 报告（2026-09-02 UseReport/测试工具使用报告）核心痛点：高频轮询等待
	// 场景（如 driver 等 chatBtnOK.disabled==false 时的循环 eval_js），
	// 默认 page_timeout_seconds=60s 不足以覆盖长链路；驱动侧 ReadTimeout
	// 一旦先到（如 30s）就会让整个批次崩溃。把超时决策权交给 caller，
	// 长轮询场景可显式传 timeout_ms=120000（2002），eval_js 内部给单次
	// Runtime.evaluate 套一个独立 ctx；超时即返回 ErrActionFailed，
	// 与 click/wait 的 timeout_ms 行为一致。<=0 或缺省 → 走 e.Ctx 既有预算。
	evalCtx := e.Ctx
	if v, ok := pNum(p, "timeout_ms"); ok && v > 0 {
		var cancel context.CancelFunc
		evalCtx, cancel = context.WithTimeout(e.Ctx, time.Duration(v)*time.Millisecond)
		defer cancel()
	}

	var (
		remote  *runtime.RemoteObject
		exc     *runtime.ExceptionDetails
		evalErr error
	)
	evalErr = runCDP(evalCtx, chromedp.ActionFunc(func(ctx context.Context) error {
		var inner error
		remote, exc, inner = expArg.Do(ctx)
		return inner
	}))
	if evalErr != nil {
		return nil, wrapAction(evalErr)
	}
	if exc != nil {
		return nil, fmt.Errorf("%w: %s", ErrActionFailed, exc.Exception.Description)
	}
	if remote == nil {
		return nil, fmt.Errorf("%w: empty remote object", ErrActionFailed)
	}
	return convertRemoteObject(remote), nil
}

// convertRemoteObject 把 CDP Runtime.RemoteObject 转成 Go 端可 JSON 序列化的值。
//
// 历史 BUG-EVAL-PROMISE 根因：原实现用 chromedp.Evaluate 反射任意对象时，
// 对 string 类型的 Promise resolve 值错误地走 default 分支，把 Value 的 JSON
// 字符串（如 "\"hello\""）当作空对象处理 → 始终返回 {}。修复：显式按 Type
// 分支，string/number/boolean 直接返回原始值；object 走 Value 反序列化。
//
// resolveEvalJSExpression 从 params 中按优先级取出 JS 源文本：
//  1. expression         (string,明文)  — 旧路径
//  2. expression_b64     (string,base64) — 新路径,适合长表达式/含特殊字符
//  3. script             (string,明文)  — 兼容旧调用
//  4. script_b64         (string,base64) — 同 (2),但走 script 字段语义
//
// 历史 BUG-EVAL-JSON-ESCAPE: 长 eval_js payload 包含
// 反斜杠/引号/换行/控制字符时,客户端手动构造 JSON body 容易因转义失误触发
// 1000 invalid JSON body;改用 base64 即可彻底回避。返回 (expression, usedScript)，
// usedScript=true 表示调用方传入的是 script / script_b64,用于 await_promise
// 自动包装 async IIFE 的判定。
func resolveEvalJSExpression(p map[string]any) (string, bool, error) {
	if v, ok := p["expression"]; ok {
		s, ok := v.(string)
		if !ok {
			return "", false, fmt.Errorf("%w: params.expression must be string", ErrInvalidParam)
		}
		return s, false, nil
	}
	if v, ok := p["expression_b64"]; ok {
		s, ok := v.(string)
		if !ok {
			return "", false, fmt.Errorf("%w: params.expression_b64 must be string", ErrInvalidParam)
		}
		raw, err := base64.StdEncoding.DecodeString(s)
		if err != nil {
			// 兼容 URL-safe / 缺 padding
			raw, err2 := base64.RawStdEncoding.DecodeString(s)
			if err2 != nil {
				return "", false, fmt.Errorf("%w: expression_b64 base64 decode failed: %v", ErrInvalidParam, err)
			}
			return string(raw), false, nil
		}
		return string(raw), false, nil
	}
	if v, ok := p["script"]; ok {
		s, ok := v.(string)
		if !ok {
			return "", false, fmt.Errorf("%w: params.script must be string", ErrInvalidParam)
		}
		return s, true, nil
	}
	if v, ok := p["script_b64"]; ok {
		s, ok := v.(string)
		if !ok {
			return "", false, fmt.Errorf("%w: params.script_b64 must be string", ErrInvalidParam)
		}
		raw, err := base64.StdEncoding.DecodeString(s)
		if err != nil {
			raw, err2 := base64.RawStdEncoding.DecodeString(s)
			if err2 != nil {
				return "", false, fmt.Errorf("%w: script_b64 base64 decode failed: %v", ErrInvalidParam, err)
			}
			return string(raw), true, nil
		}
		return string(raw), true, nil
	}
	return "", false, fmt.Errorf("%w: params.expression (or expression_b64 / script / script_b64) is required", ErrInvalidParam)
}

func convertRemoteObject(ro *runtime.RemoteObject) any {
	if ro == nil {
		return nil
	}
	switch ro.Type {
	case runtime.TypeUndefined:
		return nil
	case runtime.TypeString:
		// Value 字段是带引号的 JSON 字符串（如 `"hello"`），用 Unmarshal 还原
		// 比 strip 引号更安全（能正确处理转义）。
		var s string
		if err := json.Unmarshal(ro.Value, &s); err == nil {
			return s
		}
		// 兜底：把 Value 当作裸字符串返回
		return string(ro.Value)
	case runtime.TypeNumber:
		var f float64
		if err := json.Unmarshal(ro.Value, &f); err == nil {
			return f
		}
		return float64(0)
	case runtime.TypeBoolean:
		var b bool
		if err := json.Unmarshal(ro.Value, &b); err == nil {
			return b
		}
		return false
	case runtime.TypeObject:
		if ro.Subtype == runtime.SubtypeNull {
			return nil
		}
		// 空 Value（多半是 unserializable）时用 Description 兜底
		if len(ro.Value) == 0 {
			if ro.Description != "" {
				return ro.Description
			}
			return nil
		}
		var out any
		if err := json.Unmarshal(ro.Value, &out); err == nil {
			return out
		}
		// 兜底：原样返回字符串，避免丢信息
		return string(ro.Value)
	case runtime.TypeSymbol, runtime.TypeBigint, runtime.TypeFunction:
		// 不可 JSON 序列化的值：返回 description
		if ro.Description != "" {
			return ro.Description
		}
		return nil
	}
	return nil
}

// actAddScript installs a script via Page.addScriptToEvaluateOnNewDocument,
// so it runs before every navigation's first script. Returns the CDP
// identifier so the Agent can later remove / replace it (currently no
// remove action — but the id is useful for debugging).
//
// Use this for anti-detection tweaks that need to survive reload:
//   - redefining navigator.webdriver
//   - fixing navigator.languages / navigator.plugins
//   - stubbing window.chrome.runtime
//
// This is the page-level companion to the startup flags added by
// defaultCreateCtx; on a freshly-minted page the same webdriver shim is
// already installed by the page_manager. Use add_script when you want to
// layer additional stealth on top, or when you adopted an existing tab.
// WSHookScript 返回 page_manager 常驻注入的 WebSocket 观察 hook 脚本原文,
// 供 Agent 通过 action=add_script 在接管的旧页面上手动补装(hook 幂等)。
func WSHookScript() string { return wsHookScript }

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

// actRemoveScript uninstalls a script previously installed by add_script,
// using its identifier. Mirrors CDP Page.removeScriptToEvaluateOnNewDocument.
//
// params:
//   - script_id (string, required) — the value returned by add_script
//     (caller stores it; close ChromePage also invalidates the id silently).
//
// Behaviour:
//   - The script no longer runs on subsequent navigations, but already
//     injected windows keep their hooks until reload (CDP semantics —
//     there's no "un-inject from current document" without page reload).
//   - If script_id is unknown, CDP returns "Invalid script id" and we
//     surface it as 2003 (CDP error) — Agent can decide to reload manually.
func actRemoveScript(e *PageEntry, p map[string]any) (any, error) {
	sid, err := pStrReq(p, "script_id")
	if err != nil {
		return nil, err
	}
	if err := runCDP(e.Ctx, page.RemoveScriptToEvaluateOnNewDocument(page.ScriptIdentifier(sid))); err != nil {
		return nil, wrapAction(err)
	}
	return map[string]any{"removed": sid}, nil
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

// actDeleteCookie 删除指定 cookie。允许按 (name + domain) 精确删除。
// 若 domain 留空，会尝试匹配任何 domain（CDP 限制：domain 必填，所以默认传当前 host）
func actDeleteCookie(e *PageEntry, p map[string]any) (any, error) {
	name, err := pStrReq(p, "name")
	if err != nil {
		return nil, err
	}
	domain, _ := pStr(p, "domain")
	if domain == "" {
		// 取当前 host 作为 domain
		var loc string
		if err := runCDP(e.Ctx, chromedp.Location(&loc)); err == nil {
			domain = loc
		}
	}
	cp := network.DeleteCookies(name)
	if domain != "" {
		cp = cp.WithDomain(domain)
	}
	if err := runCDP(e.Ctx, cp); err != nil {
		return nil, wrapAction(err)
	}
	return map[string]any{"name": name, "domain": domain}, nil
}

// actSetStorage 写入/批量写入 localStorage 或 sessionStorage。
// params: {"kind":"local|session","items":{"k1":"v1","k2":"v2"}}
// 或 params: {"kind":"local","key":"k","value":"v"}
func actSetStorage(e *PageEntry, p map[string]any) (any, error) {
	kind, _ := pStr(p, "kind")
	store := "localStorage"
	if kind == "session" {
		store = "sessionStorage"
	}

	var items map[string]any
	if raw, ok := p["items"]; ok && raw != nil {
		m, ok := raw.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%w: items must be an object {key:value}", ErrInvalidParam)
		}
		items = m
	} else if key, ok := pStr(p, "key"); ok && key != "" {
		val, _ := pStr(p, "value")
		items = map[string]any{key: val}
	} else {
		return nil, fmt.Errorf("%w: either items{} or key+value is required", ErrInvalidParam)
	}

	// 用 JSON 序列化把任意 value 安全塞进 JS
	payload, _ := json.Marshal(items)
	js := fmt.Sprintf(
		`(()=>{const s=%s;const items=%s;for(const k in items){s.setItem(k,String(items[k]));}const out={};for(let i=0;i<s.length;i++){const k=s.key(i);out[k]=s.getItem(k);}return out;})()`,
		store, string(payload))
	var out map[string]any
	if err := runCDP(e.Ctx, chromedp.Evaluate(js, &out)); err != nil {
		return nil, wrapAction(err)
	}
	return map[string]any{"kind": kind, "written": len(items), "snapshot": out}, nil
}

// actClearStorage 清空 localStorage 或 sessionStorage。可选 keys 仅清指定键。
func actClearStorage(e *PageEntry, p map[string]any) (any, error) {
	kind, _ := pStr(p, "kind")
	store := "localStorage"
	if kind == "session" {
		store = "sessionStorage"
	}

	var keys []string
	if raw, ok := p["keys"]; ok && raw != nil {
		switch v := raw.(type) {
		case []any:
			for _, item := range v {
				if s, ok := item.(string); ok {
					keys = append(keys, s)
				}
			}
		case []string:
			keys = append(keys, v...)
		case string:
			if v != "" {
				keys = strings.Split(v, ",")
				for i := range keys {
					keys[i] = strings.TrimSpace(keys[i])
				}
			}
		}
	}
	var js string
	if len(keys) > 0 {
		payload, _ := json.Marshal(keys)
		js = fmt.Sprintf(
			`(()=>{const s=%s;const ks=%s;ks.forEach(k=>s.removeItem(k));return {cleared:ks.length};})()`,
			store, string(payload))
	} else {
		js = fmt.Sprintf(`(()=>{const s=%s;s.clear();return {cleared:'all'};})()`, store)
	}
	var out map[string]any
	if err := runCDP(e.Ctx, chromedp.Evaluate(js, &out)); err != nil {
		return nil, wrapAction(err)
	}
	return map[string]any{"kind": kind, "result": out}, nil
}

// actSetViewport 调整浏览器视口大小（CSS 像素）。
// 通过 Emulation.setDeviceMetricsOverride 实现精确控制，同时影响截图分辨率。
func actSetViewport(e *PageEntry, p map[string]any) (any, error) {
	w, _ := pNum(p, "width")
	h, _ := pNum(p, "height")
	if w <= 0 || h <= 0 {
		return nil, fmt.Errorf("%w: width/height must be positive numbers", ErrInvalidParam)
	}
	deviceScale, _ := pNum(p, "device_scale_factor")
	if deviceScale <= 0 {
		deviceScale = 1
	}
	mobile, _ := p["mobile"].(bool)

	var out map[string]any
	err := runCDP(e.Ctx, chromedp.ActionFunc(func(ctx context.Context) error {
		if err := setDeviceMetricsOverride(ctx, int(w), int(h), deviceScale, mobile); err != nil {
			return err
		}
		// 回读实际生效的视口，调用方可以核对（此前 set_viewport 退化成
		// window.resizeTo，普通标签页里是 no-op，返回值却永远是请求值）。
		return chromedp.Evaluate(
			`({width:window.innerWidth,height:window.innerHeight,devicePixelRatio:window.devicePixelRatio})`, &out).Do(ctx)
	}))
	if err != nil {
		return nil, wrapAction(err)
	}
	return map[string]any{
		"width":               int(w),
		"height":              int(h),
		"device_scale_factor": deviceScale,
		"mobile":              mobile,
		"inner_width":         out["width"],
		"inner_height":        out["height"],
		"device_pixel_ratio":  out["devicePixelRatio"],
	}, nil
}

// actClearViewport 清除 set_viewport 设置的 Emulation 视口覆盖，回到窗口自身尺寸。
func actClearViewport(e *PageEntry, _ map[string]any) (any, error) {
	if err := runCDP(e.Ctx, chromedp.ActionFunc(func(ctx context.Context) error {
		return clearDeviceMetricsOverride(ctx)
	})); err != nil {
		return nil, wrapAction(err)
	}
	return map[string]any{"cleared": true}, nil
}

// setDeviceMetricsOverride 通过 CDP 原生 Emulation 域真正设置视口。
//
// 历史实现退化成 `window.resizeTo()` 的 JS 求值：普通标签页里 resizeTo 是 no-op
// （只有 script 打开的弹窗能改窗口大小），于是 set_viewport 返回成功但视口纹丝不动，
// 调用方按「已经设成 375 宽」去做响应式验证会得到错误结论。
func setDeviceMetricsOverride(ctx context.Context, w, h int, scale float64, mobile bool) error {
	return emulation.SetDeviceMetricsOverride(int64(w), int64(h), scale, mobile).Do(ctx)
}

// clearDeviceMetricsOverride 清除视口覆盖。
func clearDeviceMetricsOverride(ctx context.Context) error {
	return emulation.ClearDeviceMetricsOverride().Do(ctx)
}

func actScreenshot(e *PageEntry, p map[string]any) (any, error) {
	// Delegate to inspect-screenshot for code-reuse.
	data, err := DispatchInspect(e, "screenshot", p)
	if err != nil {
		return nil, wrapAction(err)
	}
	return data, nil
}

// actHeartbeat 轻量级心跳 action：在不触发副作用的前提下"触碰"页面，并把
// entry.LastUsedAt 通过 ControlPageHandler 入口处已有的刷新路径保持新鲜。
// 用于：
//   - 长会话对局期间，page 在 5 分钟内没有任何操作，
//     janitor 会按 chrome_idle_timeout_seconds=300 回收。把 heartbeat
//     调到 4 分钟一次即可保活。
//   - Agent 想探测一个 page_id 是否还活着（不会触发 chrome 行为）。
//
// 实现：执行一次只读 JS（document.title），不修改任何页面状态；同时依赖
// ControlPageHandler 的 LastUsedAt 刷新让 janitor 跳过该 entry。
func actHeartbeat(e *PageEntry, _ map[string]any) (any, error) {
	var title string
	if err := runCDP(e.Ctx, chromedp.Title(&title)); err != nil {
		return nil, wrapAction(err)
	}
	return map[string]any{
		"alive": true,
		"title": title,
		"url":   e.LastURL,
	}, nil
}

// wrapAction tags a chromedp error with our action error sentinel so the
// HTTP handler can map it to a code 2002 / 2001.
//
// Important: per-action context expiry (Canceled / DeadlineExceeded) is
// NOT a CDP disconnect. The CDP connection is still alive; the caller's
// per-action deadline just ran out. Mapping that to 2001 would have two
// bad effects: (1) the page entry would be marked disconnected and every
// subsequent call on the same page_id would fail-fast, (2) operators
// would see a misleading "CDP disconnected" message when the connection
// is fine.
func wrapAction(err error) error {
	if err == nil {
		return nil
	}
	if isCtxExpiry(err) {
		return fmt.Errorf("%w: %v", ErrActionFailed, err)
	}
	if errors.Is(err, ErrCDPDisconnected) || isTransportDisconnect(err) {
		return fmt.Errorf("%w: %v", ErrCDPDisconnected, err)
	}
	return fmt.Errorf("%w: %v", ErrActionFailed, err)
}
