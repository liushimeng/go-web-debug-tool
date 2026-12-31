# chrome_plugin_none_cdp — 非 CDP Chrome 插件模式（AI Agent 入口）

> 目录标识：`chrome_plugin_none_cdp`
> 产品定位：**在用户日常、可见的 Chrome 中，由人工监督进行页面数据采集与交互**。
> 技术边界：**完全不使用 CDP、不使用 `chrome.debugger`、不启用远程调试端口、不使用独立沙盒浏览器**。
> 本文件与同目录 `AGENTS.md` 内容完全一致，供 Claude Code / Codex / OpenCode / WorkBuddy / Hermes / OpenClaw 等 Agent Tools 自动加载。

阅读顺序：本文件 → [`README.md`](./README.md)（安装与接口细节）→ 源码。

---

## 1. 何时使用本模式

| 需求 | 应选模式 |
|------|----------|
| 调试页面、读 Console/Network、Performance Trace、可信输入 | 根目录 CDP 模式 `GoWebDebugTool` |
| 日常 Chrome 中人工监督地采集职位/内容、填表、翻页、截图 | **本目录 `chrome_plugin_none_cdp`** |
| 登录、短信、验证码、人工核验 | 两种模式都**等待人工**，不绕过 |

## 2. 架构

```text
Agent / curl ──HTTP(Bearer)─┐
MCP Client ──stdio JSON-RPC┤
                             ▼
                 gowebplugin（Go 本地桥接）
                 127.0.0.1:29100（默认）
                             │ WebSocket：严格 Origin + 首包 Token
                             ▼
              MV3 Service Worker（chrome_plugin_none_cdp）
                             │ 按需 chrome.scripting.executeScript
                             ▼
                日常 Chrome 中的「受管」标签页
```

## 3. 源码地图

| 文件 | 职责 |
|------|------|
| `manifest.json` | MV3 清单（0.9.1，带固定 `key`，扩展 ID 与加载路径无关）。权限 `tabs/scripting/storage/tabGroups/activeTab/offscreen/tabCapture`；**无 `debugger`、无常驻 content scripts、无 web_accessible_resources** |
| `service_worker.js` | WebSocket、受管标签集合、红色标签组、按需注入、导航与取消（含错误页失败信号 `2004`）、全页截图的滚动分段采集、fetch 挑战预热（`challenge_status`：导航一次 + 重发一次）；命令分派表 `pageCommands` 派生 hello 的能力清单；`hello_ok` 的版本匹配结果驱动工具栏角标与受管 Tab 标题提示；连接单飞（冷启动时 `connect()` 与闹钟 / `onInstalled` 触发的重连共用一次尝试）、鉴权状态只跟当前连接走、闹钟兜底重连 |
| `version.js` | 扩展 ↔ 桥接协议常量 `EXTENSION_PROTOCOL_VERSION`，与 `bridge/compat.go` 一致（`bridge/manifest_test.go` 断言） |
| `record_capture.js` | 录制会话：`tab_capture` / `visible_tab` / `synthetic`、activeTab 授权、采集失败自动降级、前台保持、隐私检查与帧回传 |
| `record_offscreen.html` / `record_offscreen.js` | 持有 tab capture 流并把 track 交给 Worker；Worker 不可用时本页回退 |
| `record_worker.js` | `MediaStreamTrackProcessor` / 测试动画 → JPEG 帧，按视口比例裁剪 |
| `page_operation.js` | 自包含 DOM 操作函数（`chrome.scripting.executeScript` 序列化注入）；`check` 的条件词表（≥ 0.8.3 含 `title_contains` / `title_not_match` / `selector_absent` / `challenge` 挑战页就绪，常量与根工程 `chrome_wait_for.go` 逐字一致）；全页截图用 `page_geometry` / `scroll_page`；`badge` 的 `notice` 参数把版本提示写进受管 Tab 标题 / 图标 |
| `options.html` / `options.js` | 桥接地址、连接状态、版本匹配横幅（处理步骤 + 一键重载 / 打开 `chrome://extensions`） |
| `bridge/config.go` | 配置、256 bit 随机 Token、loopback / Origin / Host 校验 |
| `bridge/types.go` | 统一信封、错误码（含 `2105`）、扩展版本常量 |
| `bridge/compat.go` | **版本匹配**：协议版本、最低扩展版本、`MatchVersion` 七种判定、按命令的最低版本表与 `CheckCommand` 门禁、中文 `hint` |
| `bridge/hub.go` | 单扩展连接、请求 ID 路由、超时、取消、心跳；hello 计算 `VersionMatch`、`hello_ok` 带回、命令发出前门禁（`2105`）、对过旧扩展自动重载一次 |
| `bridge/server.go` | REST 路由、POST 配对、WebSocket 升级；`look` 返回全页分段时调用 `StitchScreenshot` 合成 |
| `bridge/status_page.go` | `GET /` 诊断页（无 Token、不依赖扩展）：版本匹配结果与分场景处理步骤 |
| `bridge/screenshot.go` | 全页截图分段拼接（标准库 `image/png`，无新增依赖）与像素上限 |
| `bridge/client.go` | MCP 到桥接的 HTTP 客户端；`VersionReport` / `VersionWarning`（MCP 二进制 vs 桥接 vs 扩展） |
| `bridge/mcp.go` | 并发 stdio MCP（initialize / tools / call / cancel）；`plugin_check_version` 工具与结果末尾的版本警告 |
| `cmd/gowebplugin/main.go` | 默认桥接服务；`-mcp` 为独立 MCP 进程 |
| `tests/service_worker.test.js` | Service Worker 行为测试（`node:test` + vm，`chrome.*` 与 WebSocket 用桩替换，不依赖真实 Chrome） |

## 4. 构建、运行与安装

```bash
# 在 go-web-debug-tool 根目录
go build -o /tmp/gowebplugin ./chrome_plugin_none_cdp/cmd/gowebplugin
/tmp/gowebplugin -c /tmp/plugin.conf            # 桥接服务
/tmp/gowebplugin -mcp -c /tmp/plugin.conf       # 独立 stdio MCP
go test -race ./chrome_plugin_none_cdp/...      # 单元测试，不依赖真实 Chrome
node --test chrome_plugin_none_cdp/tests/service_worker.test.js   # Service Worker 行为测试
```

安装到**日常 Chrome**：打开 `chrome://extensions` → 开发者模式 → “加载已解压的扩展程序” → 选择本目录。修改源码后需点一次“重新加载”（运行中的扩展 ≥ 0.5.0 时，版本落后于桥接会被桥接自动重载）。品牌 Chrome 会忽略 `--load-extension`，不要用命令行加载代替人工安装。

**升级 / 重启共享桥接**用 `scripts/upgrade_bridge.sh`（默认 `-c /tmp/gowebplugin-bridge.conf -o /tmp/gowebplugin`）：编译到 `.new`、有别人的受管页就拒绝（`-f` 强制）、停旧进程、`mv` 换二进制、后台启动、等扩展重连并打印 `version_match`。**不要**在旧桥接运行时手工 `go build -o /tmp/gowebplugin`——本机是原地覆盖，会让运行中的旧进程被 SIGKILL。

## 5. 受管标签页规则（重要）

- 只有 `POST /v1/pages/new`、`new_tab` 或显式 `attach` 的 Tab 进入受管集合。
- 非受管 Tab **不注入、不读取、不列出**，也没有任何插件标识。
- 受管 Tab 的可见标识有三重：
  1. Chrome 原生**红色标签组**，标题 `GoWebDebugTool`；
  2. 页面标题前缀 `GoWebDebugTool | `（桥接 / 扩展版本不匹配时为 `GoWebDebugTool ⚠插件过旧 | ` / `⚠桥接过旧 | ` / `⚠版本不匹配 | `）；
  3. 页面 favicon 替换为红色 G 图标（版本不匹配时换成橙色 `!`）。
- 受管文档在扩展隔离世界内监听标题变化，防止 SPA 覆盖标题；`detach` 会断开监听、移除图标与标签组。
- 受管集合存于 `chrome.storage.local`，浏览器启动事件清空，避免复用失效 Tab ID。

## 6. REST 与 MCP

REST：`GET /`（诊断页，无 Token）、`/v1/status`、`/v1/pages/list`、`/v1/pages/new`、`/v1/pages/control`、`/v1/pages/look`、`/v1/pages/close`、`/v1/pages/close-all`、`/v1/pages/wait-human`、`/v1/config`、`/v1/extension/reload`、`/v1/extension/prefer`。统一信封 `{code,message,data}`，Token 见配置。

**多实例（≥ 0.8.1，详见 [`README.md`](./README.md) §4.8）**：同一份解压扩展可以同时加载在多个 Chrome 配置文件里。桥接同一时刻只服务一个实例（hello 的 `instance_id` 区分）：在线实例还回应 ping 时，其它实例收到 `hello_busy` 后每 15 秒重试，不再互相顶替（≤ 0.8.0 两个配置文件同时开着时每秒互换一次，在途命令全部 `2100`）；在线实例没有回包、或来的是同一实例的重连 / 首选实例时才顶替。默认先到先得；**受管 Tab 开在在线实例所属配置文件的窗口里**，需要某个配置文件的登录态时先设首选：`POST /v1/extension/prefer {"instance_id": …}`、MCP `plugin_prefer_extension`，或在该配置文件的扩展选项页点「设为首选」。`/v1/status` 的 `extension_instances`（`active` / `waiting`）与 `extension_busy_rejects` 表明还有别的配置文件开着扩展——属正常等待，不是故障。

**版本匹配（≥ 0.8.0，方案见 [`../docs/EXTENSION_VERSION_MATCH.md`](../docs/EXTENSION_VERSION_MATCH.md)）**：桥接是权威——hello 上报扩展版本 / 协议 / 能力清单，`/v1/status` 的 `version_match.match`（`ok` / `extension_outdated` / `extension_too_old` / `bridge_outdated` / `protocol_mismatch` / `unknown` / `disconnected`）与 `hint`（中文处理步骤）。不匹配时旧扩展不认识的命令不出桥接，直接 `2105`（`data.reason` / `data.hint` / `data.status_page`）；`list` / `close` / `close_tab` / `close_all` 永远放行。扩展 ≥ 0.5.0 但落后于桥接时桥接自动发一次 `extension_reload`（`auto_reload_outdated_extension`，默认开；在途命令 `2100`）。Chrome 侧提示（扩展 ≥ 0.8.0）：选项页横幅 + 处理步骤 + 一键重载、工具栏红色 `!` 角标、受管 Tab 标题 `GoWebDebugTool ⚠插件过旧 | …`（或 `⚠桥接过旧` / `⚠版本不匹配`）与橙色 `!` 图标；旧扩展没有这些界面，靠 `GET http://127.0.0.1:29100/` 诊断页与 Agent 转告。**Agent 处理**：`2105` 不重试——原文转告 `data.hint`、停下等用户；MCP 开工前先调 `plugin_check_version`，工具结果末尾出现 `⚠ 版本警告` 时同样停下。

**同源取数 / 下载（≥ 0.5.1；≥ 0.6.0 支持带请求体）**：`look info=fetch` 在隔离世界里用固定函数发同源请求（默认 GET；`method` / `body` / `content_type` / `headers` 可发 POST / PUT / PATCH / DELETE + JSON，`response_headers` 带回分页游标与限流头；文本或 base64 分片的二进制，`fetch_chunk` 取片、`fetch_clear` 清除），不依赖字符串求值，页面 CSP 禁止 `unsafe-eval` 时照常可用；只允许同源地址，正文上限 800 万字符。受管页很重（`load` 迟迟不触发）时同源请求会被页面自己的资源请求排队饿死，改用同源的轻量地址做受管页。**挑战预热（≥ 0.8.2）**：`challenge_status: [405]` 这类状态码数组由调用方指定「算挑战」的响应；命中时受管 Tab 导航到该地址一次（瑞数 / nox 等反爬只在整个页导航时跑挑战脚本、种 cookie），再原样重发一次 `fetch`，结果带 `warmup_navigated` / `first_status`；导航失败返回首次响应 + `warmup_error`。最多一次，不循环；不传时行为不变。

**改了扩展脚本后**：重建桥接后调用 `POST /v1/extension/reload`，扩展自行重载并重连（需当前运行的扩展已是 ≥ 0.5.0；在途命令以 `2100` 失败，调用方按需重试）。`/v1/status` 的 `extension_version` 应随之变成新版本号；浏览器里加载的扩展版本低于 `bridge_version` 时状态里带 `extension_outdated: true`（Chrome 重启前一直是旧版，需到 `chrome://extensions` 重新加载）。

**资源回收（防泄漏）**：受管 Tab 超过 `managed_idle_close_ms`（默认 15 分钟，`0` 关闭）无命令触碰且无在途命令时由扩展自动关闭；`POST /v1/config {"idle_close_ms": N}` 可热更新。每条管线收尾先 `close` 自己的 Tab，再调 `/v1/pages/close-all`（MCP `plugin_close_all_pages`）兜底，`/v1/pages/list` 应返回空列表。Service Worker 重启（内存回收 / 扩展自重载）后空闲计时从重启时刻重新起算（≥ 0.6.0），不会把仍在使用的受管 Tab 当成「从未触碰」立刻回收。

`look` 的 `info=screenshot` 默认只返回当前可见窗口 PNG；传 `params.full_page=true` 时走**滚动 + 分段拼接**的全页截图（可选 `max_height` 默认 20000 CSS px、`scroll_step` 默认视口高度），最终 `data` 是拼接后的整页 PNG base64，并附带 `page_height` / `segments` 等几何信息。详见 [`README.md`](./README.md) §4.4。

MCP 工具：`plugin_status`、`plugin_check_version`（三方版本匹配报告）、`plugin_list_pages`、`plugin_new_page`、`plugin_control_page`、`plugin_look_page`、`plugin_close_page`、`plugin_close_all_pages`、`plugin_wait_human`、`plugin_prefer_extension`（多配置文件时指定首选实例）。`initialize` 的 `instructions` 带版本摘要；已知不匹配时每次工具结果末尾追加一条 `⚠ 版本警告`（`content[0]` 仍是原信封）。

人工等待：`wait-human` 阻塞到条件成立或超时（上限 1 小时）；取消会通知扩展停止轮询。**不得自动绕过登录、短信、验证码或人工核验。**

**条件等待与挑战页就绪（≥ 0.8.3）**：`wait_for` / `wait-human` 共用条件词表 `ready_state` / `url_contains` / `text` / `selector` / `selector_visible` / `selector_absent` / `title_contains` / `title_not_match`（正则）/ `challenge:true`（= 页面不再是「Just a moment / 安全验证…」挑战页且没有挑战容器）。反爬站点导航后先等 `challenge` 再等业务选择器；**只等待、不绕过**。旧扩展（<0.8.3）收到新条件会被桥接以 `2105` 拒绝（它会把未知条件当成成立），不会静默跳过等待。详见 [`README.md`](./README.md) §5。

**扩展瞬断（`2100`）**：Service Worker 被浏览器回收（单个受管页也会发生）或扩展被重载后会自动重连（通常 1 秒内），在途命令以 `2100` 失败且不会被执行两次；调用方对**每一条**只读命令（`look` / 读取用的 `eval_js` / `close`）都等 `/v1/status` 的 `extension_connected` 恢复后原样重发（次数设上限，受管页 `page_id` 仍有效），有副作用的命令不自动重发；`new` 按地址在 `pages/list` 对账后再决定是否重建（2026-12-08 采集实测：不重试会留下受管标签页并中断整批任务；2026-12-27：只兜导航的采集器在页面读取上因一条 2100 整批中止）。桥接日志 `extension link lost: instance=…` 与 `extension connected: instance=… replaced=…` 标明掉线 / 重连的是哪个配置文件的实例，详见 [`README.md`](./README.md) §4 与 §4.8。

**站点不可达（`2004`）**：导航落在 Chrome 错误页（DNS 失败、主机不可达、连接重置 / 超时、证书错误）时 `new` / `new_tab` / `navigate` / `reload` / `back` / `forward` 立即返回 `2004`，对该页的后续 `look` / `eval_js` 同样返回 `2004`。`new` / `new_tab` 失败的标签页由扩展关闭（`keep_failed=true` 保留）。这是该地址的**终态**：不重试、不绕过，记录后停下或换通道，由人工排查网络。

**超时仍未提交（`2101`，`data.reason=not_committed`）**：标签页保持打开并随错误返回 `page_id`，按 `page_id` 继续 `wait` 或 `close`，不要原样重试。`load_timeout=true` 才表示页面已提交、仍在加载。`pages/list` 按目标地址列出尚未提交的受管 Tab（`committed=false`），`close` 对任何受管 Tab 都有效。判定表与读取任意网站的通用流程见 [`README.md`](./README.md) §4.6。

**页面被 JS 模态框卡住（≥ 0.9.1）**：页面 `window.alert()` 后 `status` 停在 `loading`、任何注入都不返回。单次注入按 15 秒上限失败：`look` / 写入类动作返回 `2002`（`data.reason=injection_timeout`，message 提示 `a JavaScript dialog … is blocking it`），`navigate` / `new` 返回 `2101 not_committed`；`fetch` 系列自带超时不受此上限影响，`detach` 不因去标注入卡住而失败。弹窗只能人工点掉；急着继续就 `close` 该页、在没有弹窗的地址重开（2026-12-31 锐捷 SMP 自助平台实测）。

## 7. Agent 调用示例

```bash
TOKEN=$(python3 -c 'import json;print(json.load(open("/tmp/plugin.conf"))["auth_token"])')
curl -X POST http://127.0.0.1:29100/v1/pages/new \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"url":"https://www.liepin.com","active":true,"timeout_ms":30000}'
```

拿到 `page_id`（形如 `ext_693290908`）后，用 `/v1/pages/control` 的 `action` 操作页面，用 `/v1/pages/look` 读取结构化数据，最后 `/v1/pages/close` 释放；脚本 `finally` 里再 `/v1/pages/close-all` 兜底，确保没有 Tab 遗留。

## 7.1 网页操作录制（0.7.0）

- `/v1/pages/control` 新增 `start_recording` / `stop_recording` / `recording_status` / `record`，与 CDP 模式同名；`record` 顺序执行 `steps` 后产出 MP4，返回 `steps` 逐项结果。
- `source=tab_capture`（平滑）需要 activeTab 手势：在受管 Tab **点扩展图标或按 `Alt+Shift+R`**；`consent_timeout_ms>0` 可等待人工。未授权时 `auto` 降级 `visible_tab`（Chrome 配额 ≤2 fps，`degraded=true`）；`synthetic` 是无需授权的自检源。
- **隐私硬规则**：只录受管 Tab；目标非 active/minimized 时 `visible_tab` 不拍；`tab_capture` 起流后核对 tab id，绝不录其他标签页。光标/涟漪只在桥侧画到帧上，不注入页面。
- 帧→WebSocket→桥→ffmpeg；无 ffmpeg 时出 MJPEG AVI。窗口被遮挡时帧率会下降，录制时保持窗口可见；macOS 首次可能需要系统「屏幕录制」权限。
- 录制中帧泵持续 `touch(tabId)`；Tab 关闭/扩展断连时桥标记 `interrupted` 并合成已收帧，不丢素材。
- 自检与真实浏览器 E2E（独立端口/扩展副本/profile，不接管生产 29100）：`BREEZE_WEB_RECORD_E2E=1` 跑父仓库 `tests/test_plugin_recording_e2e.py`。完整契约见根工程 [`docs/RECORDING.md`](../docs/RECORDING.md)。

## 8. 约束

- 扩展版本必须与 `bridge/types.go` 的 `ExtensionVersion` 一致，`version.js` 的协议常量必须与 `bridge/compat.go` 的 `ProtocolVersion` 一致（`bridge/manifest_test.go` 会断言）。新增命令时同步登记 `bridge/compat.go` 的 `commandMinVersion`（旧扩展不上报能力清单时靠它门禁）。
- `eval_js` 仅支持 MAIN world 且受页面 CSP 限制；固定 DOM 操作默认隔离世界。`eval_js` 报 `EvalError: Evaluating a string as JavaScript violates the following Content Security Policy directive` 说明页面脚本策略禁止 `unsafe-eval`——这不是站点拦截，同源取数 / 下载改用 `look info=fetch`，DOM 读取照旧。
- 全页截图靠滚动 + 分段拼接：`sticky` / `fixed` 页头页脚会在每段重复；拼接画布超过 `MaxStitchedPixels` 返回 `2103`，需调小 `max_height`。
- 真实网站用例、测试配置、Token、截图和采集结果**不得**放进本目录，放子工程外；仓库内只保留不依赖真实 Chrome 的 mock 单元测试（`bridge/*_test.go`、`tests/`）。
- 不得在代码或文档中加入 CDP、远程调试端口或 `chrome.debugger`。
