# CLAUDE.md — Claude Code 开发者 SOP

本文件是 **Claude Code** (以及任何代码协作型 Agent) 进入本仓库时的入口提示。
阅读顺序建议：本文件 → [`MCP_Proc_Def.md`](./MCP_Proc_Def.md) → 单接口文档 → 源码。

---

## 1. 项目简介

**GoWebDebugTool** 是一个用 Go 实现的本地 HTTP 服务，通过 Chrome DevTools Protocol (CDP) 远程驱动
真实 Chrome 浏览器，对外暴露 5 个 RESTful 接口，供 LLM Agent (Claude / Kilo / MCP 等) 完成
页面浏览、调试与自动化采集。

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
| 单元测试 | `go test ./...` (不依赖真实 Chrome) |
| 一键重建并重启 | `./rebuild_restart_app.sh` (脚本内：`go build` → `./GoWebDebugTool -u` → `./GoWebDebugTool -d`) |

> CI 与本地开发都禁止依赖真实 Chrome 跑测试；`page_manager` 测试通过 mock CDP context 完成。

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
├── chrome_actions.go             所有 action 的具体实现 (click/input/eval_js/...)
├── chrome_inspect.go             所有 info 的具体实现 (console/network/dom/...)
├── reconnect.go                  CDP 断线重连、target.Created 订阅
├── errors.go                     错误码常量与构造函数
├── go.mod / go.sum
├── GoWebDebugTool.conf           运行时配置 (首次启动自动写入)
├── rebuild_restart_app.sh        一键重建并重启脚本
├── README.md                     项目入口
├── CLAUDE.md                     ← 你正在阅读
├── KILO.md                       Kilo Agent 入口指针
├── AGENT.md                      SubAgent 拆分策略
├── MCP_Proc_Def.md               Agent 接入主文档
├── MCP_NewChromePage_Def.md
├── MCP_ControlChromePage_Def.md
├── MCP_LookChromePageInfo_Def.md
├── MCP_CloseChromePage_Def.md
└── MCP_ListChromePages_Def.md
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

- **Agent 接入**：从 [`MCP_Proc_Def.md`](./MCP_Proc_Def.md) 开始。
- **Kilo Agent**：从 [`KILO.md`](./KILO.md) 开始 (内容是指针文件)。
- **SubAgent 拆分**：从 [`AGENT.md`](./AGENT.md) 开始。
- **知识库**：从 [`docs/INDEX.md`](./docs/INDEX.md) 开始，包含架构、生命周期、Action/Inspect 详解、反检测、重连策略。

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

## 11. 版本与维护

- 版本号集中在 `main.go` 的 `const Version`；`-v` 输出。
- 任何对外契约 (路径名、字段名、错误码) 一旦发布即冻结，必要时通过新增字段而非改名维持兼容。
- 文档与代码不同步是高优先级 bug，欢迎在 PR 描述里直接挂上对照截图。
