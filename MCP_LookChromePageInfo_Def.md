# MCP_LookChromePageInfo_Def — 查询 Chrome 页面信息

## 1. 用途

只读地查询指定 `page_id` 页面的运行时信息：Console 日志、网络请求、DOM 快照、Cookies、Storage、
性能 Trace、Lighthouse 报告、截图、关键指标等。不会修改页面状态。

本接口是 Agent 在执行交互动作之后 **观察结果** 的主入口，与 `/ControlChromePage` 形成「写 / 读」对偶。

## 2. URL

```
POST http://<listen_host>:<listen_port>/LookChromePageInfo
Content-Type: application/json
```

认证规则同 [`MCP_Proc_Def.md`](./MCP_Proc_Def.md) 第 3 节。

## 3. Request Body 参数表

| 字段 | 类型 | 必填 | 说明 |
|------|------|------|------|
| `page_id` | string | 是 | 目标页面 ID。 |
| `info` | string | 是 | 信息种类，见下表。 |
| `params` | object | 否 | 该信息种类的查询参数；无参数时可省略或传 `{}`。 |

## 4. 支持的 info 与 params

| info | params 字段 | 返回 `data.data` 概述 |
|------|-------------|------------------------|
| `console` | `level` (string[] 或逗号串, 可选: `"log"/"info"/"warn"/"error"/"debug"/...`), `limit` (int, 默认 100, 上限 500), `since` (RFC3339, 可选), `contains` (string, 可选) | 控制台日志。返回 `{ events, count, collection_healthy, last_event_at }`。`collection_healthy` 表示采集是否健康(最近 60s 内有新事件入队)。<br>当 `collection_healthy=false` 时,提示 caller 采集可能停滞,改用 UI 断言 + 服务端日志 + 页内 fetch 探针。跨站 iframe 里的 `error` / `assert` 两类日志也会采回，文本带 `[iframe] ` 前缀。 |
| `network` | `method` (string[] 或逗号串, 可选, 大小写不敏感), `status_min`/`status_max` (int, 可选), `url_contains` (string, 可选), `limit` (默认 100, 上限 500), `since` (RFC3339, 可选) | 网络请求/响应数组（仅响应事件 + blocked 事件）。返回 `{ events, count, collection_healthy, last_event_at }`。`collection_healthy` 表示采集是否健康(最近 60s 内有新事件入队)。<br>当 `collection_healthy=false` 时,提示 caller 采集可能停滞(CDP Network domain 失连等),改用 UI 断言 + 服务端日志 + 页内 fetch 探针。<br>每条响应事件带 `method`（由 request 阶段回填，2026-12-21 修复：此前恒为空、`method` 过滤永不命中）。<br>**跨站 iframe（OOPIF）里的数据类请求**（Document / Script / XHR / Fetch / EventSource / WebSocket / Other）也会采回本页，事件多一个 `frame_url` 字段（该 iframe 的地址）；图片、字体、样式等静态资源不采。探针在 iframe 开始加载后才附着，iframe 的首个文档和最早的几个子资源可能采不到。 |
| `elements` | `selector` (string, 必填), `attrs` (string[], 可选), `nth` (int, 可选, 默认 0), `include_text`/`include_outer_html`/`include_rect` (bool, 可选, 默认 true) | 匹配元素的属性 / 文本 / 边界框 / outerHTML |
| `dom` | `selector` (可选, 默认 `html`), `max_depth` (int, 默认 `3`;`-1`=无限;其他负值回退默认;**硬上限 10**,>10 静默截断), `node_count_limit` (int, 可选, 默认 `2000`,硬上限 `5000`) | 子树 outerHTML 与简化 JSON tree。**`selector != "html"` 时走单次 `Runtime.evaluate` 直接返回该元素 `outerHTML`**(20s 独立超时;selector 未命中立即返回 `2002 selector not found`,不再像旧 `chromedp.OuterHTML` 路径那样在 headless/后台标签页上轮询挂起到调用方超时)。`selector = "html"`(默认)走全树序列化:对 `#root`/`body` 等 React 容器节点在 `max_depth=3/5` 时仍可能序列化上万节点 + 60s+ 不返回。保护:**`max_depth` 硬上限 10** + **`node_count_limit` 截断**(达到上限时已收集子树完整返回,响应 `data.truncated=true` / `node_count_limit` / `collected_nodes`,并在被截断节点的 `children_truncated` 字段标出剩余孩子数)。客户端推荐改用 `elements` 选择器或 `selector` 路径 |
| `localstorage` | `keys` (string[] 可选), `prefix` (string 可选), `contains` (string 可选) | `{ key: value }` |
| `sessionstorage` | `keys` (string[] 可选), `prefix` (string 可选), `contains` (string 可选) | `{ key: value }` |
| `cookies` | `name` (string, 可选), `domain` (string, 可选) | Cookie 数组 (含 same_site) |
| `performance` | `action` (string, 必填: `"start"`/`"stop"`/`"snapshot"`), `categories` (string[], 可选) | 见下 4.1 |
| `lighthouse` | `categories` (string[], 默认全部), `form_factor` (`"mobile"`/`"desktop"`, 默认 `"desktop"`) | 见下 4.2 |
| `screenshot` | `full_page` (bool, 默认 `true`), `selector` (string, 可选, 节点截图), `format` (`"png"`/`"jpeg"`, 默认 `"png"`), `quality` (int 1-100, 仅 jpeg), `save_path` (string, **绝对路径**, 可选) | `{ image_base64, format, byte_size, full_page, selector, saved_path }`。**`save_path` 非空时直接落盘**(自动创建父目录),响应里 `image_base64` 为空串、`saved_path` 为绝对路径;Agent 在反复抓大尺寸截图时用落盘模式可避免数 MB 的 base64 字符串在 HTTP 响应中来回传递。人工排错时可用 `GET /Screenshot` / `GET /Screenshots` 直接在浏览器看图,见 [`docs/SCREENSHOT_WEB.md`](./docs/SCREENSHOT_WEB.md)。 |
| `metrics` | — | 浏览器即时指标 (`navigation`, `paint`) |
| `dialog` | — | `{ count, dialogs[] }`：本页面最近的 JS 对话框记录（`alert`/`confirm`/`prompt`/`beforeunload`，最多 20 条）。工具会自动关闭对话框（`beforeunload` 放行、其余取消），字段：`timestamp`/`type`/`message`/`url`/`default_prompt`/`handled`（`auto_dismiss`/`auto_accept`/`closed`）。用于确认页面是否弹过框、弹了什么，而不是等待用户处理。 |
| `page_meta` | — | `{ page_id, url, title, ready_state, viewport, user_agent, languages, created_at, ws_state }`（`ws_state` 见 4.3） |
| `viewport` | — | `{ width, height, devicePixelRatio, scrollX, scrollY, scrollWidth, scrollHeight }` |
| `frame_tree` | — | 当前 page 的 frame 树（含子 iframe） |
| `url` | — | `{ url }` 当前页面 URL（轻量便捷接口，等价于 `page_meta` 中的 url 字段） |
| `title` | — | `{ title }` 当前页面 title（轻量便捷接口，等价于 `page_meta` 中的 title 字段） |
| `ping` | `timeout_ms` (int, 可选, 默认 5000) | **轻量级 CDP+页面健康度探活**。返回 `{ ok, latency_ms, ready_state, title, error?, timed_out? }`。走独立短超时（默认 5s，可覆盖），单次只读 Runtime.evaluate，**即使不健康也始终返回 `code=0`**——`ok=false` 表示 CDP/JS 链路有问题，caller 自行决策重试或重建页面，不再因 JS 报错误报 `2002` 页面崩溃。失败字段：`error`（错误描述）、`timed_out`（是否命中独立超时）。典型用法：driver 批次开始前调用一次 `ping` 替代 `eval_js` 探活，避免 30s 默认超时让探活本身成为单点失败源。 |

### 4.1 `performance` — Performance Trace

通过 `params.action` 控制采集生命周期：

- `params.action = "start"`：服务端开始记录 CDP Tracing；返回 `{ "tracing": true }`。
- `params.action = "stop"`：停止并返回采集到的 trace JSON (`{ "trace": {...}, "duration_ms": 1234 }`)。

可选 `params.categories` 限定 Tracing 类别 (例如 `["devtools.timeline", "v8"]`)。
若在未 start 的情况下 stop，返回 `1001`；若重复 start，已在跑的会先 stop 再 start 并在响应里附 `restarted: true` 标记。

### 4.2 `lighthouse` — 性能审计

服务端通过外部 **Lighthouse CLI** (Node.js 工具链) 调用。若环境未安装 `lighthouse` 命令，
将返回 `2002` 并在 `message` 中提示「lighthouse CLI not found」。
建议在 Agent 侧将 lighthouse 标记为「可选能力」，失败时回退到 `performance` + `metrics`。

返回结构 (`data.data`)：

```json
{
  "report": { ... 原始 Lighthouse JSON ... },
  "scores": {
    "performance": 0.92,
    "accessibility": 0.95,
    "best-practices": 0.93,
    "seo": 1.0
  }
}
```

### 4.3 `page_meta.ws_state` — 页面 WebSocket 连接注册表

浏览器**没有**全局 WebSocket 注册表，因此服务端在页面创建时通过
`Page.addScriptToEvaluateOnNewDocument` 常驻注入一段 hook（`wsHookScript`，与 anti_detect
无关、对所有页面生效）：在每个新文档创建前包装 `window.WebSocket`，把每次构造的连接登记到
`window.__gwdt_ws`，并在 `open/close/error` 事件时刷新状态。`page_meta` 现场通过
`Runtime.evaluate` 读取该数组并作为 `ws_state` 字段返回。

每个条目结构：

```json
{
  "url": "wss://127.0.0.1:9100/ws?token=YOUR_TOKEN",
  "protocol": "",
  "ready_state": 1,
  "ready_state_name": "OPEN",
  "created_at": "2026-07-23T10:00:00.000Z",
  "updated_at": "2026-07-23T10:00:01.000Z"
}
```

- `ready_state`：原生 0-3（`CONNECTING/OPEN/CLOSING/CLOSED`），`ready_state_name` 为对应字符串。
- `protocol`：构造时传入的子协议（如有）。
- 注册表封顶 **20 条**，超出后丢弃最旧条目。
- **优雅降级**：页面在 hook 部署之前打开、或 Agent 接管的外部 tab（未注入 hook）时，
  `ws_state` 返回**空数组**而非报错。
- 旧页面补装：hook 幂等（`window.__gwdt_ws_hooked` 守卫），Agent 可通过
  `action=add_script` 重新注入服务端提供的 `WSHookScript()` 原文，对后续导航生效
  （SPA 内当前文档不会自动补装，需触发一次导航）。
- **注意**：hook 按文档隔离，SPA 路由切换（无整页导航）期间数组持续累积；整页刷新后数组清零。

## 5. Response Body 数据结构

```json
{
  "code": 0,
  "message": "ok",
  "data": {
    "info": "console",
    "data": [ ... info-specific payload ... ]
  }
}
```

- `data.info`：回显请求的 `info`，便于客户端解析。
- `data.data`：按上表语义返回。

## 6. 行为说明

1. 服务端从 `page_manager` 查找 `page_id`，未找到返回 `2000`。
2. Console / Network 直接从环形缓冲读取，**不发起新的浏览器请求**，性能开销可忽略。
3. `dom`/`elements`/`localstorage` 等通过 CDP 现场查询，受 `page_timeout_seconds` 控制。
4. `performance start/stop` 必须成对调用；若 Agent 中途崩溃未 stop，下次 `start` 会自动收尾旧 trace。
5. `lighthouse` 为长耗时操作 (10-60 秒)，Agent 应放宽客户端 HTTP 超时。
6. `ping` 为**轻量级探活**：走独立短超时（默认 5s，`timeout_ms` 可覆盖），单次只读 `Runtime.evaluate`；**即使 CDP/JS 失败也始终返回 `code=0`**，caller 用 `data.data.ok` 字段判断健康度，避免探活本身成为单点失败源。

## 7. 错误码示例

| Code | 触发条件 |
|------|----------|
| 1000 | 请求体不是合法 JSON |
| 1001 | `info` 未知，或必填 `params` 缺失 (例如 `elements.selector`, `performance.action`) |
| 1002 | 未通过认证 |
| 2000 | `page_id` 不存在 |
| 2001 | CDP 断开 |
| 2002 | 查询失败：selector 无匹配 / lighthouse CLI 缺失 / trace 状态机异常 |
| 2003 | 页面崩溃 |
| 3000 | 内部错误 |

错误响应示例：

```json
{
  "code": 2002,
  "message": "lighthouse CLI not found in PATH",
  "data": null
}
```

## 8. 调用示例

### 8.1 读取 Console (仅 error 级别)

请求：

```json
{
  "page_id": "p_8f2a3c91",
  "info": "console",
  "params": { "level": ["error"], "limit": 50 }
}
```

响应：

```json
{
  "code": 0,
  "message": "ok",
  "data": {
    "info": "console",
    "data": [
      {
        "level": "error",
        "text": "Uncaught TypeError: x is undefined",
        "url": "https://example.com/app.js",
        "line": 128,
        "ts": "2026-06-24T09:15:21Z"
      }
    ]
  }
}
```

### 8.2 抓最近 100 条 Network

请求：

```json
{
  "page_id": "p_8f2a3c91",
  "info": "network",
  "params": { "limit": 100, "status_min": 400 }
}
```

### 8.3 Performance Trace 全流程

启动：

```json
{ "page_id": "p_8f2a3c91", "info": "performance", "params": { "action": "start" } }
```

停止并取结果：

```json
{ "page_id": "p_8f2a3c91", "info": "performance", "params": { "action": "stop" } }
```

响应：

```json
{
  "code": 0,
  "message": "ok",
  "data": {
    "info": "performance",
    "data": { "trace": { "...": "..." }, "duration_ms": 4280 }
  }
}
```

### 8.4 Lighthouse 审计

请求：

```json
{
  "page_id": "p_8f2a3c91",
  "info": "lighthouse",
  "params": { "categories": ["performance", "seo"], "form_factor": "mobile" }
}
```

### 8.5 截图 (full page)

> **人工直开截图**：需要用浏览器直接看图时，用 `GET /Screenshot?page_id=<id>&full_page=1&format=png&token=<auth_token>`
> 返回原始图片字节；`GET /Screenshots?token=<auth_token>` 是列出全部受管页面的截图画廊。
> 两个接口与本节的 `info=screenshot` **共用同一份捕获逻辑**。详见 [`docs/SCREENSHOT_WEB.md`](./docs/SCREENSHOT_WEB.md)。

请求：

```json
{
  "page_id": "p_8f2a3c91",
  "info": "screenshot",
  "params": { "full_page": true, "format": "png" }
}
```

响应：

```json
{
  "code": 0,
  "message": "ok",
  "data": {
    "info": "screenshot",
    "data": {
      "image_base64": "iVBORw0KGgo...",
      "format": "png",
      "width": 1280,
      "height": 4200
    }
  }
}
```

#### 8.5.1 截图直接落盘（`save_path`）

Agent 反复抓多张大图时,base64 字符串动辄数 MB,使用 `save_path` 让 MCP
服务端直接写文件,响应里只回传 `saved_path`,显著降低带宽/内存占用。
`save_path` 必须是**绝对路径**,父目录不存在会自动创建。

请求：

```json
{
  "page_id": "p_8f2a3c91",
  "info": "screenshot",
  "params": {
    "full_page": true,
    "format": "png",
    "save_path": "/tmp/auto_screenshots/case_01/login_done.png"
  }
}
```

响应：

```json
{
  "code": 0,
  "message": "ok",
  "data": {
    "info": "screenshot",
    "data": {
      "format": "png",
      "byte_size": 432190,
      "full_page": true,
      "selector": "",
      "saved_path": "/tmp/auto_screenshots/case_01/login_done.png",
      "image_base64": ""
    }
  }
}
```

**注意事项**：
- `save_path` 必须为绝对路径,相对路径会被服务端拒绝(`1001 invalid param`)。
- 父目录会自动 `mkdir -p`,无需 caller 提前建。
- 文件权限 `0644`;同一路径多次截图会被覆盖。
- `save_path` 与 `image_base64` 互斥:显式指定 `save_path` 时只落盘、不回传 base64。

### 8.6 页面元信息

请求：

```json
{ "page_id": "p_8f2a3c91", "info": "page_meta" }
```

响应：

```json
{
  "code": 0,
  "message": "ok",
  "data": {
    "info": "page_meta",
    "data": {
      "page_id": "p_8f2a3c91",
      "url": "https://example.com/",
      "title": "Example Domain",
      "ready_state": "complete",
      "viewport": { "width": 1280, "height": 800, "devicePixelRatio": 2, "scrollX": 0, "scrollY": 0 },
      "user_agent": "Mozilla/5.0 ...",
      "languages": ["zh-CN", "zh", "en"],
      "created_at": "2026-06-24T09:14:55Z",
      "ws_state": [
        {
          "url": "wss://127.0.0.1:9100/ws?token=YOUR_TOKEN",
          "protocol": "",
          "ready_state": 1,
          "ready_state_name": "OPEN",
          "created_at": "2026-07-23T10:00:00.000Z",
          "updated_at": "2026-07-23T10:00:01.000Z"
        }
      ]
    }
  }
}
```

### 8.7 元素详情（含文本/边界框/属性）

```json
{
  "page_id": "p_8f2a3c91",
  "info": "elements",
  "params": { "selector": "#login-button", "attrs": ["id", "class", "data-testid"] }
}
```

响应（节选）：

```json
{
  "code": 0,
  "message": "ok",
  "data": {
    "info": "elements",
    "data": {
      "ok": true,
      "tag": "button",
      "count": 1,
      "index": 0,
      "attrs": { "id": "login-button", "class": "btn primary", "data-testid": "submit" },
      "text": "登录",
      "outer_html": "<button id=\"login-button\" ...>登录</button>",
      "rect": { "x": 100, "y": 200, "width": 120, "height": 36, "visible": true }
    }
  }
}
```

### 8.8 Network 过滤（GET + 4xx/5xx + 关键字）

```json
{
  "page_id": "p_8f2a3c91",
  "info": "network",
  "params": { "method": "GET", "status_min": 400, "url_contains": "/api/", "limit": 50 }
}
```

### 8.9 frame 树

```json
{ "page_id": "p_8f2a3c91", "info": "frame_tree" }
```

### 8.10 仅查询 URL（轻量便捷接口）

请求：

```json
{ "page_id": "p_8f2a3c91", "info": "url" }
```

响应：

```json
{
  "code": 0,
  "message": "ok",
  "data": {
    "info": "url",
    "data": { "url": "https://example.com/sample-room" }
  }
}
```

### 8.11 仅查询标题（轻量便捷接口）

请求：

```json
{ "page_id": "p_8f2a3c91", "info": "title" }
```

响应：

```json
{
  "code": 0,
  "message": "ok",
  "data": {
    "info": "title",
    "data": { "title": "Sample Room" }
  }
}
```

### 8.12 ping 探活（轻量级页面健康检查）

> 对应 UseReport/测试工具使用报告_20260902_141143 中期策略：
> "驱动在批次开始前先调用 ListChromePages + 一次 eval_js 探活"。
> 改为用 `info=ping` 替代 eval_js 探活：独立短超时 + 不抛 2002，
> 失败时返回 `ok=false` 而不是错误码，避免探活本身成为单点失败源。

请求：

```json
{ "page_id": "p_8f2a3c91", "info": "ping" }
```

响应（健康）：

```json
{
  "code": 0,
  "message": "ok",
  "data": {
    "info": "ping",
    "data": {
      "ok": true,
      "latency_ms": 3,
      "ready_state": "complete",
      "title": "Sample Room"
    }
  }
}
```

响应（超时，注意 `code` 仍为 0，靠 `ok` 字段判断）：

```json
{
  "code": 0,
  "message": "ok",
  "data": {
    "info": "ping",
    "data": {
      "ok": false,
      "latency_ms": 5001,
      "error": "context deadline exceeded",
      "timed_out": true
    }
  }
}
```

**字段说明**：

| 字段 | 类型 | 说明 |
|------|------|------|
| `ok` | bool | `true`=CDP 通道 + 页面 JS 都健康；`false`=链路异常 |
| `latency_ms` | int | 本次探活总耗时（含独立超时计时） |
| `ready_state` | string | `document.readyState`，仅 `ok=true` 时有值 |
| `title` | string | 当前 title，仅 `ok=true` 时有值 |
| `error` | string | 失败原因描述，仅 `ok=false` 时有值 |
| `timed_out` | bool | 是否命中独立超时（`ok=false` 时有值） |

**参数**：可选 `timeout_ms`（int，默认 5000）。`>0` 生效，覆盖默认 5s 独立预算；适合高频探活场景（如 1s 内快速失败）。
