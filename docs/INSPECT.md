# INSPECT.md — Inspect 模块详解

> 本文档详细描述 `LookChromePageInfo` 支持的所有 info 类型的实现细节。

---

## 1. 分派入口

```go
func DispatchInspect(e *PageEntry, info string, params map[string]any) (any, error)
```

路由到 14 个具体实现函数。`params` 为 nil 时内部自动初始化为空 map。

---

## 2. 事件采集类

### 2.1 console

```json
{"info": "console", "params": {"level": "error,warn", "limit": 50, "contains": "failed"}}
```

**数据源**: PageEntry.console 环形缓冲 (500 条)，由 `attachListeners` 的 `runtime.EventConsoleAPICalled` 事件填充。

**过滤参数**:
| 参数 | 类型 | 说明 |
|------|------|------|
| `level` | string/array | 按日志级别过滤 (log/warn/error/info/debug) |
| `contains` | string | 按文本子串过滤 |
| `limit` | int | 最大返回条数 (默认 100，上限 500) |
| `since` | string | RFC3339 时间戳，只返回该时间之后的事件 |

**返回结构**:
```json
{
  "events": [...],
  "count": 42,
  "collection_healthy": true,
  "last_event_at": "2026-08-28T10:30:00Z"
}
```

**采集健康度** (`collection_healthy`): 最近 60 秒内有新事件入队则为 `true`，否则 `false`。
提示 caller 采集可能停滞，建议改用 UI 断言 + 服务端日志 + 页内 fetch 探针。


### 2.2 network

```json
{"info": "network", "params": {"method": "GET,POST", "status_min": 200, "status_max": 299, "url_contains": "api"}}
```

**数据源**: PageEntry.network 环形缓冲 (500 条)，由 `RequestWillBeSent` + `ResponseReceived` + `FetchPaused`(blocked) 填充。

**过滤参数**:
| 参数 | 类型 | 说明 |
|------|------|------|
| `method` | string/array | 按 HTTP 方法过滤 (自动大写) |
| `status_min/status_max` | int | 按状态码范围过滤 |
| `url_contains` | string | URL 子串匹配 |
| `limit/since/contains` | — | 同 console |

**Phase 类型**: 仅暴露 `response` 和 `blocked` (request 阶段信息不完整，不对外暴露)。

**采集健康度**: 同 console，60s 阈值。

---

## 3. DOM 查询类

### 3.1 elements

```json
{"info": "elements", "params": {"selector": "#app", "attrs": ["class", "id"], "nth": 0}}
```

通过 JS `document.querySelectorAll` 获取元素详情：
- `tag`: 标签名
- `attrs`: 属性字典 (可按 `attrs` 参数过滤)
- `text`: innerText (可关闭)
- `outer_html`: outerHTML (可关闭)
- `rect`: `{x, y, width, height}` 边界框
- `visible`: 是否在视口内
- `count`: 匹配元素总数
- `nth`: 返回第几个匹配

**控制参数**: `include_rect` / `include_text` / `include_outer_html` (默认均 true)

### 3.2 dom

```json
{"info": "dom", "params": {"max_depth": 3, "node_count_limit": 2000}}
```

**保护机制**:
- `max_depth` 默认 3，硬上限 10 (防 SPA 深层序列化超时)
- `node_count_limit` 默认 2000，硬上限 5000 (防 React 容器节点序列化阻塞)
- 超限时返回 `truncated=true` + `collected_nodes` 已收集数

**特殊 selector**: 指定非 `html` 的 selector 时，直接返回 `outerHTML` (避免遍历整棵 DOM 树)。

---

## 4. 存储类

### 4.1 localstorage / sessionstorage

```json
{"info": "localstorage", "params": {"prefix": "app_", "keys": ["token", "user"]}}
```

通过 JS 读取全量 storage，支持三种过滤模式：
- `keys`: 精确匹配 key 列表
- `prefix`: key 前缀匹配
- `contains`: key 子串匹配

### 4.2 cookies

```json
{"info": "cookies", "params": {"name": "session", "domain": ".example.com"}}
```

通过 CDP `network.GetCookies()` 获取，按 `name` (精确) 和 `domain` (子串) 过滤。

---

## 5. 截图类

### 5.1 screenshot

```json
{"info": "screenshot", "params": {"format": "jpeg", "quality": 80, "full_page": true, "selector": "#main"}}
```

| 参数 | 默认 | 说明 |
|------|------|------|
| `format` | "png" | png 或 jpeg |
| `quality` | 90 | JPEG 质量 (1-100) |
| `full_page` | true | 全页截图 (超出视口) |
| `selector` | — | 指定元素截图 (优先级高于 full_page) |

返回 `{format, image_base64, byte_size, full_page, selector}`。

实现位于 `chrome_inspect_screenshot.go`：`inspectScreenshot` (POST 语义，返回 base64)
与 `captureScreenshotRaw` (返回原始字节) 共用同一份 CDP 捕获逻辑。

### 5.2 浏览器直开截图与截图画廊（人类向 GET 接口）

| 接口 | 说明 |
|------|------|
| `GET /Screenshot?page_id=<id>&full_page=1&format=png&quality=80&token=<auth_token>` | 返回**原始图片字节**（`image/png` / `image/jpeg`），浏览器地址栏或 `<img>` 直接渲染；失败时回落到标准 JSON 信封 |
| `GET /Screenshots?token=<auth_token>` | 自包含 HTML 画廊：列出全部受管页面并内嵌实时缩略图 |

两个接口复用 `captureScreenshotRaw`，行为与本节的 `info=screenshot` 一致；
认证额外接受 `?token=` 与 `SameSite=Strict` 会话 Cookie，且页面标记中不会出现 token。
完整说明见 [`SCREENSHOT_WEB.md`](./SCREENSHOT_WEB.md)。

---

## 6. 性能类

### 6.1 performance

```json
{"info": "performance", "params": {"action": "start"}}
{"info": "performance", "params": {"action": "stop"}}
{"info": "performance", "params": {"action": "snapshot"}}
```

- `start`: 启动 CDP Tracing
- `stop`: 停止 Tracing (当前构建仅返回空事件)
- `snapshot` / 空: 调用 `inspectMetrics()` 获取 Performance API 数据

### 6.2 metrics

```json
{"info": "metrics"}
```

返回 `performance.getEntriesByType('navigation')` + `performance.getEntriesByType('paint')`，包含页面加载时间线。

### 6.3 lighthouse

```json
{"info": "lighthouse"}
```

Stub 实现：返回 `{supported: false, note: "..."}`。完整功能需要外部安装 `lighthouse` CLI。

---

## 7. 页面元数据类

### 7.1 page_meta

```json
{"info": "page_meta"}
```

返回综合元数据：
```json
{
  "page_id": "p_8f2a3c91",
  "title": "Example",
  "url": "https://example.com",
  "ready_state": "complete",
  "viewport": {"width": 1920, "height": 1080, "devicePixelRatio": 1, "scrollX": 0, "scrollY": 0},
  "user_agent": "Mozilla/5.0 ...",
  "languages": ["zh-CN", "zh", "en"],
  "created_at": "2026-08-28T10:00:00Z",
  "ws_state": [{"url": "wss://...", "ready_state_name": "OPEN", ...}]
}
```

**ws_state**: 通过 `wsHookScript` 注入的 WebSocket 注册表 (`window.__gwdt_ws`)，最多记录 20 条。

### 7.2 frame_tree

```json
{"info": "frame_tree"}
```

返回 CDP `page.GetFrameTree()` 的嵌套结构，包含 frame ID/URL/security origin/parent 等。

### 7.3 viewport

```json
{"info": "viewport"}
```

轻量视口信息：`{width, height, devicePixelRatio, scrollX, scrollY, scrollWidth, scrollHeight}`。

### 7.4 url / title

最轻量接口，仅返回当前 URL 或 title，适合高频轮询。

---

## 8. 通用过滤逻辑 (`filterAndLimitEvents`)

console 和 network 共用的泛型过滤函数：

```
events → level/contains 过滤 → since 时间窗 → limit 截断 (倒序取最后 N 条)
```

- `level`: lowercased set 匹配
- `contains`: text 或 url 子串匹配
- `since`: RFC3339 / RFC3339Nano 时间解析
- `limit`: 默认 100，上限 500
