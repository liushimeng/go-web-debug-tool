# INDEX.md — GoWebDebugTool 源码索引

> 本文件是 `*.go` 源码的权威索引，按模块分组说明每个文件的职责、关键符号与行数。

---

## 1. 入口与基础设施

| 文件 | 行数 | 职责 | 关键符号 |
|------|------|------|----------|
| `main.go` | 250+ | CLI 解析 (`-d/-u/-c/-v/-h/--instance-name/--port`)、配置加载、信号捕获、优雅停机、Chrome 孤儿清理、多实例端口隔离 | `main()`, `Version`, `stopService()`, `killExisting()`, `relaunchDetached()`, `startupChromeCleanup()` |
| `config.go` | 238 | 配置结构体定义、默认值、JSON 加载/校验/回写 | `Config`, `DefaultConfig()`, `LoadOrCreateConfig()`, `Validate()`, `writeConfig()` |
| `logger.go` | 116 | 分级日志 (debug/info/warn/error)，同时写 stderr + 文件，debug 级附带 stack trace | `Logger`, `NewLogger()`, `Infof()`, `Warnf()`, `Errorf()`, `Debugf()` |
| `pid_manager.go` | 96 | PID 文件原子读写、进程存活检查、SIGTERM→SIGKILL 杀进程 | `ReadPID()`, `WritePID()`, `ClearPID()`, `PIDAlive()`, `KillByPID()` |
| `errors.go` | 53 | 错误码常量 (1000-3000) + sentinel error + `CodeForError` 映射 | `CodeOK`(0), `CodeInvalidJSON`(1000), `CodePageNotFound`(2000), `CodeCDPDisconnected`(2001), `CodeActionFailed`(2002), `CodePageCrashed`(2003), `CodeRecordingFailed`(2104), `CodeInternal`(3000) |

---

## 2. HTTP 层

| 文件 | 行数 | 职责 | 关键符号 |
|------|------|------|----------|
| `http_server.go` | 223 | 统一信封 `{code,message,data}`、路由注册、CORS/认证/日志/panic-recover 中间件链 | `Envelope`, `WriteOK()`, `WriteErr()`, `HTTPServer`, `NewHTTPServer()`, `wrap()`, `decodeJSON()`, `annotate()` |
| `handler_new_page.go` | 59 | `POST /NewChromePage` 处理器 | `NewPageHandler()`, `newPageReq`, `newPageResp` |
| `handler_control_page.go` | 119 | `POST /ControlChromePage` 分派器：action 路由、超时保护、spawn 检测、close_tab 清理 | `ControlPageHandler()`, `controlReq`, `controlResp` |
| `handler_look_page.go` | 72 | `POST /LookChromePageInfo` 分派器 | `LookPageHandler()`, `lookReq`, `lookResp` |
| `handler_close_page.go` | 35 | `POST /CloseChromePage` 处理器 | `ClosePageHandler()` |
| `handler_list_pages.go` | 33 | `POST /ListChromePages` 处理器，列表前自动 SyncWithBrowser | `ListPagesHandler()` |
| `handler_batch_eval.go` | 165 | `POST /BatchEval` 批量 eval_js 处理器：串行执行、单条失败不影响后续、fail_fast 支持 | `BatchEvalHandler()`, `batchEvalReq`, `batchEvalItem`, `batchEvalItemResult`, `batchEvalResp` |
| `handler_screenshot_web.go` | 260 | **人类向** GET 接口：`GET /Screenshot`（返回原始图片字节）与 `GET /Screenshots`（截图画廊）；Cookie/查询参数认证、安全响应头、HTML 转义 | `ScreenshotWebHandler()`, `ScreenshotsGalleryHandler()`, `webRequestToken()`, `writeImageBytes()`, `parseQueryBool()`, `screenshotPageURL()` |

---

## 3. 页面管理核心

| 文件 | 行数 | 职责 | 关键符号 |
|------|------|------|----------|
| `page_manager.go` | 1373 | **核心**：`PageEntry` 注册表、CDP context 创建/关闭、事件监听 (console/network/target/fetch)、Janitor 后台清理、SyncWithBrowser、反检测注入脚本、鼠标抖动 | `PageManager`, `PageEntry`, `PageState`, `ConsoleEvent`, `NetworkEvent`, `ringBuf[T]`, `NewPageManager()`, `New()`, `Get()`, `Close()`, `List()`, `IDs()`, `Shutdown()`, `attachListeners()`, `defaultCreateCtx()`, `StartJanitor()`, `SyncWithBrowser()`, `RefreshMeta()`, `runMouseJitter()` |

---

## 4. Action 实现

| 文件 | 行数 | 职责 | 关键符号 |
|------|------|------|----------|
| `chrome_actions.go` | 1799 | 所有 `action` 的具体实现：DOM 交互、导航、JS 执行、Cookie/Storage 管理等 | `DispatchAction()`, `DispatchActionWithCtx()`, `actClick()`, `actInputText()`, `actEvalJS()`（含 timeout_ms 覆盖）, `actNavigate()`, `actWait()`, `actScreenshot()`, `actHeartbeat()`, `wrapAction()`, 参数辅助 `pStr()/pStrReq()/pNum()` |
| `chrome_actions_helpers.go` | 294 | 人类行为模拟辅助：Bezier 曲线鼠标移动 + 随机延迟打字；录制时同步光标轨迹 | `actHumanClick()`, `actHumanInput()`, `cubicBezier()` |
| `chrome_recording.go` | 519 | CDP 网页录制：screencast 帧、会话、脚本步骤、光标叠层与生命周期收尾 | `startRecording()`, `stopRecording()`, `recordingStatus()`, `actRecordScript()`, `recordRunCDP()`, `recordCursorTo()` |
| `chrome_dialogs.go` | 118 | JS 对话框（alert/confirm/prompt/beforeunload）自动关闭与记录：未处理的对话框会阻塞渲染进程主线程，让该 tab 上所有后续命令等到超时 | `handleDialogOpening()`, `recordDialogClosed()`, `DialogSnapshot()`, `inspectDialog()`, `DialogEvent` |
| `chrome_page_visibility.go` | 34 | 截图/录屏前 `Page.bringToFront`：headless 下未激活的 tab 不产合成帧，viewport 截图会挂住几十秒 | `ensurePageVisible()` |
| `chrome_wait_for.go` | 251 | CDP `wait_for`：与插件 `check` 同源的条件谓词轮询（含挑战页就绪 `challenge`） | `actWaitFor()`, `parseWaitCondition()`, `waitPredicateJS`, `waitForProbe` |
| `recorder/recorder.go` | 385 | 双模式共享会话、帧队列、状态机与结果 | `Start()`, `Session.AddFrame()`, `Session.Stop()`, `Session.Wait()`, `Session.Status()` |
| `recorder/encode.go` | 407 | 帧时间轴 → ffmpeg concat → H.264 MP4；编码参数与 html-video 对齐 | `Session.writeLoop()`, `Session.finalize()`, `Session.encode()`, `Session.runFfmpeg()` |
| `recorder/overlay.go` | 302 | 虚拟光标与点击涟漪（只画帧，不注入页面） | `overlay.moveTo()`, `overlay.draw()`, `drawCursor()`, `drawRing()` |
| `recorder/avi.go` | 183 | 无 ffmpeg 时的纯 Go MJPEG AVI 兜底 | `writeAVI()` |

### Action 完整列表 (34 个)

| Action | 类别 | 说明 |
|--------|------|------|
| `click` | DOM | 点击元素，chromedp.Click 超时回落到 JS el.click() |
| `human_click` | DOM | Bezier 曲线鼠标移动 + 视口校验 + scrollIntoView |
| `right_click` | DOM | 右键点击 (CDP MousePressed/Released) |
| `double_click` | DOM | 双击 |
| `hover` | DOM | hover (mouseover 事件) |
| `scroll` | 滚动 | 支持 selector/wheel/scrollBy 三种模式 |
| `scroll_to` | 滚动 | 滚动元素到视口可见 |
| `key_press` | 键盘 | 支持特殊键映射 (Enter/Tab/Escape/Arrow 等) + modifier |
| `press_sequence` | 键盘 | 连续按键序列，支持 "Control+A" 内联写法 |
| `input_text` | 表单 | 默认 JS 路径 (React 友好)，支持 use_js=auto/false |
| `human_input` | 表单 | 随机延迟逐字输入 + 词边界暂停 |
| `clear_input` | 表单 | 清空输入框 |
| `upload_file` | 文件 | 支持 file_paths 数组 (多文件) |
| `select_option` | 表单 | 按 value/text/index 选中 `<select>`，支持多选 |
| `drag` | 拖拽 | DragEvent 模拟，支持自定义 dataTransfer |
| `new_tab` | 标签页 | window.open 新标签，自动被 SyncWithBrowser 收编 |
| `close_tab` | 标签页 | CDP page.Close() |
| `navigate` | 导航 | 支持 wait_ms 自定义超时 |
| `back` | 导航 | history.back() |
| `forward` | 导航 | history.forward() |
| `reload` | 导航 | 刷新页面 |
| `wait` | 等待 | 等待 selector 可见 或 等待固定时长 |
| `eval_js` | JS | 执行 JS，支持 expression/expression_b64/script/script_b64 + await_promise + timeout_ms（覆盖 page_timeout_seconds 软超时） |
| `add_script` | JS | Page.addScriptToEvaluateOnNewDocument，返回 script_id |
| `remove_script` | JS | 按 script_id 移除注入脚本 |
| `set_cookie` | Cookie | 设置 cookie (name/value/domain/path/expires) |
| `delete_cookie` | Cookie | 删除 cookie |
| `set_storage` | Storage | 写入 localStorage/sessionStorage |
| `clear_storage` | Storage | 清空 storage (全量或按 keys) |
| `set_viewport` | 视口 | 调整视口尺寸 |
| `screenshot` | 截图 | 委托给 inspectScreenshot (代码复用) |
| `heartbeat` | 心跳 | 轻量保活，防止 janitor 回收闲置页 |
| `start_recording` | 录制 | 开始后台网页录制，返回 `recording_id` |
| `stop_recording` | 录制 | 停止采集并合成 MP4（或 AVI 兜底） |
| `recording_status` | 录制 | 查询 `recording/encoding/ready/failed/idle` |
| `record` | 录制 | 按步骤操作页面并录制，逐步返回 `{action,ok,ms,error?}` |

---

## 5. Inspect 实现

| 文件 | 行数 | 职责 | 关键符号 |
|------|------|------|----------|
| `chrome_inspect.go` | 893 | 所有 `info` 的具体实现：DOM 查询、事件缓冲、存储、性能、探活 | `DispatchInspect()`, `inspectConsole()`, `inspectNetwork()`, `inspectElements()`, `inspectDOM()`, `inspectStorage()`, `inspectCookies()`, `inspectPerformance()`, `inspectMetrics()`, `inspectPageMeta()`, `inspectFrameTree()`, `inspectViewport()`, `inspectURL()`, `inspectTitle()`, `inspectPing()` |
| `chrome_inspect_screenshot.go` | 165 | 截图实现：POST 语义（base64）与原始字节捕获共用同一逻辑 | `ScreenshotCapture`, `inspectScreenshot()`, `captureScreenshotRaw()` |

### Info 完整列表 (15 个)

| Info | 说明 |
|------|------|
| `console` | 环形缓冲 console 事件，支持 level/contains/limit/since 过滤 + 采集健康度 |
| `network` | 环形缓冲 network 事件，支持 method/status/url_contains 过滤 + 采集健康度 |
| `elements` | 元素详情：outerHTML/属性/innerText/rect/visible |
| `dom` | DOM 树遍历 (max_depth ≤ 10, node_count_limit ≤ 5000) |
| `localstorage` | localStorage 全量/按 prefix/keys/contains 过滤 |
| `sessionstorage` | sessionStorage 同上 |
| `cookies` | Cookie 列表，按 name/domain 过滤 |
| `performance` | start/stop tracing + quick snapshot |
| `lighthouse` | stub (需外部 lighthouse CLI) |
| `screenshot` | png/jpeg，支持 full_page/selector/clip/quality |
| `metrics` | Performance API 导航 + paint 时间 |
| `page_meta` | title/url/readyState/viewport/userAgent/languages/ws_state |
| `frame_tree` | iframe 嵌套树 |
| `viewport` | 视口尺寸 + scroll 信息 |
| `url` | 轻量：仅当前 URL |
| `title` | 轻量：仅当前 title |
| `ping` | 轻量级 CDP+页面健康度探活：独立短超时、单次只读 Runtime.evaluate，失败返回 `ok=false` 而非错误码 |

---

## 6. CDP 重连与错误处理

| 文件 | 行数 | 职责 | 关键符号 |
|------|------|------|----------|
| `reconnect.go` | 81 | CDP 断线分类：transport 断开 → 重试一次；ctx 超时 → 不重试，标记为 ActionFailed | `runCDP()`, `isCtxExpiry()`, `isTransportDisconnect()`, `isDisconnect()` |

---

## 7. 平台特定代码

| 文件 | 行数 | 构建约束 | 职责 | 关键符号 |
|------|------|----------|------|----------|
| `chrome_proc_linux.go` | 206 | `//go:build linux` | /proc 遍历子进程、Chrome 识别、进程树清理、祖先链检查 | `DescendantPIDs()`, `IsChromeProcess()`, `KillProcessTree()`, `IsAncestorOf()`, `MyPID()` |
| `chrome_proc_stub.go` | 23 | `//go:build !linux` | 非 Linux 平台空实现 | 同上 (no-op) |

---

## 8. 测试文件

| 文件 | 行数 | 覆盖范围 |
|------|------|----------|
| `chrome_actions_test.go` | 834 | action 参数解析、特殊键映射、select_option 序列化、eval_js expression 解析、click JS 回落 |
| `page_manager_test.go` | 441 | PageManager CRUD、genID 唯一性、ringBuf、MaxPages 限制、Janitor 逻辑、cleanupEntry 引用计数 |
| `chrome_inspect_test.go` | 121 | inspectConsole/inspectNetwork 过滤逻辑、storage 过滤、DOM flatten |
| `config_test.go` | 171 | 配置加载/默认值/校验/JSON 语法错误定位 |
| `reconnect_test.go` | 146 | runCDP 重试语义、ctx 超时 vs transport 断开分类 |
| `http_envelope_test.go` | 71 | WriteOK/WriteErr 信封编码 |
| `handler_screenshot_web_test.go` | 274 | 截图画廊 HTML 转义 / 不泄露 token、会话 Cookie、GET 认证与错误码、query 参数校验 |
| `chrome_recording_test.go` | 291 | 录制参数/状态机、脚本步骤、关闭页面与 janitor 收尾、动作预算 |
| `chrome_recording_e2e_test.go` | 179 | 真实 Chrome：输入/点击/滚动 → H.264 MP4 → 全解码与非黑帧（`GWDT_RECORD_E2E=1`） |
| `chrome_dialogs_test.go` | 120 | 对话框记录/上限/closed 标记、info=dialog 结构、JSON 字段名 |
| `chrome_page_visibility_test.go` | 60 | bringToFront best-effort、set_viewport 参数校验、clear_viewport 错误路径 |
| `chrome_page_visibility_e2e_test.go` | 120 | 真实 Chrome：hidden tab 截图不再挂住、set_viewport 真实生效、alert/confirm 不再卡死页面（`GWDT_SCREENSHOT_E2E=1` / `GWDT_DIALOG_E2E=1`） |
| `recorder/recorder_test.go` | 313 | 真实编码、静帧保持、丢弃/失败、AVI 兜底、偶数尺寸与叠层像素 |

---

## 9. 文件依赖关系 (简化)

```
main.go
  ├── config.go          (LoadOrCreateConfig)
  ├── logger.go          (NewLogger)
  ├── pid_manager.go     (WritePID, killExisting)
  ├── page_manager.go    (NewPageManager)
  │     ├── chrome_proc_linux.go  (startupChromeCleanup)
  │     └── defaultCreateCtx      (chromedp.NewExecAllocator)
  └── http_server.go     (NewHTTPServer)
        ├── handler_new_page.go     → page_manager.New()
        ├── handler_control_page.go → chrome_actions.go (DispatchAction)
        ├── handler_look_page.go    → chrome_inspect.go (DispatchInspect)
        ├── handler_close_page.go   → page_manager.Close()
        ├── handler_list_pages.go   → page_manager.List()
        ├── handler_batch_eval.go   → chrome_actions.go (actEvalJS)
        └── handler_screenshot_web.go → chrome_inspect_screenshot.go (captureScreenshotRaw)
```

---

## 10. 运维与部署

| 文件 | 说明 |
|------|------|
| [`MULTI_INSTANCE.md`](./MULTI_INSTANCE.md) | 多实例运行指南：端口自动分配、PID 隔离、Agent 接入多实例 |
| [`SCREENSHOT_WEB.md`](./SCREENSHOT_WEB.md) | 浏览器直开截图与截图画廊：`GET /Screenshot`、`GET /Screenshots`、Cookie 认证模型 |
| [`RECORDING.md`](./RECORDING.md) | CDP / 非 CDP 插件网页操作录制：动作、参数、授权/配额、结果、错误码与排错 |
| [`EXTENSION_VERSION_MATCH.md`](./EXTENSION_VERSION_MATCH.md) | 插件版本匹配：桥接 / MCP / 扩展三方版本模型、`2105` 门禁、自动重载、Chrome 侧提示面、诊断页与升级流程 |
| [`rebuild_restart_app.sh`](../rebuild_restart_app.sh) | 一键重建并重启脚本，支持多实例端口自动分配 |

---

## 11. 非 CDP 插件模式

| 入口 | 职责 |
|------|------|
| [`../chrome_plugin_none_cdp/README.md`](../chrome_plugin_none_cdp/README.md) | 日常 Chrome 安装、受管 Tab 标识、REST、独立 MCP、人工等待与安全边界 |
| [`../chrome_plugin_none_cdp/manifest.json`](../chrome_plugin_none_cdp/manifest.json) | MV3 权限：无常驻 content scripts、无 debugger、无 web accessible resources |
| `chrome_plugin_none_cdp/service_worker.js` | 受管 Tab 隔离、标题前缀、WebSocket、按需注入、导航与取消；命令分派表 `pageCommands` 派生 hello 能力清单 |
| `chrome_plugin_none_cdp/version.js` | 扩展 ↔ 桥接协议常量（与 `bridge/compat.go` 一致，测试断言） |
| `chrome_plugin_none_cdp/bridge/` | 回环 REST、Token/Origin/Host 校验、WebSocket Hub、并发 stdio MCP |
| `chrome_plugin_none_cdp/bridge/compat.go` | 版本匹配：`MatchVersion` 七种判定、`CheckCommand` 命令门禁（`2105`）、中文 `hint` |
| `chrome_plugin_none_cdp/bridge/status_page.go` | `GET /` 版本匹配诊断页（无 Token、不依赖扩展） |
| [`../20261130_144451_chrome_plugin_none_cdp_solution.md`](../20261130_144451_chrome_plugin_none_cdp_solution.md) | 双模式完整方案、能力边界与验收矩阵 |
| [`../chrome_plugin_none_cdp/scripts/upgrade_bridge.sh`](../chrome_plugin_none_cdp/scripts/upgrade_bridge.sh) | 共享桥接升级脚本：编译到新文件名 → 有受管页就拒绝 → 停旧换新 → 后台启动 → 等扩展重连并核对 `version_match` |

---

## 12. 版本信息

- **模块路径**: `github.com/liusm191/GoWebDebugTool`
- **Go 版本**: 1.26+
- **核心依赖**: `chromedp/chromedp` v0.15.1 + `chromedp/cdproto`
- **版本号**: 在 `main.go` 的 `const Version` 中维护，`-v` 输出
