# GoWebDebugTool Chrome 插件模式（非 CDP）

> 目录标识：`chrome_plugin_none_cdp`
> Agent 自动加载入口：[`CLAUDE.md`](./CLAUDE.md) / [`AGENTS.md`](./AGENTS.md)（内容一致）

这是 GoWebDebugTool 的第二种工作模式：通过 MV3 Chrome 扩展和本地 Go 桥接进程，在用户**正常、可见、日常使用的 Chrome**中读取和操作显式受管的标签页。

- 不使用 Chrome DevTools Protocol，不使用 `chrome.debugger`，不启动远程调试端口。
- 不需要独立沙盒、Headless Chrome 或专用浏览器 Profile。
- 仅后台 Service Worker + 按需 `chrome.scripting.executeScript`；除受管页面内的隔离世界标识组件外，没有常驻 content script、页面 DOM 节点、固定页面全局变量或 web accessible resources。
- 只用于用户有权访问的页面。登录、短信、验证码和人工核验必须由人完成，不提供绕过。
- 降低 CDP 特征不等于“不可检测”；站点仍可根据行为、频率、账号、IP 和页面副作用进行识别。

深度 Console、Network 响应体、Performance Trace、可信输入仍属于根工程的 CDP 调试模式，本插件不宣称替代 DevTools。全页截图通过「滚动 + 分段拼接」实现（见 §4.4），效果等价但不等同于 CDP 的 `captureBeyondViewport`。

## 1. 组成

```text
Agent / curl / MCP Client
        │ HTTP Bearer Token 或 stdio MCP
        ▼
gowebplugin ───── WebSocket（固定扩展 Origin + 首包 Token）
        ▼
MV3 Service Worker ───── 按需脚本注入
        ▼
日常 Chrome 中显式受管的 Tab
```

目录：

- `manifest.json`、`service_worker.js`、`page_operation.js`：扩展。
- `options.html`、`options.js`：桥接地址和连接状态。
- `bridge/`：配置、REST、WebSocket、HTTP client、MCP。
- `cmd/gowebplugin/`：桥接和独立 MCP 的统一可执行入口。
- `CLAUDE.md` / `AGENTS.md`：Agent Tools 自动加载入口（内容一致）。

## 2. 构建和启动

在 `go-web-debug-tool` 根目录执行：

```bash
go build -o /tmp/gowebplugin ./chrome_plugin_none_cdp/cmd/gowebplugin
/tmp/gowebplugin -c /tmp/gowebplugin-bridge.conf
```

默认地址为 `127.0.0.1:29100`。首次启动生成 256 bit 随机 `auth_token`，配置文件权限为 `0600`。不要将 Token 写入网页、截图、日志或提交到仓库。

可选配置项：`managed_idle_close_ms`（受管 Tab 空闲自动关闭阈值，默认 `900000` 即 15 分钟，`0` 关闭）。

生产使用建议把配置放在仓库外；仓库内的 `./chrome_plugin_none_cdp/bridge.conf` 默认路径已加入 `.gitignore`。

### 安装到日常 Chrome

1. 打开 `chrome://extensions`。
2. 开启“开发者模式”。
3. 选择“加载已解压的扩展程序”，选择本目录 `chrome_plugin_none_cdp`。
4. 保持桥接进程运行。扩展通过本地 POST 配对和 WebSocket 自动连接。
5. 修改扩展源码后，在扩展卡片上点一次“重新加载”；`manifest.json` 变化也必须重载。

> 部分新版品牌 Chrome 会忽略 `--load-extension`，所以正常安装入口是 `chrome://extensions`，不是命令行自动加载，也不是 CDP 安装。

检查连接（Token 从配置读取，不要硬编码到共享脚本）：

```bash
curl -X POST http://127.0.0.1:29100/v1/status \
  -H 'Authorization: Bearer <token>' \
  -H 'Content-Type: application/json' -d '{}'
```

正常响应包含：

```json
{
  "code": 0,
  "message": "ok",
  "data": {
    "extension_connected": true,
    "extension_id": "dmjbeokdnjmfaijgcalbplhceclaepgd",
    "extension_version": "0.4.0",
    "mode": "chrome_extension_none_cdp"
  }
}
```

## 3. 受管标签页与明显标识

插件默认**不读取、不注入、不列出**日常 Chrome 中的其他标签页。

- 只有通过 `POST /v1/pages/new` 或受管页面的 `new_tab` 创建的 Tab 才进入受管集合。
- 受管 Tab 的页面标题显示为 `GoWebDebugTool | 原标题`，并替换为红色 G favicon。
- 受管 Tab 自动加入 Chrome 原生**红色标签组**，组标题为 `GoWebDebugTool`；这是标签栏上最直接、最不会丢失的标识。同一窗口的分组操作在 Service Worker 内串行执行，多个脚本并发建页不会互相拆组（早期版本会偶发 `No group with id`）。
- 插件监听受管 Tab 的标题、URL 和加载状态；SPA 修改标题后会重新加前缀。
- `POST /v1/pages/list` 只返回仍存在的受管 Tab。
- 即使知道其他 Tab 的数字 ID，也不能对其执行读取、导航、点击、截图或关闭操作。
- `control` 的 `action=detach` 会移除标题前缀、favicon 和标签组并解除接管，Tab 保持打开且恢复普通状态；保留 `page_id` 的调用方可用 `action=attach` 显式重新接管。
- 受管状态使用 `chrome.storage.local` 保存，浏览器启动事件会清空，避免复用失效的 Tab ID；浏览器整体重启后应重新创建目标页，不要沿用旧 `page_id`。

## 4. REST API

除扩展配对和 WebSocket 外，接口均为 `POST + JSON`，需要 `Authorization: Bearer <token>` 或 `X-Auth-Token`。统一返回 `{code,message,data}`。

| 路径 | 请求字段 | 用途 |
| --- | --- | --- |
| `/v1/status` | `{}` | 桥接与扩展连接状态 |
| `/v1/pages/list` | `{}` | 仅列出受管 Tab |
| `/v1/pages/new` | `url, active?, timeout_ms?` | 新建受管 Tab |
| `/v1/pages/control` | `page_id, action, params?` | 页面操作 |
| `/v1/pages/look` | `page_id, info, params?` | 页面读取 |
| `/v1/pages/close` | `page_id` | 关闭受管 Tab |
| `/v1/pages/close-all` | `{}` | **一次关闭全部受管 Tab**（管线收尾用，返回 `closed` 数量） |
| `/v1/pages/wait-human` | `page_id, ready, timeout_ms?, message?` | 等待人工处理后的条件 |
| `/v1/config` | `idle_close_ms` | 运行期设置「受管 Tab 空闲自动关闭」阈值并推送到扩展（毫秒，`0` 关闭） |

`page_id` 格式为 `ext_<tab_id>`，只在当前浏览器会话中有效。

**请求体读取顺序（调用方必读）**：所有需鉴权的接口在进入处理器之前先把请求体读完（上限 2 MiB，超出返回 `1000`），再把内存副本交给处理器。
这样做的原因是 `net/http` 对 `Connection: close` 的请求会在处理器返回后跳过未读请求体并直接关连接，套接字里残留未读字节时内核发 RST 而不是 FIN。
把请求体分两段发送的客户端（Python `http.client` 固定先发请求头、再发请求体）会因此偶发丢失响应，表现为回环上的 `ECONNRESET` / `WinError 10054`。
先读完请求体后，连接在任何情况下关闭时都已读空，调用方无需为此改用长连接或合并发送。

扩展重连（新连接顶替旧连接）时，旧连接上尚未返回的命令会立即以 `2100` 失败，而不是各自等到自己的超时。
桥接在发出 `hello_ok` 之前就发布新连接，因此调用方看到 `hello_ok` 后立即发出的命令不会被误判为「扩展未连接」。

### 4.0 受管 Tab 的资源回收（防泄漏）

采集 / 调试脚本崩溃或提前退出时，受管 Tab 会一直占着内存。插件内置两层回收：

1. **空闲自动关闭**：每个受管 Tab 记录最近一次被命令触碰的时间；超过 `managed_idle_close_ms`（配置项，默认 **15 分钟**，`0` 关闭）且**没有在途命令**的 Tab，由 Service Worker 每分钟的闹钟扫描自动关闭。任何对该 Tab 的 `control` / `look` / `wait` 都会重置计时；`wait-human` 进行中的 Tab 不会被回收。阈值可在 `bridge.conf` 里改，也可随时 `POST /v1/config {"idle_close_ms": 300000}` 热更新（写回配置文件并立即推送扩展）。
2. **一键关闭**：`POST /v1/pages/close-all`（MCP：`plugin_close_all_pages`）。建议每条管线在 `finally` 里调用：先逐个 `close` 自己用的 Tab，再 `close-all` 兜底。

`POST /v1/pages/list` 的每个页面带 `idle_ms`（已空闲毫秒）与 `busy`（是否有在途命令），便于排查；`POST /v1/status` 带 `managed_idle_close_ms`。

### 4.1 Action

| Action | 主要参数 | 说明 |
| --- | --- | --- |
| `navigate` | `url, timeout_ms?` | 导航并比较文档代次，避免把旧文档当成新页面 |
| `back` / `forward` / `reload` | `timeout_ms?` | 历史与刷新 |
| `activate` | 无 | 显式激活 Tab 并聚焦窗口 |
| `click` | `selector, index?` | 点击元素，支持开放 Shadow DOM 查询 |
| `input_text` / `clear_input` | `selector, text?, index?` | React 友好的原生 value setter + InputEvent |
| `select_option` | `selector, value/text/index/values` | 选择 `<select>` 选项 |
| `key_press` | `key, selector?, submit?` | 合成键盘事件，不是可信用户输入 |
| `scroll` / `scroll_to` | `selector` 或 `x/y` | 页面滚动 |
| `wait` | `wait_ms` 或条件 | 固定等待或条件等待 |
| `wait_for` | `timeout_ms, ready` | 条件全部成立后返回 |
| `eval_js` | `expression/script, world?, await_promise?` | 一次性 JS，见下文 |
| `new_tab` / `close_tab` | `url?` | 新建/关闭受管 Tab |
| `detach` / `attach` | 无 | 去标题前缀并解除接管，或显式重新接管已知 `page_id`，不关闭 Tab |
| `close_all`（仅 `/v1/pages/close-all`） | 无 | 关闭全部受管 Tab 并清空受管集合 |

### 4.2 Inspect

- `page_meta`、`url`、`title`、`ping`。
- `text`、`dom`、`elements`、`attributes`。
- `local_storage`、`session_storage`：可能包含敏感信息，只按需读取。
- `screenshot`：当前可见窗口 PNG；目标 Tab 必须 active，或传 `params.activate=true` 显式切换焦点。
  - `params.full_page=true` 时改为**全页截图**（滚动 + 分段拼接），参数见 §4.4。

`elements` 的 `count`/`returned_count` 是实际返回条数；`truncated=true` 表示被 `max_items` 截断。`index` 越界会报错，不会静默点击最后一个元素。

### 4.3 `eval_js` 返回值

固定 DOM 操作默认在 `ISOLATED` world。MV3 扩展 CSP 禁止隔离世界执行任意字符串 eval，因此 `eval_js` 只支持 `MAIN`（默认值），用于显式访问页面 JS 变量。MAIN world 的动态 eval 受页面 CSP 限制，失败时返回具体错误，固定 DOM 操作不受影响。

```json
{
  "code": 0,
  "data": {
    "ok": true,
    "result_type": "object",
    "value_json": "{\"answer\":42}",
    "truncated": false
  }
}
```

`value_json` 是 JSON 字符串；`undefined`、Promise、BigInt、函数和循环引用有显式标记，最大保留 1 MiB。`await_promise` 默认 `false`；`script` 按 async IIFE 执行并等待。桥接超时不会谎称已终止页面中的死循环，也不会自动重放可能非幂等的 JS。

### 4.4 全页截图（`info=screenshot` + `full_page`）

MV3 没有 `captureBeyondViewport`，扩展通过「滚动受管 Tab → 逐屏 `captureVisibleTab` → Go 桥接拼接」实现全页截图。

| 参数 | 类型 | 默认 | 说明 |
| --- | --- | --- | --- |
| `full_page` | bool | `false` | 置 `true` 走全页流程；默认仍是可见窗口截图。 |
| `max_height` | int | `20000` | 整页高度上限（CSS px），硬上限 `200000`。 |
| `scroll_step` | int | 视口高度 | 每次滚动的步长（CSS px）。小于视口高度会产生重叠，重叠部分按上报的滚动偏移裁掉。 |
| `activate` | bool | `false` | 为 `true` 时先激活 Tab 并聚焦窗口。 |

请求：

```json
{
  "page_id": "ext_693290908",
  "info": "screenshot",
  "params": { "full_page": true, "max_height": 12000 }
}
```

响应 `data`：

```json
{
  "mime_type": "image/png",
  "encoding": "base64",
  "data": "iVBORw0KGgo...",
  "url": "https://www.liepin.com/zhaopin/",
  "full_page": true,
  "page_height": 8420,
  "content_height": 8420,
  "viewport_height": 900,
  "viewport_width": 1440,
  "device_pixel_ratio": 2,
  "segment_count": 10,
  "segment_bytes": 7340032,
  "truncated": false,
  "truncated_reason": "",
  "segments": [
    { "index": 0, "scroll_y": 0, "viewport_height": 900, "width": 2880, "height": 1800, "offset_y": 0 }
  ]
}
```

- `data` 是**拼接后的整页 PNG** 的 base64（由 Go 桥接用标准库 `image/png` 合成，无新增依赖）。
- `segments` 是各分段的**几何信息**（不含 base64），便于调用方校验拼接是否正确。
- `page_height` 是最终图片对应的 CSS 高度；`content_height` 是页面真实内容高度。
- `truncated=true` 表示没有拍全，`truncated_reason` 取值：`max_height`（被 `max_height` 截断）、`byte_budget`（分段 base64 总量达到 48 MiB 上限）、`scroll_blocked`（页面无法滚动）。
- `device_pixel_ratio` / `viewport_*` 用于核对缩放。

限制与降级：

- 页面**无法滚动**（`overflow:hidden` 或滚动被拦截）时，退化为单张可见窗口截图，`page_height` 等于视口高度，`truncated_reason="scroll_blocked"`。
- 页面已经在视口内（一屏放下）时，同样只返回一张分段。
- 每段截图前会等待滚动稳定并等待视口内图片加载完成（懒加载内容），页面高度停止增长即结束拼接。
- 拼接画布超过 **4000 万像素**（`MaxStitchedPixels`）时返回错误码 `2103`，请调小 `max_height`。
- `sticky` / `fixed` 定位的页头页脚会在每一段中重复出现，这是滚动拼接方案的固有限制；需要严格整页请用根工程的 CDP 模式。
- 全页截图期间 Tab 必须是可见窗口的当前标签页，且请勿在采集过程中切换标签页。

### 4.5 错误码

统一信封 `{code,message,data}`，`code=0` 为成功。

| Code | 含义 |
| --- | --- |
| 0 | Success |
| 1000 | Invalid JSON body（含请求体超过 2 MiB、请求体读取超时） |
| 1001 | Missing/invalid parameter |
| 1002 | Unauthorized（Token 缺失或不匹配、Host/Origin 不合法） |
| 2000 | page_id 不存在，或该 Tab 未被受管 |
| 2002 | Action execution failed（动作执行失败） |
| 2100 | Chrome extension disconnected |
| 2101 | Command timeout |
| 2102 | Human wait timeout |
| 2103 | **Capture failed**：可见窗口截图失败，或全页拼接画布超过像素上限 |
| 3000 | Internal server error |

## 5. 人工等待

```json
{
  "page_id": "ext_123",
  "timeout_ms": 600000,
  "message": "请完成登录或验证码，不要关闭受管标签页",
  "ready": {
    "url_contains": "/zhaopin/",
    "selector": ".job-list",
    "ready_state": "complete"
  }
}
```

条件支持 `selector`、`selector_visible`、`text`、`url_contains`、`ready_state`，全部满足才返回。等待期间允许跨页导航；取消 MCP/HTTP 请求会向扩展发送取消，超时返回 `2102`。最大等待为一小时。

## 6. 独立 stdio MCP

```bash
/tmp/gowebplugin -mcp -c /tmp/gowebplugin-bridge.conf
```

MCP 客户端配置示例（路径按实际替换）：

```json
{
  "mcpServers": {
    "gowebplugin": {
      "command": "/tmp/gowebplugin",
      "args": ["-mcp", "-c", "/tmp/gowebplugin-bridge.conf"]
    }
  }
}
```

工具：`plugin_status`、`plugin_list_pages`、`plugin_new_page`、`plugin_control_page`、`plugin_look_page`、`plugin_close_page`、`plugin_close_all_pages`、`plugin_wait_human`。

MCP 工具调用并发执行，长人工等待不阻塞 `ping` 或 `notifications/cancelled`。截图为 MCP `image` content，不会只作为大段 base64 文本返回。

## 7. 安全与限制

- 仅允许 loopback 监听和配置的 Host；普通网页 Origin 无法调用 REST 或取得配对信息。
- WebSocket Origin 不是独立认证，仍需首包 Token；本地恶意进程可以伪造 Origin，因此 Token 配置文件也必须保护。
- `manifest.key` 是固定扩展 ID 的公钥，不是私钥。
- `<all_urls>` 仅用于页面注入和可见窗口截图；代码仍强制受管 HTTP/HTTPS Tab，不支持 `chrome://`、Chrome Web Store、受保护页面和跨源 iframe，首版只操作顶层 frame。
- DOM 合成事件不是 CDP 可信输入；系统文件选择器等控件需要人工操作。
- Service Worker 使用应用层 WebSocket 心跳和指数退避重连；断连后不会自动重放点击或 eval。
- Console、Network 响应体、Performance Trace、Lighthouse 和可信输入请使用 CDP 模式。

## 8. 测试

```bash
go test -race ./chrome_plugin_none_cdp/...
node --check chrome_plugin_none_cdp/service_worker.js
node --check chrome_plugin_none_cdp/page_operation.js
node --check chrome_plugin_none_cdp/options.js
```

真实网站用例、测试配置、Token、截图和采集结果必须放在子工程外。仓库测试不依赖真实 Chrome。
