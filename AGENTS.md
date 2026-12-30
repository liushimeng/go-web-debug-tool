# GoWebDebugTool · AI Agent 入口 SOP

> 本文件是 **Claude Code / Codex / Hermes / OpenCode / pi / OpenClaw** 等所有 AI Agent
> 工具进入本仓库时的入口提示。`CLAUDE.md` 与 `AGENTS.md` 内容完全一致，按任一文件名加载均可。
>
> 阅读顺序建议：本文件 → [`MCP_Proc_Def.md`](./MCP_Proc_Def.md) → 单接口文档 → 源码。

---

## 1. 项目简介

**GoWebDebugTool** 是一个用 Go 实现的本地 HTTP 服务，通过 Chrome DevTools Protocol (CDP) 远程驱动
真实 Chrome 浏览器，对外暴露 5 个 RESTful 接口，供 LLM Agent (Claude / Codex / Hermes /
OpenCode / pi / OpenClaw / MCP 等) 完成页面浏览、调试与自动化采集。

### 双模式产品定位

- **CDP 调试模式**：现有根目录 Go 服务，负责 Web 调试、Console、Network、性能与可信输入。
- **非 CDP 插件模式**：`chrome_plugin_none_cdp/`，MV3 扩展 + 独立 Go HTTP/WebSocket 桥接 + stdio MCP，负责日常 Chrome 中人工监督的数据采集与页面交互；不使用 `chrome.debugger` 或远程调试端口。
- 插件只操作显式受管、标题带 `GoWebDebugTool | ` 前缀的 Tab；其他日常页面不注入、不列出、不标识。两种模式遇到登录/验证码/人工核验都只等待人工，不绕过。
- **站点不可达信号（插件模式，≥ 0.5.0）**：导航落在 Chrome 错误页（DNS 失败、主机不可达、连接重置 / 超时、证书错误）时，扩展立即返回 `2004`，不再等满超时后当成「加载慢」。这是该地址的终态：调用方记录后停下或换通道，不重试同一地址。超时仍未提交则返回 `2101`（`data.reason=not_committed`，带 `page_id`），按 `page_id` 继续等或关闭；`load_timeout=true` 才表示页面已提交、仍在加载。判定表与通用读取流程见 [`chrome_plugin_none_cdp/README.md`](./chrome_plugin_none_cdp/README.md) §4.6。
- **同源取数 / 下载（插件模式，≥ 0.5.1）**：`look info=fetch` 在隔离世界里用固定函数发同源请求、下载附件（base64 分片：`fetch_chunk` / `fetch_clear`），不依赖字符串求值；≥ 0.6.0 支持 `method` / `body` / `headers`（POST / PUT + JSON）、`response_headers`（`Link` 游标 / 限流头）与 800 万字符正文上限，受管页很重时改用同源轻量地址做受管页；页面 CSP 禁止 `unsafe-eval`（`eval_js` 报 `EvalError … Content Security Policy`）时改用它，那不是站点拦截。
- **受管 Tab 资源回收**：超过 `managed_idle_close_ms`（默认 15 分钟）无命令触碰且无在途命令的受管 Tab 由扩展自动关闭；`POST /v1/pages/close-all`（MCP `plugin_close_all_pages`）一键清空，`POST /v1/config` 热更新阈值。管线 `finally` 里先关自己的 Tab、再 `close-all` 兜底。Service Worker 重启后空闲计时从重启时刻重新起算（≥ 0.6.0），不会把在用的受管 Tab 当成从未触碰而立刻回收。
- **扩展自重载**：`POST /v1/extension/reload` 让扩展重新读取磁盘上的脚本后重连桥接，修改 Service Worker 后不必人工到 `chrome://extensions` 点「重新加载」（需当前运行的扩展 ≥ 0.5.0）。
- **网页操作录制（双模式，0.7.0；0.9.0 反爬增强）**：两模式共用 `start_recording` / `stop_recording` / `recording_status` / `record` 与同一结果结构，产出 H.264 MP4（无 ffmpeg 时退 MJPEG AVI）。CDP 用 `Page.startScreencast`；插件 `tab_capture` 平滑录制需在受管 Tab 点扩展图标或按 `Alt+Shift+R` 完成一次 activeTab 授权，未授权时 `auto` 降级 `visible_tab`（Chrome 配额 ≤2 fps）。**只录受管 Tab**；光标/涟漪只画在帧上，不注入页面；登录/验证码仍只等人工。0.9.0 起新增 `wait_challenge_ms`（导航后自动等挑战页过去，只等待不绕过）、`capture_fallback`
  （`tab_capture` 采集失败自动降级 `visible_tab` 续录）、`activate_tab`/`keep_foreground`（默认关闭）、
  `punctuation_pause_ms`（标点人形停顿）；旧扩展收到这些参数由 `record:anti_bot` 门禁以 `2105` 拒绝。
  完整参数、错误码与排错见 [`docs/RECORDING.md`](./docs/RECORDING.md)。
- **版本匹配（插件模式，0.8.0）**：桥接按扩展 hello 上报的版本 / 协议 / 能力清单判定 `version_match`（`ok` / `extension_outdated` / `extension_too_old` / `bridge_outdated` / `protocol_mismatch` / `unknown` / `disconnected`），`/v1/status` 的 `version_match.hint` 是给用户的中文处理步骤；不匹配时旧扩展不认识的命令在桥接就被拒（`2105`，`data.hint` / `data.status_page`），清理类命令永远放行。扩展 ≥ 0.5.0 但落后于桥接时桥接自动让扩展重载一次（每个扩展版本一次，不循环）。Chrome 侧提示（扩展 ≥ 0.8.0）：选项页横幅 + 处理步骤 + 一键重载、工具栏红色 `!` 角标、受管 Tab 标题 `GoWebDebugTool ⚠插件过旧 | …` 与橙色 `!` 图标；旧扩展没有这些界面，靠不依赖扩展的诊断页 `GET http://127.0.0.1:29100/` 与 Agent 转告。MCP：`plugin_check_version` 工具、`initialize` 带版本摘要、不匹配时每次工具结果末尾追加 `⚠ 版本警告`。**Agent 处理 `2105`：不重试，原文转告 `data.hint` 并停下等用户。** 完整方案见 [`docs/EXTENSION_VERSION_MATCH.md`](./docs/EXTENSION_VERSION_MATCH.md)。
- **多实例（插件模式，0.8.1）**：同一份解压扩展（manifest 带固定 `key`）可以加载在多个 Chrome 配置文件里，扩展 ID 相同。桥接同一时刻只服务一个实例（hello 上报 `instance_id`）：在线实例还回应 ping 时，其它实例收到 `hello_busy` 后每 15 秒重试，不再互相顶替（≤ 0.8.0 两个配置文件同时开着时每秒互换一次，在途命令全部 `2100`）；默认先到先得，`POST /v1/extension/prefer {"instance_id": …}`（MCP `plugin_prefer_extension`）或该配置文件的扩展选项页「设为首选」可以指定。**受管 Tab 开在在线实例所属配置文件的窗口里**。详见 [`chrome_plugin_none_cdp/README.md`](./chrome_plugin_none_cdp/README.md) §4.8。
- **同源 fetch 挑战预热（插件模式，0.8.2）**：`look info=fetch` 新增可选参数 `challenge_status`（状态码数组，如 `[405]`）。瑞数 / nox 等反爬对直接 `fetch` 返回只含 JS 挑战的小页面，受管 Tab 真实导航一次才种下动态 cookie：首次响应状态码命中列表时扩展导航到该地址一次（复用 `navigate` 规则）再原样重发一次，结果带 `warmup_navigated` / `first_status`；导航失败返回首次响应 + `warmup_error`。最多一次、不循环，不传时行为不变；哪些状态码算挑战由调用方按站点指定。见 [`chrome_plugin_none_cdp/README.md`](./chrome_plugin_none_cdp/README.md) §4.2。
- **条件等待与挑战页就绪（双模式，0.8.3）**：两模式 `wait_for` 同一套条件词表——`ready_state` / `url_contains` / `text` / `selector` / `selector_visible` / `selector_absent` / `title_contains` / `title_not_match`（正则）/ `challenge:true`（= 页面不再是「Just a moment / 安全验证…」挑战页且没有挑战容器）。反爬站点导航后先等 `challenge` 再等业务选择器；**只等待、不绕过**。CDP 模式此前只有 `wait`（固定时长 / 选择器可见），0.8.3 起补齐 `wait_for`（`chrome_wait_for.go`）。插件旧扩展（<0.8.3）收到新条件会被桥接以 `2105` 拒绝（它会把未知条件当成立），不会静默跳过等待。见 [`docs/ACTIONS.md`](./docs/ACTIONS.md) §8.4、[`docs/RECORDING.md`](./docs/RECORDING.md) §4。
- 插件安装、构建与 API 唯一入口：[`chrome_plugin_none_cdp/README.md`](./chrome_plugin_none_cdp/README.md)；Agent Tools 自动加载入口：[`chrome_plugin_none_cdp/CLAUDE.md`](./chrome_plugin_none_cdp/CLAUDE.md) 与 [`chrome_plugin_none_cdp/AGENTS.md`](./chrome_plugin_none_cdp/AGENTS.md)（内容一致）。

### 技术栈

- 语言：Go 1.22+
- 模块路径：`github.com/liusm191/GoWebDebugTool`
- CDP 客户端：[`github.com/chromedp/chromedp`](https://github.com/chromedp/chromedp) v0.10+
  与 [`github.com/chromedp/cdproto`](https://github.com/chromedp/cdproto)
- HTTP / JSON / 日志 / 信号：全部使用标准库，无额外依赖。
- 可选外部工具：`lighthouse` CLI (仅 `/LookChromePageInfo info=lighthouse` 用到)。

---

## 2. 编译 / 运行 / 测试

| 操作 | 命令 |
|------|------|
| 编译 | `go build -o GoWebDebugTool .` |
| 运行 (前台) | `./GoWebDebugTool` |
| 运行 (守护) | `./GoWebDebugTool -d` |
| 停止 | `./GoWebDebugTool -u` |
| 单元测试 | `go test -race ./...` (不依赖真实 Chrome) |
| 真实录制 E2E | `GWDT_RECORD_E2E=1 go test -run TestRecordingRealChrome -v .`（CDP；插件真实浏览器 E2E 在父仓库 `tests/test_plugin_recording_e2e.py`） |
| 一键重建并重启 | `./rebuild_restart_app.sh` (脚本内：`go build` → `./GoWebDebugTool -u` → `./GoWebDebugTool -d`) |
| 插件桥接编译 | `go build -o /tmp/gowebplugin ./chrome_plugin_none_cdp/cmd/gowebplugin`（桥接运行中时不要原地覆盖，用下一行的脚本） |
| 插件桥接升级 / 重启 | `chrome_plugin_none_cdp/scripts/upgrade_bridge.sh`（编译到 `.new`、有别人的受管页就拒绝、停旧换新、后台启动、打印 `version_match`） |
| 插件桥接 / MCP | `/tmp/gowebplugin -c /tmp/plugin.conf` / `/tmp/gowebplugin -mcp -c /tmp/plugin.conf` |

> CI 与本地开发都禁止依赖真实 Chrome 跑测试；`page_manager` 测试通过 mock CDP context 完成。

### 端口自动探测 (多实例支持)

程序内置端口自动探测能力，当配置的 `listen_port` 被占用时：
1. 自动递增端口号（最多尝试 50 个），找到第一个可用端口。
2. 将探测到的端口回写到 `GoWebDebugTool.conf` 供下次复用。
3. 若 50 次内无可用端口，进程以退出码 `3` 终止。

**关键函数**（`config.go`）：
- `ProbePort(host, port)` — 探测单个端口
- `ResolveAvailablePort(host, startPort, maxRetries)` — 递增探测
- `WriteBackPort(path, port)` — 回写配置文件

> MCP 客户端 / Agent **切勿硬编码端口号**，应从 `GoWebDebugTool.conf` 读取实际端口。

---

## 3. 目录结构

```
.
├── main.go                       入口；解析 CLI、加载 config、启动 HTTP server
├── config.go                     配置加载 / 校验 / 默认值 / 回写
├── logger.go                     分级日志，按 log_level 过滤
├── pid_manager.go                PID 文件读写、守护进程互锁
├── http_server.go                路由、CORS、auth 中间件、统一信封封装
├── page_manager.go               map[string]*PageEntry + RWMutex + 环形缓冲
├── handler_new_page.go           POST /NewChromePage
├── handler_control_page.go       POST /ControlChromePage 分派器
├── handler_look_page.go          POST /LookChromePageInfo 分派器
├── handler_close_page.go         POST /CloseChromePage
├── handler_list_pages.go         POST /ListChromePages
├── handler_screenshot_web.go     GET /Screenshot 与 GET /Screenshots（浏览器直开截图 / 截图画廊）
├── chrome_actions.go             所有 action 的具体实现 (click/input/eval_js/...)
├── chrome_recording.go           CDP 录制：screencast 帧、会话、脚本步骤与光标叠层
├── chrome_wait_for.go            CDP wait_for：与插件 check 同源的条件谓词轮询（含挑战页就绪）
├── recorder/                     双模式共享录制引擎（帧队列/时间轴/ffmpeg MP4/AVI 兜底）
├── chrome_inspect.go             所有 info 的具体实现 (console/network/dom/...)
├── chrome_inspect_screenshot.go  截图捕获实现（POST base64 与原始字节共用同一逻辑）
├── chrome_plugin_none_cdp/       非 CDP MV3 插件、独立桥接与 MCP（详见目录内 README）
├── reconnect.go                  CDP 断线重连、target.Created 订阅
├── errors.go                     错误码常量与构造函数
├── go.mod / go.sum
├── GoWebDebugTool.conf           运行时配置 (首次启动自动写入)
├── rebuild_restart_app.sh        一键重建并重启脚本
├── README.md / README.en.md / README.ja.md    项目入口(中/英/日)
├── CLAUDE.md                     ← 你正在阅读 (AI Agent 入口 SOP)
├── AGENTS.md                     ← 同 CLAUDE.md, 内容完全一致
├── MCP_Proc_Def.md               Agent 接入主文档
├── MCP_NewChromePage_Def.md
├── MCP_ControlChromePage_Def.md
├── MCP_LookChromePageInfo_Def.md
├── MCP_CloseChromePage_Def.md
├── MCP_ListChromePages_Def.md
├── docs/                         知识库(架构/生命周期/Action/Inspect/反检测/重连/多实例/录制/插件版本匹配)
├── LICENSE                       MIT License
├── CONTRIBUTING.md
├── CODE_OF_CONDUCT.md
├── SECURITY.md
└── ProjectPic/                   项目资源(wechat_qr.jpg / alipay_qr.jpg 二维码)
```

---

## 4. 文件长度规则 (硬性)

| 类型 | 上限 |
|------|------|
| `*.go` | < 1500 行 |
| `*.md` | < 800 行 |

超限必须拆分：`*.go` 通过职责拆出 `_helpers.go` / `_types.go`；`*.md` 通过拆子文档并在主文档建立链接。
CI 与 review 都会强制此规则。

---

## 5. 命名规则

- **文件名**：`snake_case.go`，并按功能模块化 (`handler_*.go`, `chrome_*.go`)。
- **导出符号**：`PascalCase`；包内私有 `camelCase`。
- **错误码常量**：`ErrXxx` (例如 `ErrPageNotFound`)，对应数值在 `errors.go` 集中维护。
- **HTTP 路径**：`/PascalCase` (例如 `/NewChromePage`)，与文档保持一致；不要改成 `/new-chrome-page` 之类。
- **action / info 名**：`snake_case` (例如 `input_text`, `page_meta`)，与对应文档严格一致。

---

## 6. 修改 API 时的强制 SOP

任何 HTTP 接口字段、错误码、行为的变更，都必须 **在同一个 commit 内** 完成以下三件事：

1. 修改代码 (handler / dispatch / actions / inspect)。
2. 同步更新对应的 `MCP_*_Def.md` 与 `MCP_Proc_Def.md` 的相关段落。
3. 更新或新增对应的单元测试。

未同步的 PR 在 review 时一律打回。

---

## 7. 入口文档

- **AI Agent 接入**：从本文件 [`CLAUDE.md`](./CLAUDE.md) 或 [`AGENTS.md`](./AGENTS.md) 开始(内容一致)。
- **接口主文档**：[`MCP_Proc_Def.md`](./MCP_Proc_Def.md) — 概览、CLI、认证、错误码、典型流程。
- **单接口文档**：`MCP_{New,Control,Look,Close,List}ChromePage_Def.md`。
- **知识库**：[`docs/INDEX.md`](./docs/INDEX.md)，包含架构、生命周期、Action/Inspect 详解、反检测、重连策略。
- **网页录制**：[`docs/RECORDING.md`](./docs/RECORDING.md)，双模式动作、参数、授权/配额、结果与排错。
- **插件版本匹配**：[`docs/EXTENSION_VERSION_MATCH.md`](./docs/EXTENSION_VERSION_MATCH.md)，桥接 / MCP / 扩展三方版本模型、`2105` 门禁、自动重载、Chrome 侧提示面与升级流程。

---

## 8. 标准开发 SOP

### 8.1 添加一个新的 `action`

1. 在 `chrome_actions.go` 内新增 `func doMyAction(ctx context.Context, params map[string]any) (any, *Spawned, error)`。
2. 在 `handler_control_page.go` 的 dispatch switch 中注册新 `action` 名。
3. 在 [`MCP_ControlChromePage_Def.md`](./MCP_ControlChromePage_Def.md) 第 4 节追加一行，
   描述 `params` 字段与返回值；并在「调用示例」节追加一个 JSON 例子。
4. 新增 `chrome_actions_test.go` (mock CDP) 覆盖关键分支。
5. 若 action 可能引起新 Tab，记得在内部填充 `spawned_page_id` 字段。

### 8.2 添加一个新的 `info`

1. 在 `chrome_inspect.go` 内新增对应函数。
2. 在 `handler_look_page.go` 的 dispatch switch 注册。
3. 在 [`MCP_LookChromePageInfo_Def.md`](./MCP_LookChromePageInfo_Def.md) 同步文档。
4. 新增测试。

### 8.3 调整错误码

1. 改 `errors.go`。
2. 改 [`MCP_Proc_Def.md`](./MCP_Proc_Def.md) 第 4 节的错误码表 (这是 **唯一权威表**)。
3. 受影响接口文档的「错误码示例」节同步更新。
4. 不允许重用旧编号表达新语义。

---

## 9. 异常处理 / 日志 / 配置热校验

- **错误路径**：handler 内任何错误都走 `writeError(w, code, msg)`，**不要** 直接 `http.Error`，
  否则破坏 `{code,message,data}` 信封。
- **CDP 断线**：由 `reconnect.go` 集中处理，重试一次；handler 不应自行重试。
- **页面崩溃**：在 `page_manager` 中标记状态为 `crashed`，后续调用立即返回 `2003`。
- **日志**：使用 `logger.go` 提供的 `Info / Warn / Error / Debug`；严禁 `fmt.Println`。
  每个请求中间件会自动记录 `latency_ms` 与最终 `code`。
- **配置热校验**：进程启动期一次性完成。配置文件 JSON 语法错误 → **非零退出**，绝不静默覆盖；
  字段越界 (端口/log_level/max_pages) → 回退默认值并 **写回**，同时 `Warn` 一条提示。
- **守护进程**：`-d` 会先尝试干掉旧进程 (SIGTERM 5s 内未退则 SIGKILL)，再重新 fork。
- **优雅停机**：捕获 `SIGINT/SIGTERM` → 停止 HTTP server → 取消所有 page context → 取消 allocator
  → 删除 PID 文件 → 日志 `shutdown complete`。

---

## 10. 安全

- **`auth_token`**：默认空 (本机调试用)。生产 / 共享环境必须设置非空；任何缺失头部或值不匹配的请求一律 `1002`。
- **`allow_origins`**：默认 `["*"]`，仅本地使用安全；公网暴露前必须改为白名单 (例如 `["http://localhost:5173"]`)。
- **`remote_debug_url`**：若配合外部已有 Chrome 实例，注意该端口不要绑公网。
- **上传文件**：`upload_file` 只接受绝对路径，且不会越权 (chromedp 接管文件 chooser)，但 Agent 仍应避免传入敏感路径。
- **`eval_js`**：等同于让外部代码在被调试页面里跑任意 JS；启用 `auth_token` 是必须项。

---

## 11. 多标签页状态管理 (Orchestrator 必读)

主 Agent **必须** 持有一张全局的 `page_id ↔ 业务语义` 索引表 (例如：`p_8f2a3c91 → "登录页"`)。

- 启动或长时间空闲后，先调用 [`/ListChromePages`](./MCP_ListChromePages_Def.md)
  同步真实状态，再决定是否复用 / 新建页面。
- 任何 `2000 page_id not found` 都视为「本地索引漂移」，**立即** 重新拉取 `/ListChromePages` 修正。
- `/ControlChromePage` 响应中的 `spawned_page_id` **必须** 在收到的一瞬间登记到索引表，
  否则后续 SubAgent 无法定位新 Tab。
- 推荐为每个 `page_id` 附带元数据 `{ purpose, opened_by_agent, opened_at }`，便于清理与排错。

---

## 12. 高级调试能力

主 Agent 在性能 / 审计场景应优先通过 [`/LookChromePageInfo`](./MCP_LookChromePageInfo_Def.md) 获取数据：

- **Performance Trace**：`info=performance`，通过 `params.action = "start"` 与 `"stop"` 成对调用。
  长流程中应在「主要交互前」start、「关键渲染完成后」stop，区间尽量收紧，避免 trace 过大。
- **Lighthouse**：`info=lighthouse`，**耗时 10-60 秒**，需要环境安装 `lighthouse` CLI；
  若返回 `2002 lighthouse CLI not found`，Agent 应回退到 `info=performance` + `info=metrics` 的组合。
- **Metrics**：`info=metrics`，即时 JS 堆 / 布局计数等，开销极低，可在 SubAgent 中高频采集后汇总。

---

## 13. 安全与权限控制 (Orchestrator 视角)

- **`auto_connect`**：若开启，服务启动时会自动连到 `remote_debug_url` 指向的已有 Chrome 实例；
  Agent **不应** 假设浏览器是「干净」状态，调用前先 `/ListChromePages` 看真实情况。
- **`auth_token`**：生产环境必填；SubAgent 由主 Agent 传递 token，禁止硬编码到 prompt。
- **`allow_origins`**：浏览器扩展或 Web UI 接入需要 CORS 时配置；公网暴露必须改成白名单。
- 主 Agent **不要** 把 `auth_token` 通过截图或日志透出给最终用户。

---

## 14. SubAgent 任务拆分标准 (核心)

### 14.1 触发条件 (满足任意一条即可派生 SubAgent)

- **≥ 2 个页面联动**：例如登录页 → 业务页 → 第三方 OAuth 回调页。
- **单流程超过 10 步**：连续的填表 / 上传 / 等待 / 断言；主 Agent 上下文会被刷爆。
- **需要并行采集多页面信息**：例如同时抓 3 个域名的 `info=network` 比对接口耗时。
- **涉及上传或长时间等待**：`upload_file` + `wait`，或 `lighthouse` (10-60 秒)。

### 14.2 拆分方式

- **主 Agent 持有页面索引表**：业务语义 ↔ `page_id` 的映射。
- **每个 SubAgent 仅持有 1-2 个 `page_id`**：所有操作都围绕这两个 ID 展开，**不需要** 知道其他页面的存在。
- **SubAgent 收到的 prompt 必须包含**：
  - 所负责的 `page_id` 列表 (字面值)。
  - 服务地址与 `auth_token`。
  - 期望的输出 schema (见 14.3)。

### 14.3 数据回流

- SubAgent **必须** 把结果以 **结构化 JSON** 形式返回给主 Agent，例如：

  ```json
  {
    "page_id": "p_8f2a3c91",
    "task": "login",
    "ok": true,
    "evidence": {
      "final_url": "https://example.com/dashboard",
      "console_error_count": 0,
      "key_screenshot_ref": "subagent_artifact://login_done.png"
    }
  }
  ```

- **不要** 把截图的 base64 字符串原文回传给主 Agent (上下文消耗巨大)；改为：
  - SubAgent 自己 `screenshot` → 落盘 / 上传到外部存储 → 把 URI / 引用串回传。
  - 或 SubAgent 仅在「人类需要确认」时把图传到最外层 UI，不进主 Agent 上下文。

### 14.4 上下文压缩

- 主 Agent **禁止** 直接读取 `info=console` / `info=network` 的原始数组 (动辄 500 条)。
  应让 SubAgent 在内部完成过滤 / 聚合，输出形如：

  ```json
  {
    "console_summary": { "error": 0, "warn": 3, "samples_error": [] },
    "network_summary": { "total": 42, "non_2xx": 1, "slowest_ms": 812, "samples_non_2xx": [...] }
  }
  ```

- 主 Agent 看到的应是 **决策需要的最小信息**：成功/失败、关键指标、异常样例 3-5 条。

---

## 15. 异常处理与重连机制

| 错误码 | 含义 | SubAgent 推荐策略 |
|--------|------|---------------------|
| `2000` | `page_id` 不存在 | 上报主 Agent；不要重试。 |
| `2001` | CDP 断开 | 等待 1-3 秒后重试一次；连续 3 次失败则向主 Agent 报「需要重建页面」。 |
| `2002` | 动作执行失败 | 视具体 message 决定：selector 没找到 → 让 `/LookChromePageInfo info=elements` 重新定位再试；其他通常不重试。 |
| `2003` | 页面崩溃 | 立刻调用 `/CloseChromePage` 清理；本任务失败，由主 Agent 决定是否重开页面重做。 |
| `2104` | 录制会话不存在/冲突、采集或合成失败 | 校对 `message/reason`；输出目录或参数问题不要原样重试，详见 `docs/RECORDING.md` |
| `2105` | **插件模式**：Chrome 扩展与桥接 / 协议版本不匹配，或该扩展版本不认识这条命令（命令未发给扩展） | 不重试；原文转告 `data.hint` 并停下等用户重载扩展 / 重建桥接，详见 `docs/EXTENSION_VERSION_MATCH.md` |

主 Agent 的重试预算应是 **有限的**：建议同一原子任务最多 3 次重连，超出后把错误上抛给用户，而不是无限循环。

---

## 16. 资源清理保障

- 每个 `page_id` 的生命周期由 **创建它的 Agent** 负责。
- SubAgent 结束时 **必须** 对自己创建的所有 `page_id` 调用
  [`/CloseChromePage`](./MCP_CloseChromePage_Def.md)；返回 `2000` 视为已清理，不重试。
- 主 Agent 在派发 SubAgent 时如果显式传入了既有 `page_id`，那么该 `page_id` **不属于 SubAgent**，
  SubAgent 不应自行关闭，避免影响其他 SubAgent。
- 服务自身的 graceful shutdown 会在 `SIGINT/SIGTERM` 时取消所有 page 与 allocator，
  但 Agent 不应依赖这一兜底。

---

## 17. 日志与可观测性

- 服务端日志默认写在 `log_file` (`./GoWebDebugTool.log`)；级别由 `log_level` 控制。
- 每个 HTTP 请求记录：`method` / `path` / `page_id` / `action` 或 `info` / `latency_ms` / `code`。
- SubAgent **不应** 主动去读服务端日志；排错信息应该走 HTTP 响应的 `message` 字段。
- 主 Agent 若需要审计，建议在自身侧记录每一次 HTTP 请求/响应的摘要，而非依赖服务端日志。

---

## 18. 配置热校验反馈

- 服务启动期会一次性校验 `GoWebDebugTool.conf`：
  - **JSON 语法错误** → 进程以非零退出，**不会** 覆盖文件，等待人工修复。
  - 字段越界 (端口 / `log_level` / `max_pages`) → 回退默认值并写回，`Warn` 一条提示。
- 主 Agent 如发现 `GoWebDebugTool` 进程无法启动，应优先提示用户检查配置文件首行报错；
  **不要** 自动 `rm` 或重写该文件 (会丢失用户自定义)。
- 配置项变更后必须重启进程才生效；当前版本不支持运行期热加载。

---

## 19. 版本与维护

- 版本号集中在 `main.go` 的 `const Version`；`-v` 输出。
- 任何对外契约 (路径名、字段名、错误码) 一旦发布即冻结，必要时通过新增字段而非改名维持兼容。
- 文档与代码不同步是高优先级 bug，欢迎在 PR 描述里直接挂上对照截图。

---

## 20. AI Agent 工具支持矩阵

本仓库入口 SOP 已针对以下 AI Agent 工具做适配:

| 工具 | 入口文件 |
|------|----------|
| Claude Code | `CLAUDE.md` |
| Codex / OpenAI 系列 | `AGENTS.md` (OpenAI 规范) |
| Hermes (Nous Research) | `AGENTS.md` |
| OpenCode | `AGENTS.md` |
| pi (Raspberry Pi / 本地轻量 Agent) | `CLAUDE.md` 或 `AGENTS.md` |
| OpenClaw (开源 Agent 平台) | `AGENTS.md` |
| 其他遵循 `AGENTS.md` 规范的工具 | `AGENTS.md` |

> `CLAUDE.md` 与 `AGENTS.md` 内容完全一致,任选其一加载即可获得完整上下文。
