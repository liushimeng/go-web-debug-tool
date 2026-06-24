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
| `click` | `selector` (string), `nth` (int, 可选, 默认 0) | 单击匹配的 DOM 元素 |
| `right_click` | `selector` | 右键点击 |
| `double_click` | `selector` | 双击 |
| `hover` | `selector` | 鼠标悬停 |
| `scroll` | `selector` (可选), `x` (int), `y` (int) | 若给定 `selector` 则滚动到该元素，否则按 `(x,y)` 像素滚动 |
| `key_press` | `key` (string, 例如 `"Enter"`, `"ArrowDown"`), `modifiers` (string[], 可选) | 按键 |
| `input_text` | `selector`, `text`, `clear` (bool, 默认 `true`) | 在输入框输入文本，可选先清空 |
| `upload_file` | `selector` (input[type=file]), `file_paths` (string[], 绝对路径) | 上传文件 |
| `new_tab` | `url` (string), `wait_until` (可选) | 在当前浏览器内打开新标签，返回 `spawned_page_id` |
| `navigate` | `url` (string), `wait_until` (可选) | 在当前页面跳转 URL |
| `back` | — | 后退一步 |
| `forward` | — | 前进一步 |
| `reload` | `ignore_cache` (bool, 默认 `false`) | 重载页面 |
| `wait` | `selector` (可选), `timeout_ms` (int, 默认 `page_timeout_seconds * 1000`), `state` (可选: `"visible"` / `"hidden"` / `"attached"`) | 等待元素或超时；无 `selector` 时等 `timeout_ms` |
| `eval_js` | `expression` (string, 优先), `script` (string, 兼容旧版), `await_promise` (bool, 默认 `false`) | 在页面上下文执行 JS，返回结果序列化为 JSON。`expression` 与 `script` 等价，同时支持以兼容旧调用。 |
| `add_script` | `script` (string) | 通过 `Page.addScriptToEvaluateOnNewDocument` 在每个新文档创建前注入脚本（一次注入，对所有后续导航生效），返回 `{"script_id": "..."}`。常用于反检测场景：覆盖 `navigator.webdriver`、`navigator.languages`、`window.chrome.runtime` 等；与 `eval_js` 的区别是 `eval_js` 只对当前帧执行一次，`add_script` 跨导航持续生效。 |
| `set_cookie` | `name`, `value`, `domain` (可选), `path` (可选), `expires` (可选, RFC3339) | 设置 Cookie |
| `screenshot` | `full_page` (bool, 默认 `false`), `format` (`"png"`/`"jpeg"`, 默认 `"png"`), `quality` (int 1-100, 仅 jpeg) | 立即截图 (与 `/LookChromePageInfo info=screenshot` 等价，提供给习惯 control 入口的 Agent) |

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

### 8.7 跨导航注入脚本（反检测 / 自定义 hook）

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
