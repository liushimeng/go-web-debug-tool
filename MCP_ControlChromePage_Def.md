# MCP_ControlChromePage_Def — 控制 Chrome 页面执行动作

## 1. 用途

在指定 `page_id` 的页面上执行一个 **交互动作** (action)，例如点击、输入、滚动、上传、执行 JS、截图等。
本接口是 Agent 与浏览器交互的主入口。

## 2. URL

```
POST http://<listen_host>:<listen_port>/ControlChromePage
Content-Type: application/json
```

认证规则同 [`MCP_Proc_Def.md`](./MCP_Proc_Def.md) 第 3 节：若配置了 `auth_token`，请求头必须携带
`Authorization: Bearer <token>` 或 `X-Auth-Token: <token>`。

## 3. Request Body 参数表

| 字段 | 类型 | 必填 | 说明 |
|------|------|------|------|
| `page_id` | string | 是 | 目标页面 ID，形如 `p_xxxxxxxx`。 |
| `action` | string | 是 | 动作名，见下方表格。 |
| `params` | object | 是 | 动作参数，结构因 `action` 而异；不需要参数时传 `{}`。 |

## 4. 支持的 action 与 params

| action | params 字段 | 含义 |
|--------|-------------|------|
| `click` | `selector` (string), `nth` (int, 可选, 默认 0), `timeout_ms` (int, 可选, 默认 `15000`) | 单击匹配的 DOM 元素。`timeout_ms` 是 chromedp 坐标点击的子预算,**默认 15s**(不吃满 `page_timeout_seconds`,给 JS 回落留余量);点击触发的 React 状态更新 + 后端 API + cookie set 链路较长时可显式拉长(如 120s)。坐标点击超时后自动回落 JS `el.click()` 合成点击(走 `context.WithoutCancel` + 独立 10s 预算,即使 action ctx 已过期回落路径仍是活的),成功时返回 `{"clicked": sel, "mode": "js"}`。 |
| `human_click` | `selector` (string) | 模拟人类点击：沿贝塞尔曲线移动鼠标到元素中心，带有随机延迟和微小抖动，更难被反爬检测。<br>点击前校验元素是否在视口内 + `elementFromPoint` 是否命中目标；不在视口时自动 `scrollIntoView` 后再点击。返回值带 `viewport_checked: true` 和 `scrolled_into_view: bool` 字段,让 caller 知道是否发生过滚动。滚动后仍不可交互(不在视口 / 未命中)时返回 2002 明确错误,避免「假成功」误导测试结论。 |
| `right_click` | `selector` | 右键点击 |
| `double_click` | `selector` | 双击 |
| `hover` | `selector` | 鼠标悬停（dispatch `mouseover` 事件） |
| `scroll` | `selector` (可选) / `delta_x` + `delta_y` (number), `use_wheel` (bool, 可选) | 三种模式：① 给 `selector` 时把元素滚到视口可见；② `use_wheel=true` 时触发真实 `WheelEvent`；③ 缺省调用 `window.scrollBy` |
| `scroll_to` | `selector`, `block` (string, 可选: `"start"`/`"center"`/`"end"`/`"nearest"`, 默认 `"center"`) | 把元素滚动到视口可见，等价 `el.scrollIntoView` |
| `key_press` | `key` (string, 例如 `"Enter"`, `"ArrowDown"`), `modifiers` (string[] 或 "ctrl,shift", 可选) | 按键，支持修饰键 (ctrl/shift/alt/meta)。<br>特殊键名(Enter/Tab/Escape/Backspace/Delete/Insert/Space/ArrowUp/Down/Left/Right/Home/End/PageUp/PageDown/F1-F12 及其别名)映射到 CDP `Input.dispatchKeyEvent` 的 keyDown/keyUp 事件,同时携带 `windowsVirtualKeyCode` + `nativeVirtualKeyCode`,浏览器与框架才能正确识别为系统按键。未识别的键名(如 `"a"`/`"1"`/`"中文"` 等字符)仍走 `chromedp.KeyEvent` 字符路径,保持向后兼容。返回值带 `mode: "keyevent"` 或 `mode: "sendkeys"` 标识实际生效的路径。 |
| `press_sequence` | `keys` (string 空格分隔 / string[]) | 按顺序触发按键序列。支持 `"Control+A"`、`"Tab Tab Enter"`、`["Control+A","Delete"]` 等内联 modifier 写法 |
| `input_text` | `selector`, `text`, `clear` (bool, 默认 `true`), `use_js` (`"auto"`/`"true"`/`"false"`, 或 bool, 默认 `"true"`), `wait_ms` (int, 默认 0, 最大 10000), `stable_ms` (int, 默认 0, 最大 10000) | 在输入框输入文本，可选先清空。<br>`use_js` 控制赋值路径：`"auto"` 先走 `chromedp.SendKeys`；若因 ctx 超时（典型如 React/Vue 受控 input 的 stable-wait 死循环）失败，自动回落到原生 JS `value` setter + `input`/`change` 事件序列；`"true"` 强制走 JS；`"false"` 强制走 SendKeys 不回落。返回值会带 `"mode": "sendkeys"` 或 `"mode": "js"` 标识实际生效的路径。`wait_ms` 在赋值前用 JS 轮询等待 selector 出现，**JS 路径还会递归穿透 ShadowRoot + 同源 iframe**（验证码输入框常被异步注入或嵌在 iframe 内）。最大 10s，超时只记日志不阻断，caller 可自行 retry。<br>`stable_ms` 在赋值**之后**用 JS 轮询 `el.value === 期望值`，连续两帧一致即视为稳定(应对 React onChange→setState→re-render 的几 ms 延迟;立即 click submit 场景下,不加 stable_ms 可能拿到落后 state 触发 400)。默认 0(不等);所有 use_js 路径均生效(use_js=true / auto→js / false→sendkeys 成功后)。 |
| `human_input` | `selector`, `text` | 模拟人类输入：逐字符输入，每字符间随机延迟 50-200ms，每 5-10 字符额外停顿 200-500ms，更难被反爬检测 |
| `clear_input` | `selector` | 仅清空输入框，不输入 |
| `upload_file` | `selector` (input[type=file]), `file_paths` (string[] 绝对路径) / `file_path` (string 旧版兼容) | 上传文件 |
| `select_option` | `selector` + `value`/`values`/`text`/`index`/`indices` 之一, `wait_stable` (bool, 可选, 默认 `true`) | 选中 `<select>` 里的 option，支持按 value/text/index，多选传 `values`/`indices` 数组。<br>`wait_stable` 控制选中后是否等待 DOM 稳定(最多 3s)再返回。对「先选用户、再异步填充模型选项」的 React 联动下拉,旧实现多次返回 2002 context deadline exceeded(即使客户端超时放宽至 100s),且超时后目标 value 未被设置(疑 React 重渲染冲刷)。`wait_stable=false` 跳过稳定等待,立刻返回已设置结果,让 caller 自行决定后续策略(如 `eval_js` 验证)。返回值带 `wait_stable: bool` 字段。 |
| `drag` | `from` (source selector), `to` (target selector), `data` (可选 `{mime: payload}`), `drop_effect` (可选: `"copy"`/`"move"`/`"link"`, 默认 `"move"`) | 触发 HTML5 拖拽事件序列 (dragstart→dragenter→dragover→drop→dragend) |
| `new_tab` | `url` (string), `wait_until` (可选) | 在当前浏览器内打开新标签，返回 `spawned_page_id` |
| `close_tab` | — | 主动关闭当前标签页（CDP 层级），调用方应在收到响应后从索引中移除该 page_id |
| `navigate` | `url` (string), `wait_until` (可选), `wait_ms` (int, 可选) | 在当前页面跳转 URL。`wait_ms > 0` 时给该次跳转套一层独立超时(默认仍走 `page_timeout_seconds`);首次加载长 URL / React 路由超时场景下可显式延长。**容错**：等待 `load` 事件超时后会自动回落到「文档是否已提交」探测——文档已提交(地址已切换且 `documentElement` 存在)时按成功返回 `{"url":..., "load_timeout": true, "ready_state": "..."}`，不再直接报 `2002`；文档没提交才返回 `2002`。 |
| `back` | — | 后退一步 |
| `forward` | — | 前进一步 |
| `reload` | `ignore_cache` (bool, 默认 `false`) | 重载页面 |
| `wait` | `selector` (可选), `timeout_ms` (int, 默认 `page_timeout_seconds * 1000`), `state` (可选: `"visible"` / `"hidden"` / `"attached"`), `duration_ms` (可选, 无 `selector` 时) | 等待元素或超时；无 `selector` 时等 `duration_ms` 毫秒 |
| `wait_for` | `timeout_ms` (int, 默认 30000), `poll_ms` (int, 默认 500, 下限 100), 条件字段（至少一项，可平铺也可放 `ready` 子对象）: `ready_state` (`"interactive"`/`"complete"`), `url_contains`, `text`, `selector`（存在）, `selector_visible`（可见）, `selector_absent`（不存在）, `title_contains`, `title_not_match`（正则）, `challenge` (bool) | **条件轮询**（0.8.3 起与插件模式 `wait_for` 同一套条件词表）：每 `poll_ms` 在页面里求值一次谓词，全部条件成立立即返回 `{matched:true,url,title,ready_state,waited_ms,failures:[]}`；超时返回 `2002`，`message` 带最后一次 `failures`。`challenge:true` = 页面不再处于人机挑战态（标题不是「Just a moment / 安全验证 / 访问验证…」且页面里没有 `#challenge-form`、`.geetest_panel` 等挑战容器）——反爬站点导航后先等它，再等业务选择器；只等待、不绕过。 |
| `eval_js` | `expression` (string, 优先), `expression_b64` (string, base64, 长表达式/含特殊字符时用), `script` (string, 兼容旧版), `script_b64` (string, 兼容旧版的 b64 入口), `await_promise` (bool, 默认 `false`), `timeout_ms` (int, 可选) | 在页面上下文执行 JS，返回结果序列化为 JSON。<br>1. 优先级：`expression` > `expression_b64` > `script` > `script_b64`，四种互斥，同时只会取一个。<br>2. `expression` 与 `script` 等价，支持以兼容旧调用；`expression_b64` / `script_b64` 是服务端 base64 解码后的等价路径，**长 payload / 含反斜杠/引号/换行/控制字符时强烈建议走 b64**，完全绕开 JSON body 转义歧义（base64 路径修复长 payload 的 JSON 转义歧义）。`b64` 字段同时支持标准 base64 和 `RawStdEncoding`（无 padding）。<br>3. `await_promise=true` 时使用 CDP `Runtime.evaluate` 的 `awaitPromise=true`，并按 `remoteObject.Type` 严格分支（string/number/boolean/object/...）。当使用 `script` / `script_b64` 字段且 `await_promise=true` 时，自动包装为 `(async()=>{ ... })()` 以支持 top-level await。<br>4. `timeout_ms`（int, 可选，默认沿用 `page_timeout_seconds`）：覆盖本次 `Runtime.evaluate` 的子预算。**典型场景：driver 端轮询等待（如每 200ms 调一次 eval_js 检查按钮 disabled 状态）的累计耗时经常超过默认 60s**，显式传 `timeout_ms=120000`（120s）即可拉长单次 eval 的 CDP ctx；超时返回 `2002`，与 `click`/`wait` 的 `timeout_ms` 行为一致。`>0` 生效，`<=0` 或缺省走 `page_timeout_seconds` 软超时。<br>5. 返回值结构与 CDP 协议对齐；原始 object 会 `json.Unmarshal(remoteObject.Value)` 还原为嵌套 map/array。 |
| `add_script` | `script` (string) | 通过 `Page.addScriptToEvaluateOnNewDocument` 在每个新文档创建前注入脚本（一次注入，对所有后续导航生效），返回 `{"script_id": "..."}`。常用于反检测场景：覆盖 `navigator.webdriver`、`navigator.languages`、`window.chrome.runtime` 等；与 `eval_js` 的区别是 `eval_js` 只对当前帧执行一次，`add_script` 跨导航持续生效。 |
| `remove_script` | `script_id` (string) | 通过 `Page.removeScriptToEvaluateOnNewDocument` 按 identifier 移除先前注入的脚本，使其不再对后续导航生效；已注入窗口的副作用需 `reload` 才能清掉（CDP 协议层面无法做到无刷新移除）。返回 `{"removed": "<script_id>"}`。未知 id 返回 2003。 |
| `set_cookie` | `name`, `value`, `domain` (可选), `path` (可选), `expires` (可选, RFC3339) | 设置 Cookie |
| `delete_cookie` | `name`, `domain` (可选, 留空则取当前 host) | 删除 Cookie |
| `set_storage` | `kind` (`"local"`/`"session"`, 默认 `"local"`) + `items` (object{key:value}) 或 `key`+`value` | 写入/批量写入 localStorage / sessionStorage |
| `clear_storage` | `kind` (`"local"`/`"session"`, 默认 `"local"`), `keys` (string[] 可选, 不传则清空全部) | 清空 localStorage / sessionStorage（全部或指定 key） |
| `set_viewport` | `width` (int), `height` (int), `device_scale_factor` (number, 默认 1), `mobile` (bool) | 用 `Emulation.setDeviceMetricsOverride` 真正调整视口（CSS 像素），影响后续截图分辨率与响应式断点；返回请求值与回读的 `inner_width` / `inner_height` / `device_pixel_ratio`。用 `clear_viewport` 复位 |
| `clear_viewport` | — | 清除 `set_viewport` 的 Emulation 视口覆盖，回到窗口自身尺寸；返回 `{cleared: true}` |
| `eval_js` 等任意 action | — | 页面里的 `alert`/`confirm`/`prompt` 会被自动关闭（`beforeunload` 放行、其余取消），并记录到 `info=dialog`；不处理的话对话框会阻塞渲染进程，该 tab 上所有后续命令都会等到超时。 |
| `screenshot` | `full_page` (bool, 默认 `false`), `format` (`"png"`/`"jpeg"`, 默认 `"png"`), `quality` (int 1-100, 仅 jpeg) | 立即截图 (与 `/LookChromePageInfo info=screenshot` 等价，提供给习惯 control 入口的 Agent) |
| `start_recording` | `fps`(默认 15), `width`/`height`, `max_width`/`max_height`, `quality`, `cursor`, `output_path`, `max_duration_ms` | 开始后台录制，立即返回 `recording_id`；完整字段见 [`docs/RECORDING.md`](./docs/RECORDING.md)。 |
| `stop_recording` | `wait_ms`(默认 30000，封顶 55000), `discard`(默认 false), `keep_frames` | 停止采集并合成；返回路径、帧数、时长、编码器与降级/中断标记。 |
| `recording_status` | — | 查询 `recording / encoding / ready / failed / idle`；长录像用它在 `stop_recording` 返回中间态后继续轮询。 |
| `record` | `steps` + `start_recording` 参数, `continue_on_error`(默认 false) | 一次性脚本录制：start → 逐步执行 → stop；每步结果写入 `steps[{action,ok,ms,error?}]`。 |
| `heartbeat` | — | 轻量心跳：只读 `document.title`，无副作用；同时刷新 `entry.LastUsedAt` 防止 janitor 按 `chrome_idle_timeout_seconds` 闲置回收。长会话等待场景，每 4 分钟调用一次即可保活 5 分钟闲置阈值的 page。 |

> 任何动作若需要选择器，遵循标准 CSS Selector 语法。`nth` 默认为 0 (即第一个匹配元素)。

## 5. Response Body 数据结构

```json
{
  "code": 0,
  "message": "ok",
  "data": {
    "result": <action-specific>,
    "spawned_page_id": "p_yyyyyyyy"
  }
}
```

| 字段 | 说明 |
|------|------|
| `result` | 动作的语义结果。`click/scroll` 等无返回值的动作返回 `null` 或 `true`；`eval_js` 返回表达式求值结果；`screenshot` 返回 base64 数据 (字段 `image_base64`)；`new_tab` 返回新页面元信息。 |
| `spawned_page_id` | **可选**。当动作触发了新标签 / 新窗口打开时出现 (例如 `click` 一个 `target="_blank"` 链接，或显式 `action=new_tab`)。Agent 必须把该 ID 纳入页面索引。 |

### 5.1 `eval_js` 结果示例

```json
"result": { "type": "number", "value": 42 }
```

### 5.2 `screenshot` 结果示例

```json
"result": {
  "image_base64": "iVBORw0KGgoAAAANSUhEUg...",
  "format": "png",
  "width": 1280,
  "height": 800
}
```

### 5.3 录制结果（`record` / `stop_recording` / `recording_status`）

`data.result` 包含 `recording_id/state/path/duration_ms/frames/dropped_frames/captured_fps/fps/width/height/encoder/size_bytes/source/degraded/reason/auto_stopped/interrupted/ffmpeg_missing/warning/steps`。
`state=recording|encoding` 表示仍在采集或合成，应继续轮询 `recording_status` 到 `ready|failed`；
`interrupted=true` 时已录部分仍会产出。无 ffmpeg 时 `path` 为 `.avi`，`warning` 带转码命令。

## 6. 行为说明

1. 服务端先用 `page_id` 在 `page_manager` 查找对应的 chromedp context；找不到返回 `2000`。
2. 按 `action` 分派到 `chrome_actions.go` 内的具体实现，超时受 `page_timeout_seconds` 控制。
3. 动作执行过程中若产生新 Target (新标签)，由 `target.Created` 订阅器自动注册并填入 `spawned_page_id`。
4. 若 CDP 期间断开，服务端先尝试一次重连：成功则继续动作，失败返回 `2001`。
5. 页面崩溃 (`Inspector.targetCrashed`) 返回 `2003`，并把该 `page_id` 标记为不可用。

## 7. 错误码示例

| Code | 触发条件 |
|------|----------|
| 1000 | 请求体不是合法 JSON |
| 1001 | `page_id`/`action`/`params` 缺失，或 `action` 未知，或 `params` 缺少必填字段 |
| 1002 | 未通过 `auth_token` 校验 |
| 2000 | `page_id` 不存在或已关闭 |
| 2001 | CDP 断开 |
| 2002 | selector 未匹配 / 上传文件不存在 / `wait` 超时 / `eval_js` 抛异常 |
| 2003 | 页面崩溃 |
| 2104 | 录制会话不存在/冲突、采集失败、ffmpeg 合成失败或输出目录不可写 |
| 3000 | 服务端内部错误 |

错误响应示例：

```json
{
  "code": 2002,
  "message": "selector not found: #login-button",
  "data": null
}
```

## 8. 调用示例

### 8.1 点击按钮

请求：

```json
{
  "page_id": "p_8f2a3c91",
  "action": "click",
  "params": { "selector": "#login-button" }
}
```

响应：

```json
{
  "code": 0,
  "message": "ok",
  "data": { "result": true }
}
```

### 8.2 点击触发新标签，捕获 spawned_page_id

请求：

```json
{
  "page_id": "p_8f2a3c91",
  "action": "click",
  "params": { "selector": "a.external-link" }
}
```

响应：

```json
{
  "code": 0,
  "message": "ok",
  "data": {
    "result": true,
    "spawned_page_id": "p_19bbe70d"
  }
}
```

### 8.3 输入文本

请求：

```json
{
  "page_id": "p_8f2a3c91",
  "action": "input_text",
  "params": {
    "selector": "input[name='username']",
    "text": "alice",
    "clear": true
  }
}
```

### 8.4 执行 JS

> 对于 SPA 内 hook 注入（如 WebSocket 拦截），推荐用 `eval_js` 在每次 `navigate`/`reload` 后重新注入——见 §8.7「注意事项」。

请求：

```json
{
  "page_id": "p_8f2a3c91",
  "action": "eval_js",
  "params": {
    "expression": "document.querySelectorAll('li').length",
    "await_promise": false
  }
}
```

响应：

```json
{
  "code": 0,
  "message": "ok",
  "data": { "result": { "type": "number", "value": 12 } }
}
```

长 payload / 含特殊字符(反斜杠/引号/换行)时,推荐用 `expression_b64`:

```json
{
  "page_id": "p_8f2a3c91",
  "action": "eval_js",
  "params": {
    "expression_b64": "Y29uc3Qgcz0iXFxcIiBcbiI7IHJldHVybiBzOw==",
    "await_promise": false
  }
}
```

> `expression_b64` 解码后等价于 `const s="\\\" \n"; return s;`。完全绕开 JSON
> body 转义对反斜杠/换行的歧义；客户端可先 `base64(JS)` 再发请求。
> 同理 `script_b64` 走 script 字段语义，`await_promise=true` 时会被包成 `(async()=>{...})()`。

**长轮询场景显式拉长 `timeout_ms`**：driver 端轮询等待某状态（如按钮 disabled 翻转）时，单次 eval_js 经常因 React/异步渲染被排队；显式传 `timeout_ms` 拉长本子预算，与 `click`/`wait` 一致：

```json
{
  "page_id": "p_8f2a3c91",
  "action": "eval_js",
  "params": {
    "expression": "document.querySelector('#chatBtnOK').disabled === false",
    "timeout_ms": 120000
  }
}
```

> 上述示例把单次 eval 的 CDP ctx 上限拉到 120s；超过仍返回 `2002 context deadline exceeded`，与 click/wait 行为对齐。

### 8.5 上传文件

请求：

```json
{
  "page_id": "p_8f2a3c91",
  "action": "upload_file",
  "params": {
    "selector": "input[type=file]",
    "file_paths": ["/Users/dev02/Desktop/avatar.png"]
  }
}
```

### 8.6 截图

请求：

```json
{
  "page_id": "p_8f2a3c91",
  "action": "screenshot",
  "params": { "full_page": true, "format": "png" }
}
```

### 8.7 React 受控 input 写入模式

> 自动化 Agent 在 React 受控 input(如 create-room 模态的 range slider、
> 各种 `<input value={...} onChange>`)上,直接用 `dispatchEvent` 设置 `value` 时
> **React 状态不更新**(受控组件监听 React 重写的 getter,绕过它 onChange 永远拿不到)。
> 此时应改用原生 setter 路径 — 这正是 `input_text use_js=true`(默认值)已经实现的语义,
> 进一步手动用 `eval_js` 的场景可直接参考以下写法:

```js
// 模式 1:直接走原生 setter(单 input)
const el = document.querySelector('#agent-count');
const proto = el.tagName === 'TEXTAREA' ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
const setter = Object.getOwnPropertyDescriptor(proto, 'value').set;
setter.call(el, '12');
el.dispatchEvent(new Event('input', { bubbles: true }));
el.dispatchEvent(new Event('change', { bubbles: true }));

// 模式 2:range/number input(滑块/数字框),input 事件足够触发 React onChange
const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
setter.call(document.querySelector('input[type=range]'), '12');
document.querySelector('input[type=range]').dispatchEvent(new Event('input', { bubbles: true }));

// 模式 3:React 的合成事件系统,部分版本需要触发 input + blur 才能更新状态
setter.call(el, '12');
el.dispatchEvent(new Event('input', { bubbles: true }));
el.dispatchEvent(new Event('change', { bubbles: true }));
el.dispatchEvent(new Event('blur', { bubbles: true }));
```

> `input_text use_js=true` 内部已封装上述模式 1 并支持穿透 ShadowRoot + 同源 iframe 的 deepSearch,
> 一般无需手动写 JS,只在自定义 range slider / 第三方组件(react-hook-form / antd Form 等)
> `input_text` 失效时才考虑 eval_js 兜底。

### 8.8 跨导航注入脚本（反检测 / 自定义 hook）

请求：

```json
{
  "page_id": "p_8f2a3c91",
  "action": "add_script",
  "params": {
    "script": "Object.defineProperty(navigator, 'webdriver', {get: () => false, configurable: true}); Object.defineProperty(navigator, 'languages', {get: () => ['zh-CN', 'zh', 'en']});"
  }
}
```

返回：

```json
{
  "code": 0,
  "message": "ok",
  "data": { "result": { "script_id": "1" } }
}
```

**与 `eval_js` 的区别：** `eval_js` 仅在当前页面上下文中执行一次，页面一旦导航即丢失；
`add_script` 通过 `Page.addScriptToEvaluateOnNewDocument` 在每个新文档创建前自动执行，对该页后续所有跳转生效。
新页面默认已由服务端预装 `navigator.webdriver` shim（见 `MCP_Proc_Def.md` 第 6 节），仅在
adopt 已有标签、或需要补装其它 hook 时调用此 action。

> **注意事项 / Caveats：SPA 内 hook WebSocket 失效**
>
> `add_script` 的注入时机是 `Page.addScriptToEvaluateOnNewDocument`——在文档创建前、任何页面脚本执行之前。
> 直接包装 `window.WebSocket` 构造函数的 hook 看起来直观，但在单页应用（React/Vue 等）中有两个常见失效点：
>
> 1. **只包装构造函数会漏掉 listener 阶段**：SPA 往往在 React 挂载完成之后才创建 WebSocket 实例。
>    仅覆写 `window.WebSocket = function(...)` 只能捕获通过 `new WebSocket(...)` 创建的对象，
>    无法截获后续通过 `addEventListener('message', ...)` 注册的监听。完整的 hook 必须同时
>    包装 `WebSocket.prototype.addEventListener` 与构造函数。
> 2. **`add_script` 只在 new-document 时触发**：`Page.addScriptToEvaluateOnNewDocument` 仅在
>    文档重新加载 / 整页跳转时注入，**不会**在 SPA 的 `history.pushState` / `replaceState` 导航时触发。
>    一旦 SPA 在应用内进行客户端路由跳转（例如从 `/lobby` 切到 `/room/:id`），注入的 hook 会丢失，
>    `window.__ws` 等全局标记会重新变为 `undefined`，后续新建的 WebSocket 实例完全不被观测。
>
> **推荐模式 / Recommended pattern：**
>
> - 用 `eval_js` **在每次 `navigate` / `reload` 之后**重新注入 hook（最稳妥），
> - 或者组合使用：`add_script` 负责首次加载注入 + 每次 navigate 后再跑一次 `eval_js` 补装。
>
> 无论用哪种方式，hook 脚本都应同时包装构造函数 **与** `addEventListener`：
>
> ```js
> window.__ws = [];
> const OrigWS = window.WebSocket;
> window.WebSocket = function(...args) { const s = new OrigWS(...args); window.__ws.push(s); return s; };
> window.WebSocket.prototype = OrigWS.prototype;
> ```
>
> **T1（2026-07-30 教训）**：上面的「最小可行」版本有一个隐蔽陷阱——
> 包装函数没有透传 `CONNECTING / OPEN / CLOSING / CLOSED` 四个静态常量，
> React 应用内 `ws.readyState === WebSocket.OPEN` 之类的判断会因为
> `WebSocket.OPEN === undefined` 永远为 `false`，send 路径整体进入
> pending 分支，**页面静默不工作、无报错、无帧**。务必使用下面的
> 「安全包装 WebSocket」范式（透传静态常量 + 仅包装构造函数，依赖原生
> 事件派发）：
>
> ```js
> (function(){
>   const OW = window.WebSocket;
>   function W(u, p){
>     const ws = p ? new OW(u, p) : new OW(u);
>     window.__ws = window.__ws || [];
>     window.__ws.push(ws);
>     return ws;
>   }
>   W.prototype = OW.prototype;
>   // 必须透传静态常量,否则应用层 readyState 判断恒为 undefined
>   W.CONNECTING = OW.CONNECTING;
>   W.OPEN       = OW.OPEN;
>   W.CLOSING    = OW.CLOSING;
>   W.CLOSED     = OW.CLOSED;
>   window.WebSocket = W;
> })();
> ```

### 8.8 拖拽

```json
{
  "page_id": "p_8f2a3c91",
  "action": "drag",
  "params": {
    "from": "#card-1",
    "to": "#trash-zone",
    "drop_effect": "move",
    "data": { "text/plain": "card-1" }
  }
}
```

### 8.9 选中 select

```json
{
  "page_id": "p_8f2a3c91",
  "action": "select_option",
  "params": { "selector": "#city", "value": "Shanghai" }
}
```

### 8.10 写入/批量写入 localStorage

```json
{
  "page_id": "p_8f2a3c91",
  "action": "set_storage",
  "params": {
    "kind": "local",
    "items": { "token": "abc123", "uid": "42" }
  }
}
```

### 8.11 调整视口 / 复位视口

`set_viewport` 走 CDP `Emulation.setDeviceMetricsOverride`，视口会真实变化
（此前版本退化成 `window.resizeTo()`，普通标签页里是 no-op，返回成功但视口不变）。

```json
{
  "page_id": "p_8f2a3c91",
  "action": "set_viewport",
  "params": { "width": 1280, "height": 800, "device_scale_factor": 2 }
}
```

```json
{
  "page_id": "p_8f2a3c91",
  "action": "clear_viewport",
  "params": {}
}
```

> 截图前工具会自动 `Page.bringToFront`：headless 下未激活的 tab 不产合成帧，
> viewport 截图会挂住几十秒；激活后截图稳定在几百毫秒。

### 8.12 按键序列

```json
{
  "page_id": "p_8f2a3c91",
  "action": "press_sequence",
  "params": { "keys": ["Control+A", "Delete"] }
}
```

### 8.13 录制网页操作

```json
{
  "page_id": "p_8f2a3c91",
  "action": "record",
  "params": {
    "fps": 15,
    "width": 1280,
    "height": 720,
    "output_path": "/tmp/web-operation.mp4",
    "wait_ms": 55000,
    "steps": [
      {"action": "input_text", "params": {"selector": "#q", "text": "Breeze TTS"}},
      {"action": "click", "params": {"selector": "#go"}},
      {"action": "wait", "params": {"duration_ms": 1500}}
    ]
  }
}
```

长脚本的 HTTP 预算按步骤等待时长累加，不受普通 `page_timeout_seconds` 掐断；
每步返回 `{action,ok,ms,error?}`。双模式差异、授权/配额与排错见 [`docs/RECORDING.md`](./docs/RECORDING.md)。

### 8.14 等待页面条件（含反爬挑战页就绪）

```json
{
  "page_id": "p_8f2a3c91",
  "action": "wait_for",
  "params": {
    "challenge": true,
    "ready": { "selector": "#b_results", "timeout_ms": 15000 }
  }
}
```

```json
{ "code": 0, "message": "ok", "data": { "result": { "matched": true, "url": "https://cn.bing.com/search?q=...", "title": "... - 搜索", "ready_state": "complete", "waited_ms": 1830, "failures": [] } } }
```

超时：`code=2002`，`message` 形如 `action execution failed: wait_for timed out after 15000 ms; last: challenge_title=Just a moment...`——
仍停在挑战页时按登录 / 验证码处理（等人工），不要循环重试。录制脚本 `record.steps` 里可直接写
`{"action":"wait_for","params":{"challenge":true,"timeout_ms":15000}}`。
