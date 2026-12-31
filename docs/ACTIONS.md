# ACTIONS.md — Action 模块详解

> 本文档详细描述 `ControlChromePage` 支持的所有 action 的实现细节、参数规格与关键设计决策。

---

## 1. 分派入口

### 1.1 DispatchAction / DispatchActionWithCtx

```go
func DispatchActionWithCtx(ctx context.Context, e *PageEntry, action string, params map[string]any) (any, error)
```

关键设计：
- **actionMu 串行化**: 同一 page_id 上的并发请求自动排队，chromedp 在同一 context 上不支持并发 Run()
- **ctx 替换**: 用传入的超时 ctx 替换 `e.Ctx`，释放锁后恢复原始 ctx
- **超时保护**: handler 层设置 `page_timeout_seconds` 超时，超时后 cancel entry.Ctx 的硬超时为 2x

---

## 2. DOM 交互类

### 2.1 click

```json
{"action": "click", "params": {"selector": "#btn", "timeout_ms": 45000}}
```

- 使用 `chromedp.Click(selector, ByQuery)`
- **超时回落**: chromedp.Click 内部的 stable-wait 在 React SPA 上容易超时，自动回落到 `el.click()` JS 合成点击
- `timeout_ms` 可选，单独控制点击子 ctx 超时 (默认 45s)

### 2.2 human_click

```json
{"action": "human_click", "params": {"selector": "#btn"}}
```

- Bezier 曲线鼠标移动 (12 个控制点，随机 10-30ms 延迟)
- **视口校验**: 元素不在视口内时自动 `scrollIntoView`
- **elementFromPoint 校验**: 确认鼠标落点确实命中目标元素
- 返回 `viewport_checked` + `scrolled_into_view` 字段

### 2.3 right_click / double_click / hover

标准 DOM 操作，right_click 使用 CDP `input.DispatchMouseEvent`，hover 使用 JS mouseover 事件。

### 2.4 scroll / scroll_to

三种模式：
1. **selector** → `scrollIntoView({block:'center'})`
2. **use_wheel=true** → `WheelEvent` (被 SPA/手势框架识别)
3. **默认** → `window.scrollBy(dx, dy)`

---

## 3. 键盘类

### 3.1 key_press

```json
{"action": "key_press", "params": {"key": "Enter", "modifiers": ["ctrl"]}}
```

**特殊键映射**:

旧实现用 `chromedp.KeyEvent("Enter")`，在很多页面被当作字面字符输入。修复后：
- Enter/Tab/Escape/Backspace/Arrow* 等 20+ 特殊键走 CDP `Input.dispatchKeyEvent` 的 keyDown/keyUp
- 携带 `windowsVirtualKeyCode` + `nativeVirtualKeyCode`
- 未识别的键名仍走 `chromedp.KeyEvent` (字面字符路径)

modifier 支持: `ctrl/control/shift/alt/option/meta/cmd/command`，大小写不敏感。

### 3.2 press_sequence

```json
{"action": "press_sequence", "params": {"keys": "Tab Tab Enter"}}
```

- 支持空格分隔字符串 或 `["Control+A", "Delete"]` 数组
- 内联 modifier: `"Control+A"` 自动解析为 modifier=Ctrl + key=A
- 同样应用特殊键映射

---

## 4. 表单类

### 4.1 input_text

```json
{"action": "input_text", "params": {"selector": "#name", "text": "hello", "use_js": "true", "wait_ms": 5000}}
```

- **use_js 默认 "true"**: 直接走 JS 路径，通过 `Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set.call(el, v)` 绕过 React 受控组件
- **use_js="auto"**: 先检测 React/Vue，是则直接走 JS；否则先尝试 SendKeys (5s 超时)，失败回落 JS
- **use_js="false"**: 强制 SendKeys
- **wait_ms**: 等待 selector 出现 (异步注入的输入框，如验证码)
- **DeepSearch**: JS 路径支持穿透 Shadow DOM + 同源 iframe

### 4.2 human_input

```json
{"action": "human_input", "params": {"selector": "#search", "text": "hello world"}}
```

- 模拟人类打字：每字符 50-200ms 随机延迟
- 词边界 (每 5-10 字符) 额外暂停 200-500ms
- 使用 CDP `input.DispatchKeyEvent(KeyDown)` 逐字输入

### 4.3 select_option

```json
{"action": "select_option", "params": {"selector": "#city", "value": "Shanghai", "wait_stable": true}}
```

- 支持 `value/values/text/texts/index/indices` 多种匹配方式
- **wait_stable (默认 true)**: 选中后等待 DOM 稳定 (最多 3s)，应对 React 联动下拉
- **wait_stable=false**: 跳过稳定等待，立刻返回

### 4.4 clear_input / upload_file

- `clear_input`: `chromedp.Clear(selector)`
- `upload_file`: 支持 `file_paths` 数组 (多文件) 和旧版 `file_path` 单文件

---

## 5. 导航类

### 5.1 navigate / back / forward / reload

- `navigate` 支持 `wait_ms` 自定义超时
- `back/forward` 使用 `history.back()/forward()`
- `reload` 使用 `chromedp.Reload()`

### 5.2 new_tab / close_tab

- `new_tab`: `window.open(url, '_blank')`，新 Tab 自动被 SyncWithBrowser 收编
- `close_tab`: CDP `page.Close()`，handler 层随后从注册表移除

---

## 6. JS 执行类

### 6.1 eval_js

```json
{
  "action": "eval_js",
  "params": {
    "expression": "document.title",
    "await_promise": false
  }
}
```

**参数优先级**: `expression` > `expression_b64` > `script` > `script_b64`

- `expression`: 单行表达式，直接执行
- `script`: 多语句脚本，自动包装为 `(async()=>{...})()` 支持 top-level await
- `*_b64`: base64 编码版本，彻底回避 JSON 转义歧义
- `await_promise=true`: 启用 `awaitPromise=true` 等待 Promise resolve

**结果转换** (`convertRemoteObject`):
- string → 直接返回字符串 (不再误序列化为 `{}`)
- number → float64
- boolean → bool
- undefined/null → nil
- object → JSON 反序列化
- symbol/bigint/function → description 字符串

### 6.2 add_script / remove_script

- `add_script`: `Page.addScriptToEvaluateOnNewDocument`，返回 `script_id`
- `remove_script`: 按 `script_id` 移除，不再在后续导航中执行

---

## 7. Cookie / Storage 类

### 7.1 set_cookie / delete_cookie

```json
{"action": "set_cookie", "params": {"name": "token", "value": "abc", "domain": ".example.com"}}
```

- `set_cookie` 支持 domain/path/expires
- `delete_cookie` 需要 name + domain

### 7.2 set_storage / clear_storage

```json
{"action": "set_storage", "params": {"kind": "local", "items": {"key1": "val1"}}}
```

- `kind`: "local" 或 "session"
- `set_storage`: 支持 `items{}` 批量写 或 `key+value` 单条
- `clear_storage`: 支持 `keys[]` 按键清 或 全量清

---

## 8. 其它

### 8.1 set_viewport / clear_viewport

`set_viewport` 通过 CDP `Emulation.setDeviceMetricsOverride` 设置视口尺寸，`device_scale_factor`
和 `mobile` 都真实生效；返回请求值与回读的 `inner_width` / `inner_height` / `device_pixel_ratio`。
`clear_viewport` 调用 `Emulation.clearDeviceMetricsOverride` 复位。

历史实现退化成 `window.resizeTo()`（普通标签页里是 no-op），返回成功但视口不变，
响应式验证会得到错误结论——2026-12-21 已改为真正的 CDP 调用。

### 8.2 screenshot

委托给 `inspectScreenshot()`，支持 png/jpeg/full_page/selector/quality。

截图前会先 `Page.bringToFront()`：headless Chrome 里未激活的 tab 是 `hidden`，
不产生合成帧，viewport-only 的 `Page.captureScreenshot` 会一直等一帧
（实测 30~150s，且只有下一个截图请求到达才返回）。激活后截图稳定在几百毫秒。
`captureBeyondViewport` 的整页截图会强制重绘，所以整页截图原本就不受这个 bug 影响。

### 8.3 对话框（alert / confirm / prompt / beforeunload）

页面弹出的 JS 对话框由工具自动关闭，并记录到 `info=dialog`：

- `beforeunload` → 放行（`accept=true`），否则 `navigate` 会被取消；
- `alert` / `confirm` / `prompt` → 取消（`accept=false`），`confirm` 返回 `false`，不会替用户确认删除等危险操作。

不自动关闭的后果：Page 域启用时未处理的对话框会阻塞渲染进程主线程，该 tab 上所有后续命令
（`eval_js` / `click` / `screenshot` / `navigate` …）都会一直等到超时（实测每条 60s），
而对话框不会自己消失。需要「确定」语义时用 `eval_js` 覆盖 `window.confirm`。

### 8.4 heartbeat

```json
{"action": "heartbeat", "params": {}}
```

轻量保活：执行 `document.title` 只读操作，刷新 `LastUsedAt`，防止 Janitor 回收。
推荐在长对局中每 4 分钟调用一次。

### 8.5 wait / wait_for

- `wait`：`selector`（等到可见，`timeout_ms` 默认 10 s）或 `duration_ms`（固定等待）。
- `wait_for`（`chrome_wait_for.go`，**条件轮询**，与插件模式 `wait_for` 同一套条件词表）：`timeout_ms` 默认 30000、
  `poll_ms` 默认 500（下限 100）；条件字段至少一项，可平铺在 `params` 也可放进 `params.ready`：
  `ready_state`（`interactive`/`complete`）、`url_contains`、`text`、`selector`、`selector_visible`、
  `selector_absent`、`title_contains`、`title_not_match`（正则）、`challenge`。
- `challenge:true` = 页面不再处于人机挑战态：标题不匹配
  `just a moment|attention required|security check|access denied|verifying|checking your browser|unusual traffic|安全验证|访问验证|请完成验证|输入验证码|验证失败|人机验证|滑块验证|验证码|滑动验证`（≥ 0.9.2 补「验证码 / 滑动验证」），
  且页面里没有 `#challenge-form,#cf-challenge-running,.nc_wrapper,#captcha,.geetest_panel,.geetest_holder,#verify-form,.captcha-container`。
  常量与 `chrome_plugin_none_cdp/page_operation.js` 的 `CHALLENGE_TITLE/CHALLENGE_SELECTOR` 逐字一致（`chrome_wait_for_test.go` 断言）。
- 返回 `{matched:true,url,title,ready_state,waited_ms,failures:[]}`；超时 `2002`，`message` 带最后一次 `failures`。
  反爬站点导航后先 `wait_for {challenge:true}` 再等业务选择器；**只等待、不绕过**，仍停在挑战页按登录 / 验证码处理等人工。
- 实现是 `runtime.Evaluate` 轮询一个与插件 `check` 同源的 JS 谓词（`waitPredicateJS`），单测通过 `waitForProbe` 缝注入假序列。

---

## 9. 错误处理

### wrapAction() 错误分类

| 原始错误 | 映射 | 说明 |
|----------|------|------|
| ctx.Canceled / DeadlineExceeded | 2002 (ActionFailed) | action 超时，page 仍可用 |
| websocket: close / cdp: no targets | 2001 (CDPDisconnected) | 真正断线，标记 disconnected |
| 其它 | 2002 (ActionFailed) | 执行失败 |

关键设计：**ctx 超时 ≠ CDP 断线**。如果把超时误判为断线，后续所有调用都会 fail-fast。
