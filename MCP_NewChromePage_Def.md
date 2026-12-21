# MCP_NewChromePage_Def — 新建 Chrome 页面

## 1. 用途

打开一个新的 Chrome 页面 (标签)，加载指定 URL，并返回服务端分配的 `page_id` 供后续 `/ControlChromePage`、
`/LookChromePageInfo`、`/CloseChromePage` 引用。

适用场景：
- Agent 任务开始时建立工作页面。
- 流程中需要额外的对照页面 (例如同时访问多个域名比对结果)。
- 主动新建，而非通过 `/ControlChromePage` 的 `action=new_tab` 由父页面派生。

## 2. URL

```
POST http://<listen_host>:<listen_port>/NewChromePage
Content-Type: application/json
```

若 `auth_token` 已配置，请求头必须携带 `Authorization: Bearer <token>` 或 `X-Auth-Token: <token>`，
否则返回 `1002`。详见 [`MCP_Proc_Def.md`](./MCP_Proc_Def.md) 第 3 节。

## 3. Request Body 参数表

| 字段 | 类型 | 必填 | 默认 | 说明 |
|------|------|------|------|------|
| `url` | string | 是 | — | 目标 URL，必须包含 scheme (`http://` 或 `https://`)，本地文件用 `file://`。 |
| `headless` | bool | 否 | 跟随配置 `chrome_headless` | 单次覆盖：是否以无头模式打开 (仅在首个页面创建 allocator 时生效；后续页面共享同一 Chrome)。 |
| `wait_until` | string | 否 | `"load"` | 页面就绪等待条件，可选：`"load"` (window.onload)、`"domcontentloaded"`、`"networkidle"`。 |
| `user_agent` | string | 否 | `""` | 自定义 User-Agent 字符串（页面级覆盖）：覆盖浏览器默认 UA，同时影响 `navigator.userAgent`。**只作用于主框架**，跨站 iframe 内的请求不跟随；需要全局生效（含跨站 iframe）时配置 `default_user_agent`。不传时用 `default_user_agent`，仍未配置则用 Chrome 原生 UA（`anti_detect=true` 且 headless 时为不含 `Headless` 的默认 UA，见 `MCP_Proc_Def.md` 6.4）。 |
| `block_resources` | string[] | 否 | `null` | 需要拦截的资源类型列表。支持的类型：`"image"`、`"stylesheet"`、`"font"`、`"media"`、`"script"`。拦截后页面加载更快，且可避免某些反爬检测。 |

## 4. Response Body 数据结构

成功响应：

```json
{
  "code": 0,
  "message": "ok",
  "data": {
    "page_id": "p_8f2a3c91",
    "title": "Example Domain",
    "final_url": "https://example.com/"
  }
}
```

若主文档已提交、但页面的 `load` 事件在 `page_timeout_seconds` 内没等到（典型场景：
某个第三方资源 CDN / 字体 / 埋点连接挂起），响应会额外带 `load_timeout: true`：

```json
{
  "code": 0,
  "message": "ok",
  "data": {
    "page_id": "p_8f2a3c91",
    "title": "Antibot",
    "final_url": "https://bot.sannysoft.com/",
    "load_timeout": true
  }
}
```

| 字段 | 类型 | 说明 |
|------|------|------|
| `page_id` | string | 形如 `p_xxxxxxxx`，Agent 应作为不透明字符串保存。 |
| `title` | string | 页面 `document.title`，等待条件命中后采集。 |
| `final_url` | string | 重定向后的最终 URL；可能与请求的 `url` 不同。 |
| `load_timeout` | bool | 可选，仅在「文档已提交但 load 事件超时」时出现。此时页面**可用**，但 DOM 可能尚未解析完，建议先 `WaitReady` / 轮询再取内容。 |

## 5. 行为说明

1. 服务端先检查全局 `max_pages`，若超限则返回 `2002`。
2. 通过 chromedp 创建新 Target，等待满足 `wait_until` 条件 (上限为 `page_timeout_seconds`)。
3. 将新页面注册到 `page_manager`，同时绑定 Console / Network 环形缓冲 (各 500 条)。
4. 订阅 `target.Created` 事件：若该页面之后弹出新 Tab，会自动登记并在后续接口的 `spawned_page_id` 字段回传。
5. 若 CDP 在创建过程中断开，服务端会重试一次重建 allocator；仍失败则返回 `2001`。
6. **容错导航**：等待 `load` 事件超时后，服务端会回落到「文档是否已提交」的探测
   （`document.readyState` + `document.documentElement` + 当前地址）。文档确实已经提交
   （地址不再是 `about:blank` 且根节点存在）时，按**成功**返回并置 `load_timeout: true`，
   不再丢弃已经打开的页面；文档根本没提交时才按导航失败处理（`2001`）。

## 6. 错误码示例

| Code | 触发条件 |
|------|----------|
| 1000 | 请求体不是合法 JSON |
| 1001 | `url` 缺失或不包含 scheme，或 `wait_until` 取值非法 |
| 1002 | 启用了 `auth_token` 但请求头缺失/不匹配 |
| 2001 | Chrome 不可达 / CDP 连接失败；或导航超时且**文档没有提交**（地址仍是 `about:blank` / 根节点缺失） |
| 2002 | 已达 `max_pages` 上限，或 `wait_until` 超时 |
| 3000 | 服务端内部异常 |

错误响应示例：

```json
{
  "code": 1001,
  "message": "missing required parameter: url",
  "data": null
}
```

## 7. 调用示例

### 7.1 请求 (最简)

```json
{
  "url": "https://example.com"
}
```

### 7.2 请求 (完整)

```json
{
  "url": "https://example.com/login",
  "headless": false,
  "wait_until": "networkidle"
}
```

### 7.3 成功响应

```json
{
  "code": 0,
  "message": "ok",
  "data": {
    "page_id": "p_8f2a3c91",
    "title": "Login — Example",
    "final_url": "https://example.com/login"
  }
}
```

### 7.4 失败响应 (超出 max_pages)

```json
{
  "code": 2002,
  "message": "max_pages reached: 32",
  "data": null
}
```
