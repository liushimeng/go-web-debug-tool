# SCREENSHOT_WEB.md — 浏览器直开截图与截图画廊

> 本文描述根工程（CDP 调试模式）新增的两个 **人类向** GET 接口：
> `GET /Screenshot`（直接返回图片字节）与 `GET /Screenshots`（截图画廊）。
> Agent 自动化请继续使用 `POST /LookChromePageInfo info=screenshot`
> （见 [`MCP_LookChromePageInfo_Def.md`](../MCP_LookChromePageInfo_Def.md)）。
> 本文只覆盖静态截图；把操作过程录成视频用 `POST /ControlChromePage action=record`，
> 见 [`RECORDING.md`](./RECORDING.md)。

---

## 1. 为什么需要这两个接口

`POST /LookChromePageInfo` 返回的是 `base64` 字符串。人在排错时更想**直接用浏览器打开一张图**，
而不是把 base64 拷进某个在线工具。因此新增：

| 接口 | 方法 | 用途 |
| --- | --- | --- |
| `/Screenshot` | GET | 返回**原始图片字节**（`image/png` / `image/jpeg`），浏览器地址栏或 `<img>` 直接渲染 |
| `/Screenshots` | GET | 返回一个自包含 HTML 画廊，列出全部受管页面并内嵌实时缩略图 |

两个接口复用 `captureScreenshotRaw`（`chrome_inspect_screenshot.go`），
与 POST 接口走**同一份捕获逻辑**，行为完全一致。

---

## 2. `GET /Screenshot`

```
GET http://<listen_host>:<listen_port>/Screenshot?page_id=<id>&full_page=1&format=png&quality=80&token=<auth_token>
```

### 2.1 Query 参数

| 参数 | 类型 | 默认 | 说明 |
| --- | --- | --- | --- |
| `page_id` | string | — | **必填**。受管页面 ID，形如 `p_8f2a3c91`（`/ListChromePages` 返回）。 |
| `full_page` | bool | `true` | `1/true/yes/on` 为真，`0/false/no/off` 为假。与 POST 接口默认值一致。 |
| `format` | string | `png` | `png` 或 `jpeg`，其它值返回 `1001`。 |
| `quality` | int | `90` | 仅 jpeg 有效，1-100。越界时按 POST 接口语义回落到默认值。 |
| `selector` | string | — | 可选。元素截图，优先级高于 `full_page`；chromedp 元素截图始终编码为 PNG。 |
| `token` | string | — | 可选。**仅当 `auth_token` 非空时需要**，见 §4。 |

### 2.2 成功响应

- `Content-Type: image/png` 或 `image/jpeg`
- `Content-Length: <字节数>`
- 安全响应头：`Cache-Control: no-store`、`X-Content-Type-Options: nosniff`、
  `X-Frame-Options: DENY`、`Referrer-Policy: no-referrer`
- 响应体就是图片字节本身，**不是** JSON 信封。

### 2.3 失败响应

失败时返回**标准 JSON 信封**（与其它接口一致的 `{code,message,data}` 结构，HTTP 状态仍为 200）：

```json
{ "code": 2000, "message": "page_id not found" }
```

| 错误码 | 触发条件 |
| --- | --- |
| `1001` | `page_id` 缺失 / `format` 非法 / `quality` 非整数 / `full_page` 不是布尔值 |
| `1002` | `auth_token` 非空但请求未携带凭据 |
| `2000` | `page_id` 不存在 |
| `2001` | 页面已断开或已关闭 |
| `2002` | CDP 截图执行失败 |
| `3000` | 内部错误 |

---

## 3. `GET /Screenshots`

```
GET http://<listen_host>:<listen_port>/Screenshots?token=<auth_token>
```

返回 `Content-Type: text/html; charset=utf-8` 的自包含页面：

- 每个受管页面一张卡片：`page_id`、标题、URL、状态、创建时间；
- 一张**实时缩略图**（`<img src="/Screenshot?...">`，视口范围、JPEG q60）；
- 两个链接：「视口截图」「整页截图」，分别打开 JPEG 视口图与 PNG 全页图。

安全属性：

- 所有动态值（标题 / URL / page_id）都经 `html/template` 转义；
- 缩略图 URL 是**同源相对路径**，页面标记里**永远不出现 auth token**；
- 响应头带 `X-Frame-Options: DENY`、`X-Content-Type-Options: nosniff`、
  `Cache-Control: no-store`、`Referrer-Policy: no-referrer`；
- 这两个 GET 接口**不走 CORS 中间件**，第三方网页无法跨源拉取截图。

---

## 4. 认证：为什么用 Cookie 而不是 URL Token

浏览器在地址栏打开链接、或者加载 `<img>` 时**无法自定义请求头**，因此无法直接使用
`Authorization: Bearer <token>`。本项目的做法是：

1. 人工第一次打开画廊时带上 `?token=<auth_token>`；
2. 服务端校验通过后下发一个 **HttpOnly + SameSite=Strict** 的会话 Cookie
   （`gwdt_screenshot_token`）；
3. 画廊里的 `<img>` / `<a>` 请求由浏览器自动带上该 Cookie；
4. 因此**页面标记里永远不需要、也不会出现 token**。

`GET /Screenshot` 同时接受三种凭据，按以下顺序取用：

| 顺序 | 来源 | 适用场景 |
| --- | --- | --- |
| 1 | `Authorization: Bearer <token>` | 程序化调用（curl / 脚本） |
| 2 | `X-Auth-Token: <token>` | 程序化调用 |
| 3 | `?token=<token>` | 浏览器地址栏首次访问 |
| 4 | Cookie `gwdt_screenshot_token` | 画廊内嵌缩略图 |

> `auth_token` 为空（默认配置）时，两个接口都不需要任何凭据。
> 带 `?token=` 打开画廊会进入浏览器历史记录，请自行清理。

---

## 5. 与插件模式（非 CDP）的区别

| 能力 | 根工程（CDP） | 插件模式（非 CDP） |
| --- | --- | --- |
| 全页截图 | ✅ `captureBeyondViewport` 一次成型 | ✅ 滚动 + 分段拼接（见插件 README §4.2） |
| 浏览器直开链接 | ✅ `GET /Screenshot` | ❌（插件只服务 JSON 信封） |
| 截图画廊 | ✅ `GET /Screenshots` | ❌ |
