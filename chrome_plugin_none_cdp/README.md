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
- `version.js`：扩展 ↔ 桥接的协议版本常量（hello 上报，与 `bridge/compat.go` 一致，测试断言）。
- `record_capture.js`、`record_offscreen.html`、`record_offscreen.js`、`record_worker.js`：网页录制（受管 Tab 采集、授权与帧回传）。
- `options.html`、`options.js`：桥接地址、连接状态与**版本匹配提示**（横幅 + 处理步骤 + 一键重载）。
- `bridge/`：配置、REST、WebSocket、HTTP client、MCP、版本匹配（`compat.go`）与诊断页（`status_page.go`）。
- `cmd/gowebplugin/`：桥接和独立 MCP 的统一可执行入口。
- `CLAUDE.md` / `AGENTS.md`：Agent Tools 自动加载入口（内容一致）。

## 2. 构建和启动

在 `go-web-debug-tool` 根目录执行：

```bash
go build -o /tmp/gowebplugin ./chrome_plugin_none_cdp/cmd/gowebplugin
/tmp/gowebplugin -c /tmp/gowebplugin-bridge.conf
```

**升级 / 重启共享桥接用脚本，不要手工 `go build -o /tmp/gowebplugin`**：本机 `go build -o` 是**原地覆盖**（inode 不变），在旧桥接运行时直接重建，macOS 会让运行中的旧进程因代码签名失效被 SIGKILL，等于把在途管线打断。`chrome_plugin_none_cdp/scripts/upgrade_bridge.sh`（默认 `-c /tmp/gowebplugin-bridge.conf -o /tmp/gowebplugin`）会：编译到 `<二进制>.new` → 查 `/v1/pages/list`，还有别人的受管页就拒绝（`-f` 强制）→ 停旧进程 → `mv` 换二进制 → 后台启动（日志 `/tmp/gowebplugin-bridge.log`）→ 等扩展重连并打印 `version_match`（扩展过旧时桥接已自动让它重载）。退出码：0 匹配；3 有受管页在用；5 桥接已起但扩展尚未连上 / 匹配。

默认地址为 `127.0.0.1:29100`。首次启动生成 256 bit 随机 `auth_token`，配置文件权限为 `0600`。不要将 Token 写入网页、截图、日志或提交到仓库。

可选配置项：`managed_idle_close_ms`（受管 Tab 空闲自动关闭阈值，默认 `900000` 即 15 分钟，`0` 关闭）、
`recording_dir`（网页录制默认输出目录，默认配置文件旁的 `recordings/`）、
`auto_reload_outdated_extension`（浏览器里的扩展落后于桥接时自动让扩展重载一次，默认 `true`；见 §4.7）。

生产使用建议把配置放在仓库外；仓库内的 `./chrome_plugin_none_cdp/bridge.conf` 默认路径已加入 `.gitignore`。

### 安装到日常 Chrome

1. 打开 `chrome://extensions`。
2. 开启“开发者模式”。
3. 选择“加载已解压的扩展程序”，选择本目录 `chrome_plugin_none_cdp`。
4. 保持桥接进程运行。扩展通过本地 POST 配对和 WebSocket 自动连接。
5. 修改扩展源码后，在扩展卡片上点一次“重新加载”；`manifest.json` 变化也必须重载。扩展运行 ≥ 0.5.0 之后，改 Service Worker 脚本只需 `POST /v1/extension/reload`，它会自行重载（重新读取 manifest 与脚本）后重连桥接；从更早的版本首次升级到 0.5.0 仍要在 `chrome://extensions` 手动点一次。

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
    "extension_version": "0.9.2",
    "bridge_version": "0.9.2",
    "status_page": "http://127.0.0.1:29100/",
    "auto_reload_outdated_extension": true,
    "extension_instance_id": "ded19708a9de0d8f",
    "extension_instances": [
      {"instance_id": "ded19708a9de0d8f", "extension_version": "0.9.2", "state": "active", "last_seen": "2026-12-31T03:40:00Z"}
    ],
    "extension_busy_rejects": 0,
    "version_match": {
      "match": "ok", "compatible": true, "reload_advised": false,
      "bridge_version": "0.9.2", "protocol_version": 1, "min_extension_version": "0.5.0",
      "extension_version": "0.9.2", "extension_protocol_version": 1, "extension_capabilities": ["…"], "hint": ""
    },
    "mode": "chrome_extension_none_cdp"
  }
}
```

**版本匹配（≥ 0.8.0，详见 §4.7 与 [`../docs/EXTENSION_VERSION_MATCH.md`](../docs/EXTENSION_VERSION_MATCH.md)）**：桥接按扩展上报的版本 / 协议 / 能力清单判定 `version_match.match`（`ok` / `extension_outdated` / `extension_too_old` / `bridge_outdated` / `protocol_mismatch` / `unknown` / `disconnected`），`hint` 是给用户的中文处理步骤。不匹配时旧扩展不认识的命令在桥接就被拒（`2105`，`data.hint` 同文）；扩展落后于桥接（≥ 0.5.0）时桥接自动让扩展重载一次；`GET http://127.0.0.1:29100/` 是不依赖扩展的诊断页。Chrome 里加载的扩展落后于磁盘源码时仍带早期字段 `extension_outdated: true`。

**桥接重启后 `extension_connected:false` 的常见原因**：MV3 Service Worker 已休眠，旧的重连退避早就走完，没有新事件再唤醒它。此时**不需要重装扩展、也不需要重启 Chrome**，在 Chrome 里打开一次扩展选项页 `chrome-extension://<extension_id>/options.html` 即可唤醒 Service Worker 并立即重连（选项页脚本会发 `bridge_status` 消息）。桥接换配置（新 Token）不会导致配对失败——扩展每次连接都先走 `/v1/extension/bootstrap` 取当前 Token。

配置文件在桥接运行期间被清理（如 `/tmp` 被清空）时，运行中的 Token 无法找回：重启桥接即可，新配置会生成新 Token，扩展自动重新配对并重连。

## 3. 受管标签页与明显标识

插件默认**不读取、不注入、不列出**日常 Chrome 中的其他标签页。

- 只有通过 `POST /v1/pages/new` 或受管页面的 `new_tab` 创建的 Tab 才进入受管集合。
- 受管 Tab 的页面标题显示为 `GoWebDebugTool | 原标题`，并替换为红色 G favicon。
- 受管 Tab 自动加入 Chrome 原生**红色标签组**，组标题为 `GoWebDebugTool`；这是标签栏上最直接、最不会丢失的标识。同一窗口的分组操作在 Service Worker 内串行执行，多个脚本并发建页不会互相拆组（早期版本会偶发 `No group with id`）。
- 插件监听受管 Tab 的标题、URL 和加载状态；SPA 修改标题后会重新加前缀。
- `POST /v1/pages/list` 只返回仍存在的受管 Tab。首次导航尚未提交的 Tab（还在解析 / 连接，`url` 为空）按**目标地址**列出并标 `committed=false`、`pending_url=<目标地址>`，这样调用方既能按地址对账复用，也能关闭它；此时除 `close` 外的命令返回 `2000`。
- `POST /v1/pages/close` 只要求 Tab 受管且仍存在，尚未提交、停在 `about:blank` 或错误页的 Tab 同样可以关闭。
- 即使知道其他 Tab 的数字 ID，也不能对其执行读取、导航、点击、截图或关闭操作。
- `control` 的 `action=detach` 会移除标题前缀、favicon 和标签组并解除接管，Tab 保持打开且恢复普通状态；保留 `page_id` 的调用方可用 `action=attach` 显式重新接管。
- 受管状态使用 `chrome.storage.local` 保存，浏览器启动事件会清空，避免复用失效的 Tab ID；浏览器整体重启后应重新创建目标页，不要沿用旧 `page_id`。

## 4. REST API

除扩展配对、WebSocket 与诊断页外，接口均为 `POST + JSON`，需要 `Authorization: Bearer <token>` 或 `X-Auth-Token`。统一返回 `{code,message,data}`。

| 路径 | 请求字段 | 用途 |
| --- | --- | --- |
| `GET /` | 无（无 Token） | **版本匹配诊断页**（给人看）：桥接 / 扩展版本、匹配结果与分场景处理步骤，每 5 秒自动刷新；不含 Token 与受管页地址 |
| `/v1/status` | `{}` | 桥接与扩展连接状态、`version_match`（见 §4.7）、扩展实例列表（见 §4.8） |
| `/v1/pages/list` | `{}` | 仅列出受管 Tab |
| `/v1/pages/new` | `url, active?, timeout_ms?, keep_failed?` | 新建受管 Tab（导航落在错误页时默认关闭该 Tab，`keep_failed=true` 保留） |
| `/v1/pages/control` | `page_id, action, params?` | 页面操作 |
| `/v1/pages/look` | `page_id, info, params?` | 页面读取 |
| `/v1/pages/close` | `page_id` | 关闭受管 Tab |
| `/v1/pages/close-all` | `{}` | **一次关闭全部受管 Tab**（管线收尾用，返回 `closed` 数量） |
| `/v1/pages/wait-human` | `page_id, ready, timeout_ms?, message?` | 等待人工处理后的条件 |
| `/v1/config` | `idle_close_ms` | 运行期设置「受管 Tab 空闲自动关闭」阈值并推送到扩展（毫秒，`0` 关闭） |
| `/v1/extension/reload` | `{}` | 让扩展自行重载，磁盘上的新脚本生效后重连桥接（需当前运行的扩展 ≥ 0.5.0；在途命令会以 `2100` 失败） |
| `/v1/extension/prefer` | `instance_id`（必填，空串取消） | 指定首选扩展实例（≥ 0.8.1，见 §4.8）：它下次来连接时顶替当前在线的实例，其余实例等待 |

`page_id` 格式为 `ext_<tab_id>`，只在当前浏览器会话中有效。

**请求体读取顺序（调用方必读）**：所有需鉴权的接口在进入处理器之前先把请求体读完（上限 2 MiB，超出返回 `1000`），再把内存副本交给处理器。
这样做的原因是 `net/http` 对 `Connection: close` 的请求会在处理器返回后跳过未读请求体并直接关连接，套接字里残留未读字节时内核发 RST 而不是 FIN。
把请求体分两段发送的客户端（Python `http.client` 固定先发请求头、再发请求体）会因此偶发丢失响应，表现为回环上的 `ECONNRESET` / `WinError 10054`。
先读完请求体后，连接在任何情况下关闭时都已读空，调用方无需为此改用长连接或合并发送。

扩展重连（新连接顶替旧连接）时，旧连接上尚未返回的命令会立即以 `2100` 失败，而不是各自等到自己的超时。
在线连接断开（Chrome 回收 Service Worker、扩展重载）时，在途命令同样立即以 `2100 extension disconnected` 失败；**失败的命令不会被执行两次**。
顶替只发生在同一实例重连、首选实例到来、或在线实例已经没有回包时（见 §4.8）；别的配置文件里的实例来连接不会顶替健康的在线连接。
桥接在发出 `hello_ok` 之前就发布新连接，因此调用方看到 `hello_ok` 后立即发出的命令不会被误判为「扩展未连接」。

**在途命令撞上 `2100` 时调用方的标准做法**（2026-12-27 预测市场采集实测：单个受管页、刷新存量进行到 3700 / 13536 时扩展进程被重载，1 秒内已重连，采集器却因这一条 2100 整批中止）：

- **只读命令**（`look`、读取用的 `eval_js`、`close`）：轮询 `/v1/status` 等 `extension_connected` 恢复，再**原样重发**；重发次数设上限（如 3 次，每次最多等 60 秒），超限仍失败才报错。受管页的 `page_id` 在 Service Worker 重启、扩展重载后仍然有效，不必重建页面；受管集合存在 `chrome.storage.local`，脚本里正在跑的那一条不会被执行第二次。
- **有副作用的命令**（点击、输入、导航）不自动重发，由调用方按业务判断；`new` 按地址在 `pages/list` 里对账后再决定是否重建（见 §4.6）。
- 重发要兜在**每一条**经过桥接的命令上，不能只兜导航：长采集里断连多半落在页面读取、条件等待或收尾的 `pages/list` 上。
- 桥接日志带实例 ID，据此分清是哪一种断连：`extension connected: instance=<实例> version=… replaced=<被顶替的实例>`、`extension link lost: instance=<实例>（在途命令已以 2100 失败）`。`link lost` 之后同一实例紧跟着 `connected` 是 Chrome 回收 Service Worker 或扩展重载；换成另一个实例 ID 则是别的配置文件顶上来（§4.8）。

### 4.0 受管 Tab 的资源回收（防泄漏）

采集 / 调试脚本崩溃或提前退出时，受管 Tab 会一直占着内存。插件内置两层回收：

1. **空闲自动关闭**：每个受管 Tab 记录最近一次被命令触碰的时间；超过 `managed_idle_close_ms`（配置项，默认 **15 分钟**，`0` 关闭）且**没有在途命令**的 Tab，由 Service Worker 每分钟的闹钟扫描自动关闭。任何对该 Tab 的 `control` / `look` / `wait` 都会重置计时；`wait-human` 进行中的 Tab 不会被回收。阈值可在 `bridge.conf` 里改，也可随时 `POST /v1/config {"idle_close_ms": 300000}` 热更新（写回配置文件并立即推送扩展）。
2. **一键关闭**：`POST /v1/pages/close-all`（MCP：`plugin_close_all_pages`）。建议每条管线在 `finally` 里调用：先逐个 `close` 自己用的 Tab，再 `close-all` 兜底。

`POST /v1/pages/list` 的每个页面带 `idle_ms`（已空闲毫秒数）与 `busy`（是否有在途命令），便于排查；`POST /v1/status` 带 `managed_idle_close_ms`。`idle_ms` 从该页**最后一条命令结束时**起算（`list` 自身不计入）：一条长命令（`wait`、`wait-human`、慢加载的 `navigate`）刚返回时 `idle_ms` 接近 0 是正常现象，不代表有别的调用方在占用该页。
3. **Service Worker 重启不误回收**（≥ 0.6.0）：最后触碰时间只在内存里，Service Worker 重启（内存回收、`/v1/extension/reload`）后会清空；扩展把重启时刻当作每个受管 Tab 的最后触碰，仍在使用的 Tab 由下一条命令重新计时，被遗弃的 Tab 最晚在一个空闲周期后回收，不会在重启后的第一次扫描里被整体关掉。

### 4.1 Action

| Action | 主要参数 | 说明 |
| --- | --- | --- |
| `navigate` | `url, timeout_ms?` | 导航并比较文档代次，避免把旧文档当成新页面；落在 Chrome 错误页上返回 `2004`（见 §4.6）。超时返回 `load_timeout=true`，其中 `committed=false` 表示新地址一直没提交、页面仍是旧文档 |
| `back` / `forward` / `reload` | `timeout_ms?` | 历史与刷新；同样可能返回 `2004` |
| `activate` | 无 | 显式激活 Tab 并聚焦窗口 |
| `click` | `selector, index?` | 点击元素，支持开放 Shadow DOM 查询 |
| `input_text` / `clear_input` | `selector, text?, index?` | React 友好的原生 value setter + InputEvent |
| `select_option` | `selector, value/text/index/values` | 选择 `<select>` 选项 |
| `key_press` | `key, selector?, submit?` | 合成键盘事件，不是可信用户输入 |
| `scroll` / `scroll_to` | `selector` 或 `x/y` | 页面滚动 |
| `wait` | `wait_ms` 或条件 | 固定等待或条件等待 |
| `wait_for` | `timeout_ms, poll_ms?, ready`（或平铺条件） | 条件全部成立后返回；条件见 §5（≥ 0.8.3 含 `title_contains` / `title_not_match` / `selector_absent` / `challenge`） |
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
- `fetch`（≥ 0.5.1）：**同源请求 / 下载**，在隔离世界里用固定函数执行，不经过字符串求值，页面 CSP 禁止 `unsafe-eval` 时也能用（`eval_js` 在这种页面上会报 `EvalError`）。只允许与当前页面同源的地址，跨源请求走 `eval_js`。
  - 文本：`{"url": "/api/list?page=2", "as_text": true, "credentials": "same-origin", "timeout_ms": 60000, "max_chars": 900000}` → `{"ok": true, "status": 200, "content_type": "…", "url": "…", "text": "…", "truncated": false}`。`max_chars` 默认 90 万、上限 800 万（≥ 0.6.0；一页 100 条带文件清单的列表接口约 70 万字符）。
  - 带请求体（≥ 0.6.0）：`method`（`GET` / `POST` / `PUT` / `PATCH` / `DELETE` / `HEAD`）+ `body`（字符串，或直接传 JSON 对象）+ `content_type`（有 `body` 且未指定时为 `application/json`）。不少站点的列表接口是 `POST` / `PUT` + JSON（如魔搭 `PUT /api/v1/dolphin/models`），而这些页面的 CSP 往往又禁止 `eval_js`，只能走这条通道：`{"url": "/api/v1/dolphin/models", "method": "PUT", "body": {"PageSize": 50, "PageNumber": 1}, "as_text": true}`。`GET` / `HEAD` 不允许带 `body`。
  - 自定义请求头（≥ 0.6.0）：`headers` 对象，只放行 `accept` / `accept-language` / `content-type` / `cache-control` / `pragma` / `x-requested-with` 与 `x-*`；`Cookie` / `Authorization` 等凭据头一律拒绝（登录态数据由人工在页面上操作），名字统一转小写。
  - 响应头（≥ 0.6.0）：`response_headers: true` 时结果带 `headers`（小写键）。分页游标（`Link: <…cursor=…>; rel="next"`）与限流信号（`Retry-After`、`RateLimit-*`）只在响应头里。
  - 挑战预热（≥ 0.8.2）：`challenge_status` 是「算挑战」的状态码数组（如 `[405]`）。瑞数 / nox 这类反爬对直接 `fetch` 返回只含 JS 挑战的小页面，受管 Tab **真实导航一次**才会跑挑战脚本、种下动态 cookie，之后同一请求立即 200。首次请求拿到 HTTP 响应且状态码在列表里 → 受管 Tab 导航到该地址一次（复用 `navigate` 的等待与超时规则：`timeout_ms` / `wait_ms`，默认 30000 ms）→ 原样重发一次 `fetch`；结果带 `warmup_navigated: true` 与 `first_status`（首次状态码）。**最多导航一次、重试一次，不循环**：重试仍是挑战状态码就原样返回第二次结果。导航失败（错误页 `2004`、超时未提交、Tab 关闭等）不抛错：原样返回首次响应，附 `warmup_navigated: false` 与 `warmup_error`。不传、空数组或非数组时行为与之前完全一致；网络中断（`status=0`）永不触发。桥接只透传参数、不重试，命令超时为这次导航多留一段。用法（`/v1/pages/look` 的 `info=fetch` 参数）：`{"info":"fetch","url":"/explore/all","challenge_status":[405]}`。
  - 二进制（PDF 等附件）：不传 `as_text`，可选 `max_bytes`（默认 60 MiB，上限 256 MiB）、`chunk_size`（默认 900000）。页内转 base64 后按片暂存，返回 `{"ok": true, "size": 123456, "chunks": 2, "token": "…"}`；再用 `fetch_chunk`（`token` + `index`）逐片取回拼接，最后 `fetch_clear`（`token`）清掉。页内最多同时保留两份下载，淘汰最旧的。
  - `credentials` 默认 `omit`；`same-origin` 只用于站点自己的匿名会话（翻页令牌），不得用于读取登录态数据。
  - 请求失败不抛错：`{"ok": false, "status": 403, "content_type": "", "url": "…", "error_text": "…"}`，`status=0` 表示网络中断、超时或超过 `max_bytes`（`error` 字段给出原因）；`error_text` 是响应正文开头 1000 字符（限流说明、参数错误 JSON），便于判断是该退避还是改参数。
  - 超时：`timeout_ms` 默认 60000、上限 600000（页内 AbortController）；桥接的命令超时跟随 `timeout_ms`（上限 `max_human_wait_ms`），不会被默认 60 秒的命令超时提前掐断（≥ 0.6.0）。

`elements` 的 `count`/`returned_count` 是实际返回条数；`truncated=true` 表示被 `max_items` 截断。`index` 越界会报错，不会静默点击最后一个元素。

### 4.3 `eval_js` 返回值

固定 DOM 操作默认在 `ISOLATED` world。MV3 扩展 CSP 禁止隔离世界执行任意字符串 eval，因此 `eval_js` 只支持 `MAIN`（默认值），用于显式访问页面 JS 变量。MAIN world 的动态 eval 受页面 CSP 限制，失败时返回具体错误，固定 DOM 操作不受影响。**同源取数与附件下载请优先用 `look info=fetch`**（§4.2）：它不依赖字符串求值，在脚本策略很严的页面（央行、政府站点常见的 `script-src` 不含 `unsafe-eval`）上照常可用。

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
- `captureVisibleTab` 有 **每秒 2 次**的 Chrome 配额：扩展对每次截图节流（相邻两次 ≥ 600 ms，含连续两张截图之间），配额错误再等一个间隔重试一次。
  2026-12-29 之前静态页面稳定太快，第二段截图距上一张不到 500 ms，整张全页截图以 `2103 … exceeds the MAX_CAPTURE_VISIBLE_TAB_CALLS_PER_SECOND quota` 失败。
- 拼接画布超过 **4000 万像素**（`MaxStitchedPixels`）时返回错误码 `2103`，请调小 `max_height`。
- `sticky` / `fixed` 定位的页头页脚会在每一段中重复出现，这是滚动拼接方案的固有限制；需要严格整页请用根工程的 CDP 模式。
- 全页截图期间 Tab 必须是可见窗口的当前标签页，且请勿在采集过程中切换标签页。

### 4.4.1 网页操作录制（`action=record`，0.7.0；0.9.0 反爬增强）

只录制**受管 Tab** 的操作过程，产出 H.264 MP4（`yuv420p`、`+faststart`，编码参数与 `html-video` 一致）；没有 ffmpeg 时退 MJPEG AVI。与根工程 CDP 模式使用相同的动作名、参数和结果结构，完整字段见 [`../docs/RECORDING.md`](../docs/RECORDING.md)。

| action | 用途 |
| --- | --- |
| `start_recording` | 开始后台录制，立即返回 `recording_id` |
| `stop_recording` | 停止并合成，最多等 `wait_ms`（封顶 55 s） |
| `recording_status` | 查询 `recording / encoding / ready / failed / idle` |
| `record` | `start` → 顺序执行 `steps` → `stop`，每步结果写入 `steps` |

```json
{
  "page_id": "ext_693290908",
  "action": "record",
  "params": {
    "source": "tab_capture", "fps": 15, "consent_timeout_ms": 120000,
    "wait_challenge_ms": 15000, "activate_tab": true, "punctuation_pause_ms": 180,
    "steps": [
      {"action": "input_text", "params": {"selector": "#q", "text": "关键词", "per_char_ms": 80}},
      {"action": "click", "params": {"selector": "#go"}},
      {"action": "wait", "params": {"duration_ms": 1500}}
    ]
  }
}
```

| `source` | 授权 | 帧率与用途 |
| --- | --- | --- |
| `tab_capture` | **activeTab 手势一次**：在受管 Tab 点 GoWebDebugTool 扩展图标，或按 `Alt+Shift+R` | 平滑采集；窗口被遮挡时 Chrome 会降到约 1 fps |
| `visible_tab` | 无 | `captureVisibleTab`，Chrome 配额 **≤2 次/秒**；只能当降级源 |
| `synthetic` | 无 | 确定性测试动画，验证「Worker → SW → 桥 → MP4」全链路 |
| `auto`（默认） | 同上 | 先试 `tab_capture`，未授权则降级 `visible_tab`，结果 `degraded=true` |

- 显式 `source=tab_capture` 未授权时返回 `2102`（`data.reason=capture_consent_timeout`）；`auto` 会降级并在 `reason` 说明。跨源导航后需要重新授权。
- 隐私：`visible_tab` 每次拍摄前检查目标 Tab 为 active 且窗口未最小化；`tab_capture` 起流后用 `getCapturedTabs()` 核对 tab id，不一致立即停轨失败。不会录制其他标签页或整个屏幕。
- 光标移动与点击涟漪只画在视频帧上，不注入页面 DOM/JS；`input_text` 支持 `per_char_ms` 逐字输入与 `punctuation_pause_ms` 标点停顿。
- **0.9.0 反爬参数**（旧扩展收到会被 `2105` 拒绝，不会静默忽略）：
  - `wait_challenge_ms`：第一步前、以及 `navigate`/`reload`/`back`/`forward` 之后自动 `wait_for {challenge:true}`；
    超时只记一条 `wait_challenge` 步骤，不中断录制；**只等待、不绕过**。
  - `capture_fallback`（默认 `true`）：`tab_capture` 的 `rec_track_ended` / `rec_error` 时自动降级
    `visible_tab` 继续录（只降级一次，`degraded=true` + `reason`），视频不中断。
  - `activate_tab` / `keep_foreground`：默认 `false`，显式开启才把受管 Tab/窗口拉到前台（`visible_tab`
    每 5 秒兜底一次）；不开启时与非 CDP 隐私规则一致——非 active/最小化不拍。
- 页面关闭或扩展断连时 `interrupted=true`，已收到的帧仍会合成。macOS 首次可能需要系统「屏幕录制」权限，只能人工允许。
- 默认输出到配置文件旁的 `recordings/`（`recording_dir` 可改）；`output_path` 必须是绝对路径。测试配置、Token 和录像放在仓库外。
- 录制客户端只关闭自己创建的 `page_id`，**不调用 `/v1/pages/close-all`**：共享桥上它会把其他会话的受管 Tab 一并关掉。

无需授权的自检：把上例 `source` 改成 `synthetic`、`steps` 只留 `wait`，应得到可解码的 MP4。

### 4.5 错误码

统一信封 `{code,message,data}`，`code=0` 为成功。扩展随失败返回的 `data`（如导航失败的目标地址、`page_id`）会原样出现在错误信封里。

| Code | 含义 |
| --- | --- |
| 0 | Success |
| 1000 | Invalid JSON body（含请求体超过 2 MiB、请求体读取超时） |
| 1001 | Missing/invalid parameter |
| 1002 | Unauthorized（Token 缺失或不匹配、Host/Origin 不合法） |
| 2000 | page_id 不存在，或该 Tab 未被受管；或 Tab 尚未提交到 HTTP/HTTPS 文档（`data.reason=not_committed`，可继续等） |
| 2002 | Action execution failed（动作执行失败） |
| 2004 | **Navigation failed**：导航落在 Chrome 错误页上，站点不可达（见 §4.6） |
| 2100 | Chrome extension disconnected |
| 2101 | Command timeout：桥接等待扩展超时；或导航超时仍未提交（`data.reason=not_committed`，见 §4.6）。桥接对 `navigate` / `new` / `wait_for` / `wait_human` 的预算是 `timeout_ms + 18 秒`，覆盖扩展在超时之外的开销（文档标记 4 秒 + `tabs.update` 最多 10 秒 + 收尾 `tabs.get` 3 秒；弹窗卡页时每轮 `check` 注入最多 15 秒），让调用方拿到扩展的结构化结果而不是这条笼统超时 |
| 2102 | Human wait timeout；或 `tab_capture` 等待 activeTab 授权超时（`data.reason=capture_consent_timeout`） |
| 2103 | **Capture failed**：可见窗口截图失败，或全页拼接画布超过像素上限 |
| 2104 | **Recording failed**：会话不存在/冲突、采集或合成失败、输出目录不可写 |
| 2105 | **Extension version mismatch**（≥ 0.8.0）：浏览器里的扩展与桥接 / 协议不匹配，或该扩展版本不认识这条命令；命令未发给扩展。`data.reason` / `data.hint` / `data.status_page` 给出原因与处理步骤（见 §4.7） |
| 3000 | Internal server error |

### 4.6 站点不可达与反爬页面（通用处理）

导航到一个打不开的地址（DNS 解析失败、主机不可达、连接被重置或超时、证书错误）时，标签页停在 Chrome 错误页：`status` 是 `complete`、`url` 仍是目标地址，看起来像「加载完了」，但任何脚本注入都会被拒绝。扩展识别这一状态并**立即**返回 `2004`，不再等到超时后当成「加载慢」：

```json
{
  "code": 2004,
  "message": "new failed: the tab is showing Chrome's error page for https://www.ssrn.com/ - the site is unreachable (DNS failure, host unreachable, connection reset or timeout, or TLS error)",
  "data": { "reason": "error_page", "page_id": "ext_412491063", "url": "https://www.ssrn.com/", "title": "www.ssrn.com" }
}
```

- `new` / `new_tab` / `navigate` / `reload` / `back` / `forward` 返回的 `2004` 表示**这次导航**失败；对已停在错误页的标签页再发 `look` / `eval_js` / 点击等命令，同样返回 `2004`（`page is not accessible` / `eval_js is not available`）。
- `new` / `new_tab` 失败时调用方拿不到 `page_id`、无从关闭，扩展直接把该标签页关掉；需要人工在浏览器里查看错误页时传 `keep_failed=true` 保留。`navigate` 等已有 `page_id` 的命令不代为关闭，由调用方 `close`。
- 标签页停在上一轮失败留下的错误页、而新导航尚未开始时，扩展最多等 1.5 秒：新导航开始就正常等待，否则才返回 `2004`。
- `2004` 是该地址的**终态**：同一地址重试结果相同。调用方应记录「不可达」并停下或换通道，由人工检查网络 / 域名 / 证书后再试。
- 连接超时的主机在超时之前不会出现错误页，只表现为 `2101`（`not_committed`）：同样按不可达处理，关掉标签页，不要原样重试（2026-12-08 实测：docs.iza.org 受管页 40 秒未提交，直连同样超时）。
- `wait_for` / `wait-human` 不会因为错误页提前失败：它们等到各自超时（`2101` / `2102`），`wait_for` 超时的 message 里带上错误页原因，便于人工修复网络后刷新页面继续。

**超时仍未提交**（`2101`）：到超时那一刻标签页还没提交到任何文档——站点很慢，或 DNS / 连接正在超时。返回

```json
{
  "code": 2101,
  "message": "new did not commit within 45000 ms: the tab is still loading or the site is unreachable (slow DNS, connection timeout): https://slow.example.net/",
  "data": { "reason": "not_committed", "page_id": "ext_412491065", "timeout_ms": 45000, "pending_url": "https://slow.example.net/" }
}
```

标签页保持打开，按目标地址出现在 `pages/list` 里（`committed=false`）。调用方可以按 `page_id` 用 `wait` / `wait_for` 继续等（等待期间页面提交后条件照常判断），也可以直接 `close`；对同一地址重试只会再等一个超时。

读取任意网站的通用流程与判定：

| 现象 | 信号 | 调用方处理 |
| --- | --- | --- |
| 站点不可达 | 导航返回 `2004`，错误信封 `data.reason=error_page` | 不重试、不绕过；记录后停下，人工排查网络 |
| 超时仍未提交 | 导航返回 `2101`，`data.reason=not_committed`，带 `page_id` | 按 `page_id` 继续等或 `close`；不要原样重试 |
| 页面仍在加载 | 导航成功但 `load_timeout=true` | 先看 `committed`：`false` 表示文档代次没变、页面仍停在上一页（旧文档），此时 `look text/dom` 读到的是**旧内容**，不要当成目标页解析；用 `wait`（`ready_state=complete` 或选择器）继续等，再读取 |
| 登录 / 验证码 / 人机验证 | 页面可读，正文开头是验证页 | `wait-human` 等人工完成，**不绕过** |
| 导航后落在人机挑战页（Cloudflare「Just a moment」、百度安全验证、极验滑块…） | `wait_for {"challenge":true}` 不成立，`failures` 带 `challenge_title=…` / `challenge_selector present` | 先等挑战自动过去（`timeout_ms` 15 s 左右），再等业务选择器；超时仍是挑战页就按登录 / 验证码处理停下等人工，不循环重试、不绕过（≥ 0.8.3）。标题词表 ≥ 0.9.2 含「验证码 / 滑动验证」：此前猎聘「安全中心-验证码」、51job「滑动验证页面」不命中任何词，`challenge:true` 会在验证页上直接判成立（2026-12-31 实测）；业务页标题本身带「验证码」的站点不要用 `challenge:true`，改用 `title_not_match` 窄正则或业务选择器 |
| 站点拦截（封禁页、`Access Denied`、403 页面） | 页面可读，正文开头是拦截说明 | 不换 IP、不改指纹重试；记录受阻并停下 |
| 页面脚本策略禁止 `unsafe-eval` | `eval_js` 返回 `2002`，message 以 `EvalError: Evaluating a string as JavaScript violates the following Content Security Policy directive` 开头 | 不是站点拦截：同源取数 / 下载改用 `look info=fetch`，DOM 读取照旧；只有确需页面 JS 变量时才受限 |
| 扩展瞬断 | `2100 Chrome extension disconnected`：MV3 的 Service Worker 被浏览器回收（单个受管页也会发生）或扩展被重载，在途命令立即以 2100 失败（不会被执行两次），通常 1 秒内自动重连 | 只读命令（`look` / 读取用的 `eval_js` / `close`）轮询 `/v1/status` 等 `extension_connected` 恢复后原样重发，重发次数设上限；`page_id` 仍有效。`new` 不要原样重发——响应丢失时无法判断标签页是否已建，按地址在 `pages/list` 里对账。短时间里反复断连说明浏览器内存紧张，放慢导航间隔 |
| 受管页突然读不了 | `eval_js` 返回 `2002`，message 为 `evaluation returned no result` | 瞬时状态：标签页被浏览器回收（内存紧张时）或页面正在重载，脚本注入没有返回。`close` 该页后重新 `new` / `navigate` 再读（退避几秒），不要因此放弃插件通道去撞直连 |
| 页面在命令执行途中被导航 / 重载 | `2002`，message 为 `Frame with ID 0 was removed.` / `Execution context was destroyed.`（Chrome 内存省电回收后台标签页后重载、或页面自己跳转，旧 frame 被销毁） | 扩展对**只读操作**（`ping` / `page_meta` / `url` / `title` / `text` / `dom` / `elements` / `attributes` / `local_storage` / `session_storage` / `fetch*` / `page_geometry`）会等页面稳定后重新注入一次，调用方通常无感；写入类操作（点击 / 输入 / 滚动等）不重发（避免重复副作用），返回原错误。调用方仍要把这类 2002 与「页失效」同等对待：重建受管页后重发（见 §4.6 通用流程） |
| 页面弹出 JS 模态框（`alert` / `confirm` / `prompt`）把页面卡住 | `look` / 写入类动作返回 `2002`，message 为 `<op> injection did not return within 15000 ms: … a JavaScript dialog (alert / confirm / prompt) is blocking it`，`data.reason=injection_timeout`；`navigate` / `new` 返回 `2101 not_committed`（页面 `status` 停在 `loading`，Chrome 在弹窗关闭前不执行新导航）。≥ 0.9.1 之前注入没有上限，要等桥接按 `command_timeout_ms`（默认 60 秒）切断，只拿到 `2101 extension command timed out` | 弹窗只能人工在 Chrome 里点掉，扩展不代答。急着继续就 `close` 该页，直接在一个没有弹窗的地址重开；`detach` 不受去标注入卡住影响（≥ 0.9.1）。2026-12-31 实测：锐捷 SMP 自助平台未登录页 `window.alert` 后 `look` / `navigate` 全部 `2101` |
| 受管页已提交、同源 `fetch` 却迟迟不返回 | `new` 返回 `load_timeout=true`（页面 `load` 迟迟不触发），首个 `fetch` 要等几十秒到几分钟，之后的请求又变快 | 页面很重（子资源在当前网络下加载不完），页内请求被它自己的资源请求排队饿死。受管页改用**同源的轻量地址**（接口自身的 URL，如 `/api/models?limit=1`），再从里面发同源请求；两者同源，接口权限完全一致（2026-12-09 实测：HuggingFace 镜像列表页首个请求 82~289 秒，换轻量文档后 1 秒） |
| 同源 `fetch` 返回只含 JS 挑战的小页面（瑞数 / nox 等，常见 405） | `fetch` 的 `status` 命中调用方给的 `challenge_status`，结果带 `warmup_navigated` / `first_status`（≥ 0.8.2） | 调用方按站点指定 `challenge_status`（如 `[405]`），扩展导航一次、重发一次；`warmup_navigated=true` 且状态码仍命中说明挑战没过（页面本身可能就是验证页），按登录 / 验证码处理停下等人工，不要循环重试；`warmup_error` 表示导航失败，首次响应仍可用。不带该参数时 405 就是 405，扩展不会自行导航 |
| 接口返回非法 JSON | 站点自己把模型卡里未转义的引号拼进了 JSON，整页解析失败 | 不是通道问题：按数组逐对象解析，坏对象丢掉出错的成员后保留其余字段；采集侧尽量不请求模型卡字段 |
| 正常页面 | 页面可读 | `look text` / `dom` / `elements`，同源请求用 `look info=fetch`，跨源或要读页面 JS 变量时用 `eval_js` |
| 版本不匹配（≥ 0.8.0） | `2105`，`data.reason` 为 `extension_too_old` / `extension_outdated` / `action_unsupported` / `not_in_capabilities` / `bridge_outdated` / `protocol_mismatch` / `unknown` | 不重试。把 `data.hint` 原文转告用户并停下；打开 `data.status_page` 看处理步骤。扩展 ≥ 0.5.0 时桥接会自动重载一次，等 `/v1/status` 的 `version_match.match` 变成 `ok` 再继续（见 §4.7） |

判定依据取 `look text` 的**开头几千字符**（验证页、拦截页都很短且标志在开头）；长正文里出现「验证码」多半是文章本身在讨论它，不能据此判为验证页。

### 4.7 版本匹配：桥接 / MCP / 扩展三方对齐（≥ 0.8.0）

扩展靠人工在 `chrome://extensions` 安装与重载，桥接与 MCP 靠脚本重建，三方版本很容易漂移；漂移后的表现（旧扩展没有新 `info` / 错误码、新扩展被旧桥接丢弃字段）看起来像站点故障。完整方案见 [`../docs/EXTENSION_VERSION_MATCH.md`](../docs/EXTENSION_VERSION_MATCH.md)，要点：

- **判定在桥接**：hello 上报 `extension_version` / `protocol_version` / `capabilities`，桥接返回 `version_match`（`ok` / `extension_outdated` / `extension_too_old` / `bridge_outdated` / `protocol_mismatch` / `unknown` / `disconnected`）+ `hint`；`/v1/status` 的 `version_match` 对象是权威字段（早期字段 `extension_outdated` 保留）。
- **命令门禁**：不匹配时扩展不认识的命令不出桥接，直接 `2105`；`list` / `close` / `close_tab` / `close_all` 任何情况下都放行，`extension_reload` 在可协作时放行。
- **自愈**：`auto_reload_outdated_extension=true`（默认）时，扩展 ≥ 0.5.0 但落后于桥接 → 桥接在它连上后自动发一次 `extension_reload`（每个扩展版本只发一次；磁盘源码仍是旧版时不会循环）。在途命令按既有约定以 `2100` 失败。
- **Chrome 侧提示**（扩展 ≥ 0.8.0）：选项页横幅 + 处理步骤 + 「重新加载扩展」「打开 chrome://extensions」按钮；工具栏红色 `!` 角标；每个受管 Tab 标题变成 `GoWebDebugTool ⚠插件过旧 | 原标题`（或 `⚠桥接过旧` / `⚠版本不匹配`）、favicon 换成橙色 `!`，恢复后自动换回。旧扩展（< 0.8.0）没有这些界面，只能靠桥接诊断页、Agent 转告与自动重载。
- **诊断页** `GET http://127.0.0.1:29100/`：不依赖扩展，扩展没装 / 没连上时也能看；无 Token，只展示版本与连接状态。
- **MCP**：`initialize` 的 `instructions` 带三方版本摘要；新工具 `plugin_check_version`；已知不匹配时每次工具结果末尾追加一条 `⚠ 版本警告`（`content[0]` 仍是原信封）。

| 场景 | `match` | 处理 |
| --- | --- | --- |
| 源码更新、桥接已重建重启、扩展未重载（≥ 0.5.0） | `extension_outdated` | 桥接自动重载，几秒后 `ok` |
| 磁盘源码仍是旧版 | 自动重载一次后仍 `extension_outdated` | `git pull` 后到 `chrome://extensions` 重载，或重新「加载已解压的扩展程序」 |
| 扩展 < 0.5.0 | `extension_too_old`，命令全部 `2105` | 人工到 `chrome://extensions` 重载 / 重装 |
| 扩展已重载、桥接二进制未重建 | `bridge_outdated`，受管 Tab 标题「⚠桥接过旧」 | `go build -o /tmp/gowebplugin ./chrome_plugin_none_cdp/cmd/gowebplugin` 后重启桥接 |
| 桥接已重启、MCP 二进制未替换 | `plugin_check_version` 的 `mcp_matches_bridge=false`，工具结果带警告 | 替换 MCP 二进制并重启 Agent / MCP 客户端 |

### 4.8 多个 Chrome 配置文件里的扩展实例（≥ 0.8.1）

同一份解压扩展（manifest 带固定 `key`，扩展 ID 与加载路径无关）可以同时加载在多个 Chrome 配置文件里，每个配置文件的 Service Worker 都会来连桥接。桥接同一时刻只服务**一个实例**，其余实例等待。

- **旧版问题（≤ 0.8.0）**：新连接一律顶替旧连接，被顶掉的实例 1 秒后重连再顶回来。两个配置文件同时开着时每秒互换一次，在途命令几乎必然 `2100`（`extension reconnected while the command was in flight`），桥接日志每秒一对 `extension connected` / `extension websocket closed`。
- **实例身份**：扩展首次运行时生成随机 `instance_id`（16 位十六进制，存 `chrome.storage.local`，重载与 Service Worker 重启后不变），hello 里上报；选项页的状态里能看到。
- **仲裁（桥接）**：没有实例在线、同一实例重连、或来的是首选实例 → 接管。否则向在线连接发一条 ping：2 秒内有回包 → 新连接被劝退（`hello_busy`，带 `retry_after_ms=15000`、`active_instance_id`、`reason`），在线连接与在途命令不受影响；没有回包（Service Worker 被冻结、连接半死）→ 当作失效，允许接管。不上报 `instance_id` 的早期扩展同样按「另一实例」劝退：它仍每秒重试一次，但不再互换。
- **退避（扩展）**：收到 `hello_busy` 后关闭连接，按 `retry_after_ms`（加 1 秒内抖动）再试；在线实例消失后 15 秒左右自动接上。普通断线仍是 1 秒起、逐次加倍到 30 秒。
- **被劝退的过旧实例**也各有一次自动重载（按扩展版本计一次，磁盘源码仍是旧版不会循环）：重建并重启桥接后，其它配置文件里的扩展会自动跟上，不必逐个手动重载。
- **选实例**：默认先到先得。要指定某个配置文件，在那个配置文件的扩展选项页点「设为首选（接管桥接）」，或 `POST /v1/extension/prefer {"instance_id": "<实例 ID>"}`（实例 ID 取 `/v1/status` 的 `extension_instances`）；首选实例下次来连接时顶替当前实例，其余实例等待，`{"instance_id": ""}` 取消。**受管 Tab 开在在线实例所属配置文件的窗口里**——管线依赖某个配置文件的登录态时先设首选再开页。
- **状态**：`/v1/status` 增加 `extension_instance_id`（在线实例，早期扩展为空串）、`preferred_instance_id`、`preferred_instance_pending`（已设首选但尚未连上）、`extension_instances`（本次运行见过的实例：`instance_id` / `extension_version` / `state` 为 `active` 或 `waiting` / `last_seen`）、`extension_busy_rejects`（被劝退的 hello 次数）；诊断页同样列出在线与等待中的实例。
- **调用方处理**：`extension_instances` 里有 `waiting` 的实例、`extension_busy_rejects` 缓慢增长，说明还有别的配置文件开着扩展，属于正常等待，不是故障；`2100` 仍按「扩展瞬断」处理（等 `/v1/status` 恢复后按地址对账重发）。MCP 侧 `plugin_status` 原样带回以上字段，`plugin_prefer_extension` 对应 `/v1/extension/prefer`。
- **日志**：`extension connected: instance=<实例> version=… replaced=<被顶替的实例>`（没有顶替时不带 `replaced`）、`extension link lost: instance=<实例>`（在线连接掉线，在途命令已以 2100 失败）、`extension instance waiting: instance=… active instance=…`（每个「被劝退的实例 → 在线实例」组合只记一条）。排查 2100 时先看掉线与重连的是不是同一个实例。
- **扩展冷启动只建一条连接**：Service Worker 启动时脚本顶层的 `connect()` 与闹钟 / `onInstalled` 触发的重连共用同一次连接尝试（`connect()` 单飞）；鉴权状态只跟当前连接走，被顶替的旧连接晚到的 `close` / `hello_ok` 不改它。此前每次冷启动都会在同一秒内建出两条连接（桥接日志两条 `extension connected`），被顶替的那条关闭时会把新连接的鉴权状态清掉——之后命令结果不再回传，下一次闹钟还会把健康的连接当成失效的重连。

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

**≥ 0.8.3 新增条件**（`wait_for` / `wait-human` 共用，可平铺或放 `ready`）：`title_contains`（标题包含）、`title_not_match`（正则，标题匹配则不成立）、`selector_absent`（选择器不存在才成立）、`challenge:true`（**挑战页已过去**：标题不匹配 `just a moment|attention required|security check|access denied|verifying|checking your browser|unusual traffic|安全验证|访问验证|请完成验证|输入验证码|验证失败|人机验证|滑块验证|验证码|滑动验证`（≥ 0.9.2 补后两项），且页面里没有 `#challenge-form,#cf-challenge-running,.nc_wrapper,#captcha,.geetest_panel,.geetest_holder,#verify-form,.captcha-container`）。反爬站点导航后先 `{"action":"wait_for","params":{"challenge":true,"timeout_ms":15000}}` 再等业务选择器；常量与根工程 `chrome_wait_for.go` 逐字一致。**只等待、不绕过**：超时仍停在挑战页就按登录 / 验证码处理等人工。旧扩展（<0.8.3）收到这些条件会被桥接以 `2105` 拒绝（`data.hint` 给出处理步骤）——它会把未知条件当成成立。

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

工具：`plugin_status`、`plugin_check_version`、`plugin_list_pages`、`plugin_new_page`、`plugin_control_page`、`plugin_look_page`、`plugin_close_page`、`plugin_close_all_pages`、`plugin_wait_human`、`plugin_prefer_extension`（对应 `/v1/extension/prefer`，见 §4.8）。

MCP 工具调用并发执行，长人工等待不阻塞 `ping` 或 `notifications/cancelled`。截图为 MCP `image` content，不会只作为大段 base64 文本返回。

**版本匹配（≥ 0.8.0）**：`initialize` 的 `serverInfo.version` 是 MCP 二进制版本，`instructions` 带桥接 / 扩展的实时版本摘要与 `2105` 处理指引；`plugin_check_version` 返回 `{mcp_version, bridge_version, extension_version, match, compatible, hint, status_page, mcp_matches_bridge}`，管线开工前先调它。MCP 二进制与桥接版本不一致、或桥接 / 扩展不匹配时，每次工具结果末尾追加一条 `⚠ 版本警告` 文本（`content[0]` 仍是原信封）；MCP 只提醒不拦截，门禁在桥接。

## 7. 安全与限制

- 仅允许 loopback 监听和配置的 Host；普通网页 Origin 无法调用 REST 或取得配对信息。
- WebSocket Origin 不是独立认证，仍需首包 Token；本地恶意进程可以伪造 Origin，因此 Token 配置文件也必须保护。
- `manifest.key` 是固定扩展 ID 的公钥，不是私钥。
- `fetch` 只允许与当前页面同源的地址，默认不带凭据（`omit`）；`same-origin` 只用于站点自己的匿名会话，不得用于读取登录态数据。页内暂存的下载分片最多两份，调用方取完后应 `fetch_clear`。
- `<all_urls>` 仅用于页面注入、可见窗口截图与受管 Tab 录制；代码仍强制受管 HTTP/HTTPS Tab，不支持 `chrome://`、Chrome Web Store、受保护页面和跨源 iframe，首版只操作顶层 frame。
- 录制只采受管 Tab：`visible_tab` 检查 active/minimized，`tab_capture` 核对捕获 tab id；输出只写本地 `recording_dir` 或显式 `output_path`，不上传。
- DOM 合成事件不是 CDP 可信输入；系统文件选择器等控件需要人工操作。
- Service Worker 使用应用层 WebSocket 心跳和指数退避重连；断连后不会自动重放点击或 eval。
- Console、Network 响应体、Performance Trace、Lighthouse 和可信输入请使用 CDP 模式。

## 8. 测试

```bash
go test -race ./chrome_plugin_none_cdp/...          # 含 bridge/compat_test.go（版本判定矩阵、命令门禁、`challenge_status` 不做参数级门禁、自动重载只发一次、诊断页）、bridge/server_test.go（`challenge_status` 原样透传到扩展报文、命令超时含导航预算）与 bridge/hub_instance_test.go（多实例仲裁：健康实例不被顶替、劝退与首选、过旧实例各重载一次、故障切换）
node --check chrome_plugin_none_cdp/service_worker.js
node --check chrome_plugin_none_cdp/version.js
node --check chrome_plugin_none_cdp/page_operation.js
node --check chrome_plugin_none_cdp/options.js
node --check chrome_plugin_none_cdp/record_capture.js
node --check chrome_plugin_none_cdp/record_offscreen.js
node --check chrome_plugin_none_cdp/record_worker.js
node --test chrome_plugin_none_cdp/tests/service_worker.test.js   # Service Worker 行为测试（chrome.* 与 WebSocket 用桩替换，含录制 / 授权 / 不可达站点 / 空闲计时 / 版本匹配提示 / 多实例退避 / fetch 挑战预热），需 Node ≥ 18
```

真实网站用例、测试配置、Token、截图和采集结果必须放在子工程外。仓库测试不依赖真实 Chrome。
