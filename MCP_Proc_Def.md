# GoWebDebugTool — Agent 接入主文档 (MCP_Proc_Def)

> 本文件是所有外部 Agent / MCP 客户端接入 **GoWebDebugTool** 的权威入口文档。
> 修改任何 HTTP 接口字段、错误码或配置项前，必须先同步本文件与对应的 `MCP_*_Def.md`。

---

## 1. 服务概览

**GoWebDebugTool** 是一个以 Go 实现、对接 Chrome DevTools Protocol (CDP) 的本地 HTTP 调试服务，
专门用于让具备工具调用能力的 LLM Agent (例如 Claude Code、Kilo、其它基于 MCP 协议的 Agent)
**远程驱动真实 Chrome 浏览器**进行页面浏览、调试、数据采集与自动化操作。

### 它解决的问题
- Agent 在「写代码 — 看效果」的闭环中无法直接观察浏览器渲染状态。
- 传统 Headless 工具只能跑无头浏览器，不利于人工旁观与多 Tab 调试。
- 各家 Agent 实现自己的 CDP 客户端，重复造轮子、能力不齐、稳定性参差。

### 它服务的角色
- **主 Agent** (Orchestrator)：负责拆解任务、维护页面索引、最终把结果汇总给用户。
- **SubAgent** (Worker)：在主 Agent 调度下持有 1-2 个 `page_id`，专注完成局部交互。
- **DevOps / 开发者**：通过命令行直接 `curl` 接口排查问题。

### 核心特性
- 单进程常驻、本地监听 (默认 `localhost:28999`)，零外部依赖。
- **端口自动探测**：当配置的 `listen_port` 被占用时，程序自动递增寻找可用端口，并回写到 `GoWebDebugTool.conf` 中供下次复用。支持多实例同机运行。
- 六个 RESTful 风格的接口，全部 `POST + application/json`，统一信封 `{code,message,data}`。
- 内置 PID 文件 + 守护进程模式，支持热重启 (`-d`)、优雅停止 (`-u`)。
- 自动追踪新开标签页 (`target.Created`)，把新页面的 `page_id` 通过 `spawned_page_id` 字段回传。
- Console / Network 环形缓冲 (各 500 条)，供 Agent 按需拉取。
- **网页操作录制**：`/ControlChromePage` 的 `record` 按步骤驱动页面并产出 H.264 MP4；也可用
  `start_recording` / `stop_recording` / `recording_status` 手动控制。编码参数与 `html-video` 对齐，
  光标/点击涟漪只画在视频帧上；详见 [`docs/RECORDING.md`](./docs/RECORDING.md)。

### 1.1 非 CDP 插件模式

本文件描述 CDP 调试服务。若目标是**日常使用 Chrome 中的人工监督采集与页面交互**，请改用
[`chrome_plugin_none_cdp/README.md`](./chrome_plugin_none_cdp/README.md)：MV3 扩展 + 独立
HTTP/WebSocket 桥接 + stdio MCP，不开启 CDP。插件只列出和操作带
`GoWebDebugTool | ` 标题前缀的显式受管 Tab，非目标页面不注入、不显示标识。
两种模式遇到登录、短信、验证码和人工核验都只等待人工完成，不绕过站点权限或风控。
插件模式 **版本匹配（≥ 0.8.0）**：扩展在 `chrome://extensions` 人工重载、桥接 / MCP 靠脚本重建，三方版本会漂移；桥接按 hello 上报的版本 / 协议 / 能力判定 `/v1/status` 的 `version_match`，不匹配时旧扩展不认识的命令直接返回 `2105`（`data.hint` 为处理步骤，`data.status_page` 指向不依赖扩展的诊断页 `GET /`），扩展 ≥ 0.5.0 时桥接自动重载一次。详见 [`docs/EXTENSION_VERSION_MATCH.md`](./docs/EXTENSION_VERSION_MATCH.md)。

---

## 2. 启动与停止 (CLI)

可执行文件名：`GoWebDebugTool`。

| 命令 | 说明 |
|------|------|
| `./GoWebDebugTool` | 前台运行，日志输出到 `log_file`；适合开发与单测。 |
| `./GoWebDebugTool -d` | 守护进程模式。若已有 PID 文件且进程存活，先 `SIGTERM`，等待最多 5 秒后 `SIGKILL`，再以分离方式重新拉起，并写入新的 `pid_file`。 |
| `./GoWebDebugTool -u` | 通过 `pid_file` 停止正在运行的服务 (`SIGTERM` → 等待 → `SIGKILL`)，成功后删除 PID 文件。 |
| `./GoWebDebugTool -c <path>` | 指定其他配置文件路径，默认 `./GoWebDebugTool.conf`。 |
| `./GoWebDebugTool --instance-name <name>` | 设置实例名，用于日志标识与多实例区分（默认取当前目录名）。 |
| `./GoWebDebugTool --port <port>` | 覆盖配置文件中的 `listen_port`，用于多实例端口隔离。 |
| `./GoWebDebugTool -v` | 输出版本号。 |
| `./GoWebDebugTool -h` | 输出帮助。 |

> `-d` 与 `-u` 不能同时使用。`-c` 与其余参数可叠加。

> `-u` 与 `-d` 都**先**按配置端口（或 `--port`）的 PID 文件停旧实例，**之后**才做端口探测；`-u` 完全不做
> 端口探测、不回写配置。旧版在实例运行时执行 `-u` 会把自己的监听端口当成「被占用」而顺延端口并回写配置，
> 随后按新端口找不到 PID 文件——实例没停掉，`listen_port` 还被改坏（2026-12-21 修复）。

**首次启动行为**：若 `GoWebDebugTool.conf` 不存在，会按默认值生成；若存在但语法非法 (JSON 解析失败)，
不会被覆盖，进程以非零退出并在日志中明确指出错误所在行，等待人工修复。

### 2.1 多实例运行 (Multi-Instance)

本工具支持同一台机器上同时运行多个实例（例如不同项目目录各部署一份），每个实例独立监听不同端口。

**端口自动分配机制**（双保险）：

| 层面 | 触发时机 | 实现方式 |
|------|----------|----------|
| 脚本层 (`rebuild_restart_app.sh`) | 服务启动前 | 使用 `ss`/`netstat`/`lsof` 检测端口占用 |
| 程序层 (`main.go` + `config.go`) | 服务启动时 | 使用 `net.Listen` 真实尝试绑定（跨平台、无外部依赖） |

**程序层探测流程**（R3 端口自动探测）：
1. 从配置文件读取 `listen_port`（若用户通过 `--port` 指定，以此为准）。
2. 调用 `ProbePort(host, port)` 尝试 `net.Listen`，成功即认为可用。
3. 若端口被占用，`port++` 继续探测，最多递增 50 次。
4. 找到可用端口后，调用 `WriteBackPort()` 将新端口回写到 `GoWebDebugTool.conf`。
5. 若 50 次内无可用端口，进程以退出码 `3` 终止。

> **MCP 客户端 / Agent 注意**：监听端口可能因自动探测而变化，**切勿硬编码端口号**。
> 应从 `GoWebDebugTool.conf` 读取实际端口，或由启动脚本输出中获取。

每个实例的 PID 文件名包含端口号（`GoWebDebugTool.<port>.pid`），确保多实例的启停互不干扰。

**推荐使用方式**：
```bash
# 项目目录 A
cd /path/to/project-a/go-web-debug-tool
./rebuild_restart_app.sh   # 自动分配端口，例如 28999

# 项目目录 B（同一台机器）
cd /path/to/project-b/go-web-debug-tool
./rebuild_restart_app.sh   # 检测 28999 已占用，自动使用 29000
```

**手动指定端口**：
```bash
./GoWebDebugTool -d --port 29001 --instance-name my-instance
```

**停止指定实例**：
```bash
# 通过端口号定位 PID 文件
./GoWebDebugTool -u   # 自动读取当前目录的配置文件中的端口
```

---

## 3. 服务地址与认证

- 监听地址：`http://<listen_host>:<listen_port>`。默认 `http://localhost:28999`，多实例场景下端口会被自动递增分配（见 §2.1）。
  > **Agent 注意**：端口不固定，请从 `GoWebDebugTool.conf` 的 `listen_port` 字段读取实际端口，或从启动日志中获取。
- 所有接口均为 `POST`，`Content-Type: application/json`（人类向的 `GET /Screenshot`、`GET /Screenshots` 除外，见 §5.1）。
- 若配置文件中 `auth_token` 非空，则每个请求必须在 HTTP 头中携带其中之一：
  - `Authorization: Bearer <token>`
  - `X-Auth-Token: <token>`
  否则返回错误码 `1002 Unauthorized`。
  - 例外：`GET /Screenshot` 与 `GET /Screenshots` 额外接受 `?token=<token>` 查询参数和
    `SameSite=Strict` 会话 Cookie，因为浏览器无法给链接 / `<img>` 附加请求头。
- CORS 行为遵循配置 `allow_origins`，默认为 `["*"]`。`GET /Screenshot` 与 `GET /Screenshots`
  **不返回 CORS 头**，第三方网页无法跨源取图。

---

## 4. 全局响应信封

**所有**接口 (含错误) 都返回如下 JSON 结构：

```json
{
  "code": 0,
  "message": "ok",
  "data": { }
}
```

- `code`：整数，`0` 表示成功，非零见下方错误码表。
- `message`：人类可读的描述，调试用。
- `data`：接口语义数据，错误时通常为 `null` 或附带诊断信息。

> 例外：`GET /Screenshot` 成功时直接返回图片字节（`Content-Type: image/png` 或 `image/jpeg`），
> 只有失败时才回到本节的 JSON 信封。见 [`docs/SCREENSHOT_WEB.md`](./docs/SCREENSHOT_WEB.md)。

### 错误码表 (与 spec 完全一致)

| Code | 含义 | Agent 推荐动作 |
|------|------|----------------|
| 0    | Success | 正常处理 `data` |
| 1000 | Invalid JSON body | 检查请求体语法，不要重试 |
| 1001 | Missing/invalid parameter | 校对参数表，不要重试 |
| 1002 | Unauthorized | 检查 `auth_token` 与请求头 |
| 2000 | page_id not found | 先调用 `/ListChromePages` 恢复页面索引 |
| 2001 | CDP disconnected / browser unreachable（**仅**在 websocket 真的断开 / 连接被拒 / 进程消失时返回）；或导航超时且**文档未提交**（地址仍是 `about:blank` / 根节点缺失） | 等待重连或重新调用 `/NewChromePage` |
| 2003 | Page crashed | 关闭该 page，重新打开 |
| 2104 | Recording failed（会话不存在/冲突、采集或合成失败、输出目录不可写） | 看 `message` 与 `reason`；参数问题不要原样重试 |
| 2002 | Action execution failed（含 **per-action 超时** `context.DeadlineExceeded` —— 即 chromedp.SendKeys / Click 在 React 受控组件上的 stable-wait 死循环直到 `page_timeout_seconds` 到期；**页面状态保持 active**，可直接重试或切到 `input_text use_js=true` 绕过） | 检查 selector / 参数，可有限重试 |
| 3000 | Internal server error | 查看服务日志，必要时上报 |

---

## 5. 六个接口一览

| 接口 | URL | 用途 | 详细文档 |
|------|-----|------|----------|
| 新建页面 | `POST /NewChromePage` | 打开一个新的 Chrome 页面/标签 | [`MCP_NewChromePage_Def.md`](./MCP_NewChromePage_Def.md) |
| 控制页面 | `POST /ControlChromePage` | 在指定 page 上执行交互动作 | [`MCP_ControlChromePage_Def.md`](./MCP_ControlChromePage_Def.md) |
| 查询页面 | `POST /LookChromePageInfo` | 读取页面信息 (Console / Network / DOM / 截图等) | [`MCP_LookChromePageInfo_Def.md`](./MCP_LookChromePageInfo_Def.md) |
| 关闭页面 | `POST /CloseChromePage` | 关闭页面并释放 CDP 上下文 | [`MCP_CloseChromePage_Def.md`](./MCP_CloseChromePage_Def.md) |
| 列出页面 | `POST /ListChromePages` | 枚举当前所有受管页面 | [`MCP_ListChromePages_Def.md`](./MCP_ListChromePages_Def.md) |
| 批量 eval | `POST /BatchEval` | 串行批量执行多条 `eval_js`，N 次 HTTP 往返折叠成一次 | [`MCP_BatchEval_Def.md`](./MCP_BatchEval_Def.md) |

> 所有 `page_id` 形如 `p_xxxxxxxx`，8 位以上随机后缀，由服务端生成，Agent 必须把它视为不透明字符串。

### 5.1 人类向的浏览器直开接口（GET）

除上表 6 个 Agent 接口外，服务另有两个 **GET** 接口，供人用浏览器直接看图：

| 接口 | URL | 用途 | 详细文档 |
|------|-----|------|----------|
| 截图直开 | `GET /Screenshot?page_id=<id>&full_page=1&format=png&quality=80&token=<auth_token>` | 返回**原始图片字节**（`image/png` / `image/jpeg`），浏览器可直接渲染 | [`docs/SCREENSHOT_WEB.md`](./docs/SCREENSHOT_WEB.md) |
| 截图画廊 | `GET /Screenshots?token=<auth_token>` | 返回自包含 HTML，列出全部受管页面并内嵌实时缩略图 | [`docs/SCREENSHOT_WEB.md`](./docs/SCREENSHOT_WEB.md) |

要点：

- 两个接口复用 `POST /LookChromePageInfo info=screenshot` 的同一份捕获逻辑，行为一致。
- 认证除请求头外，还接受 `?token=` 查询参数与 `SameSite=Strict` 会话 Cookie（浏览器无法给
  链接 / `<img>` 加请求头）；**页面标记中永远不出现 token**。
- 这两个接口**不走 CORS 中间件**，并带 `X-Frame-Options: DENY`、`X-Content-Type-Options: nosniff`、
  `Cache-Control: no-store`，避免被第三方站点跨源取图或被嵌套进恶意页面。
- 失败时返回标准 JSON 信封（`1001` / `1002` / `2000` / `2001` / `2002`），错误码语义与 §4 表格一致。

---

## 6. 典型调用流程

### 6.1 单页面基础流程

1. **`POST /ListChromePages`** — Agent 启动 (或失联恢复) 时先列出当前页面，避免重复打开。
2. **`POST /NewChromePage`** — `{ "url": "https://example.com" }`，拿到 `page_id`。
3. **`POST /ControlChromePage`** — 多次调用：
   - `action: "input_text"` 填表单
   - `action: "click"` 点击提交
4. **`POST /LookChromePageInfo`** — `info: "screenshot"` / `info: "console"` / `info: "network"`，
   读取页面状态作为下一步决策依据。
5. **`POST /CloseChromePage`** — 任务结束后释放资源。

### 6.2 多标签页 (Agent 编排) 流程

1. **`POST /NewChromePage`** — 打开主页面 A，记录 `page_id_A`。
2. **`POST /ControlChromePage`** — 在 A 上 `action: "click"` 一个会打开新标签的链接。
3. 响应里出现 `spawned_page_id = page_id_B` — Agent 必须把 B 也纳入索引。
4. 主 Agent **可选**：把 B 的后续操作派发给一个 SubAgent (详见 [`AGENT.md`](./AGENT.md))。
5. 主 Agent 同时在 A 上继续操作 (例如 `/LookChromePageInfo info=network` 抓接口)。
6. 流程结束后对所有 `page_id` 调用 `/CloseChromePage`，再 `/ListChromePages` 校验是否归零。

---

## 7. SubAgent 协作建议

主 Agent **应该**派生 SubAgent 的典型场景：

- **每页面隔离**：≥2 个页面联动 (例如登录页 + 业务页 + iframe 站外回调)，每个 SubAgent 持有 1-2 个 `page_id`。
- **长流程**：单一业务流程超过 10 个连续步骤 (表单填写、上传、等待、断言)，避免主 Agent 上下文爆炸。
- **多页面并行采集**：需要同时抓多个页面的 Console / Network，每个 SubAgent 一份摘要回流。

派生原则与契约的形式化定义参见 [`AGENT.md`](./AGENT.md) 第 4 节「SubAgent 任务拆分标准」。

---

## 8. 异常处理与重连

| 现象 | 错误码 | 推荐处理 |
|------|--------|----------|
| Chrome 进程崩溃 / CDP socket 关闭 | `2001` | 服务端会自动重试一次重建 allocator；Agent 收到 `2001` 后建议等待 1-3 秒，再调用 `/ListChromePages` 看页面是否仍存活；若不在，则重新 `/NewChromePage`。 |
| 单页崩溃 (Tab `Aw, Snap!`) | `2003` | 该 `page_id` 已失效；Agent 必须调用 `/CloseChromePage` 清理，再开新页。 |
| `2000` | `page_id` 已不存在 | 大多由本端缓存过期导致；调用 `/ListChromePages` 同步真实状态。 |
| 页面能开但 `load` 事件超时 | `2001`（旧行为）/ `load_timeout: true`（新行为） | 典型场景：某个第三方资源（CDN / 字体 / 埋点）连接挂起，主文档其实已渲染。新版工具会回落到「文档是否已提交」探测：文档已提交就返回 `code:0` + `load_timeout:true`，页面继续可用；此时建议先 `WaitReady` / 轮询 `eval_js` 再取 DOM。 |

> 主 Agent **不应**对 `2001/2003` 无限重试；建议 3 次重连失败后将错误上抛给用户。

### 8.1 页面关闭自动感知

服务端通过 CDP `target.TargetDestroyed` 事件实时监听标签页的关闭（包括用户手动点击 X 关闭、
JS 调用 `window.close()`、标签页崩溃等情况），关闭时自动清理对应的 `PageEntry` 数据对象。

- **自动清理时机**：CDP 事件触发时**即时**清理；调用 `/ListChromePages` 时也会做存活性校验，清理
  context 已失效的 page_id（防御层，应对极端情况下 CDP 事件丢失）。
- **Agent 侧影响**：手动关闭 Chrome 标签页后，再调用 `/ListChromePages` 将不再看到该 page_id。
  若 Agent 仍持有该 page_id 并调用接口，将收到 `2000` (page_id not found)。
- **close_tab action**：调用 `ControlChromePage` 的 `close_tab` 后，服务端会立即清理该 entry，
  无需再手动调用 `/CloseChromePage`。
- **日志区分**：服务日志中会记录关闭原因 (`reason=` 字段)：
  - `api` — 通过 `/CloseChromePage` 接口关闭
  - `close_tab` — 通过 `ControlChromePage` 的 `close_tab` action 关闭
  - `target_destroyed` — 外部事件触发（手动/自动/崩溃）

---

## 9. 日志与可观测性

- 日志文件路径：配置项 `log_file`，默认 `./GoWebDebugTool.log`。
- 日志级别：`log_level`，可选 `debug / info / warn / error`，默认 `info`。
- 每个 HTTP 请求都会记录一条结构化日志，至少包含：
  - `method`、`path`
  - `page_id` (若有)
  - `action` 或 `info` (若有)
  - `latency_ms`
  - 返回的 `code`
- `debug` 级别下，错误日志附带完整 stack trace。
- Agent 可通过 SSH/文件系统挂载读取日志，**不建议**通过 HTTP 接口暴露日志内容。

---

## 10. 配置文件参考

配置文件默认路径：`./GoWebDebugTool.conf`，纯 JSON。

| 键名 | 类型 | 默认值 | 说明 |
|------|------|--------|------|
| `listen_host` | string | `"localhost"` | HTTP 监听地址 |
| `listen_port` | int | `28999` | 监听端口 (1-65535) |
| `auto_connect` | bool | `false` | 是否在启动时自动连接 `remote_debug_url` |
| `remote_debug_url` | string | `""` | 已有 Chrome 的远程调试 URL (例如 `http://127.0.0.1:9222`) |
| `auth_token` | string | `""` | 非空则启用 Bearer Token 校验 |
| `allow_origins` | []string | `["*"]` | CORS 白名单 |
| `log_file` | string | `"./GoWebDebugTool.log"` | 日志文件路径。多实例时若保留默认值，进程会按实际监听端口派生 `./GoWebDebugTool.<port>.log` 用于隔离，**不会回写 conf** |
| `log_level` | string | `"info"` | `debug / info / warn / error` |
| `pid_file` | string | `"./GoWebDebugTool.pid"` | 守护模式下的 PID 文件。保留默认值时按端口派生 `./GoWebDebugTool.<port>.pid`，**不回写 conf** |
| `page_timeout_seconds` | int | `30` | 单次动作超时 |
| `chrome_headless` | bool | `false` | 是否以 Headless 模式启动 |
| `chrome_user_data_dir` | string | `""` | 自定义用户数据目录；空则使用临时目录 |
| `chrome_width` | int | `1920` | 浏览器窗口宽度 |
| `chrome_height` | int | `1080` | 浏览器窗口高度 |
| `anti_detect` | bool | `true` | 反自动化检测开关。开启时新建 Chrome 会注入 `--enable-automation=false` + `--disable-blink-features=AutomationControlled`，并预装 `navigator.webdriver` 的 `Page.addScriptToEvaluateOnNewDocument` shim，对 WAF 的 webdriver 检测返回 `false`。headless 时还会把不含 `Headless` 的默认 UA 写入 Chrome 启动参数（对主框架和跨站 iframe 同时生效，见 6.4）。需要原始 chromedp 行为时改为 `false`。 |
| `default_user_agent` | string | `""` | 全局默认 User-Agent。非空时作为 Chrome 启动参数 `--user-agent`，进程内所有框架（含跨站 iframe）统一生效；为空且 `anti_detect=true` 时用反检测的默认 UA。请求参数 `user_agent` 的优先级高于它。 |
| `max_pages` | int | `32` | 同时受管的最大页面数 |
| `chrome_idle_timeout_seconds` | int | `300` | 单个 entry 闲置超过 N 秒（无 HTTP 调用）自动清理并 kill Chrome；`<= 0` 禁用（永不因闲置关闭）。长会话场景（10-20 分钟以上无人操作）建议设为 `1800` 或 `0`，或用 `heartbeat` action 每 4 分钟主动保活。 |
| `chrome_max_lifetime_seconds` | int | `14400` | 单 Chrome 进程最长存活秒数（自 allocator 创建起计）；`<= 0` 禁用。默认 4h 对齐超长会话端到端回归需求（旧 3600s 默认在跨 cron 长测试 1h 处会强制中断）|
| `chrome_zombie_scan_interval_seconds` | int | `30` | 后台 janitor 扫描周期（同时驱动闲置 / 寿命 / 僵尸三类回收）；`<= 0` 禁用 janitor |
| `kill_stale_chrome_on_startup` | bool | `true` | 启动时主动扫描并清理祖先链能追溯到本服务的残留 Chrome 子进程；防止 SIGKILL 后 Chrome 孤儿 |
| `recording_dir` | string | `"./recordings"` | 网页录制默认输出目录；可用 `output_path` 逐次覆盖（绝对路径） |

### 10.1 Chrome 进程生命周期兜底清理

为防止 Chrome 子进程泄漏到外部（Agent 异常退出 / 服务被 SIGKILL / Agent 失联），
服务内置 3 层兜底，按"轻→重"顺序生效：

1. **janitor 后台扫描**（`chrome_zombie_scan_interval_seconds` 周期触发）：
   - **闲置回收**：`time.Since(entry.LastUsedAt) > chrome_idle_timeout_seconds`
     时强制清理（HTTP 调用入口会刷新 `LastUsedAt`，防止正常调用被误判为闲置）
   - **寿命回收**：`time.Since(entry.CreatedAt) > chrome_max_lifetime_seconds`
     时强制清理（防止单 Chrome 进程累积长任务/内存泄漏）
   - **僵尸回收**：`entry.Ctx.Err() != nil`（CDP 连接断开 / Chrome 已死）时清理

2. **close_tab 后同步清理**：`ControlChromePage close_tab` 成功后立即
   `pm.Close(req.PageID)`，不依赖 `target.TargetDestroyed` 异步事件。

3. **启动时孤儿 Chrome 清理**（`kill_stale_chrome_on_startup=true`）：
   - 通过 `/proc/<pid>/task/<tid>/children` 枚举本进程 + 祖先链上的子进程
   - 用 `/proc/<pid>/comm` 判定是否为 Chrome
   - 先 SIGTERM 5s grace，再 SIGKILL
   - 只杀"祖先链能追溯到上一次 GWDT 进程"的 Chrome，避免误杀用户工作流里的浏览器

补充保证：

- **action 超时兜底**：单 action 同时受 `page_timeout_seconds`（软超时，cancel
  `actionCtx`）和 `page_timeout_seconds * 2`（硬超时，cancel `entry.Ctx` 让
  chromedp 整个 page session 退出）两层保护。
- **Allocator 引用计数**：多 page 共享 Chrome 时，第一个 page 关闭不会立即
  kill Chrome，仅在最后一个引用同一 allocator 的 entry 退出时才触发
  allocCancel，符合浏览器多标签语义。
- **graceful shutdown**：服务收到 SIGINT/SIGTERM 时按 `entry.Cancel → rootCancel
  → allocCancel` 顺序优雅关闭，最多等 5s；超时后兜底 SIGKILL。
- **rebuild_restart_app.sh 兜底**：脚本在 `-u` 步骤后追加 `pgrep -P <OLD_PID>
  -x chrome` 扫描，把上一次进程残留的 Chrome 子进程 SIGKILL 掉，作为
  Service 启动前最后一道防线。

### 6.4 反自动化检测说明 (anti_detect)

为绕过常见 WAF/反爬对 `navigator.webdriver === true` 的判定，`defaultCreateCtx`
对**所有本地启动**的 Chrome 默认应用三层防护：

1. 启动 flag `--enable-automation=false`：覆盖 chromedp 默认 `true`，禁止 Chrome 自动
   设置 `navigator.webdriver`，并消除地址栏的「正被自动化软件控制」横幅。
2. 启动 flag `--disable-blink-features=AutomationControlled`：关闭 Blink 引擎的
   AutomationControlled 特性。
3. 页面级 `Page.addScriptToEvaluateOnNewDocument` shim：在每个新文档创建前
   执行 `Object.defineProperty(navigator, 'webdriver', {get: () => false, configurable: true})`。

三层互为冗余，任何一层回归不会单独暴露指纹。当通过 `auto_connect=true` 接入外部 Chrome 时，
`defaultCreateCtx` 不注入 flag，但 page-level shim 仍会装上（取决于 opts）。

4. **浏览器级 UA**（headless）：headless 下 Chrome 的 UA 带 `HeadlessChrome`，而页面级的
   `Emulation.setUserAgentOverride` 只作用于主框架——跨站 iframe（OOPIF）里的脚本以及它发起的
   XHR / fetch 仍然是 `HeadlessChrome`（实测：iframe 的导航请求带覆盖后的 UA，iframe 内的 fetch 不带）。
   按 UA 拦截的 WAF（如 Tencent EdgeOne）会直接挡掉这些请求，表现为 iframe 里的数据接口全部失败、
   页面显示「暂无数据」。所以 `anti_detect=true` 且 headless 时，用真实 Chrome 主版本号（`chrome --version`）
   生成不含 `Headless` 的 UA 写入启动参数 `--user-agent`，对全部框架生效；配置了 `default_user_agent`
   时改用配置值作为启动参数。接入外部浏览器（`auto_connect`）改不了启动参数，退回页面级覆盖，
   只保证主框架不含 `Headless`。

如需进一步定制（例如覆写 `navigator.languages` / `navigator.plugins`），使用 `action=add_script`
跨导航注入自定义脚本。

> 除 anti-detect shim 外，服务端还对**所有页面**常驻注入一段 WebSocket 观察 hook
> （包装 `window.WebSocket`，把连接登记到 `window.__gwdt_ws`）。通过
> `LookChromePageInfo info=page_meta` 的 `ws_state` 字段即可读取页面内所有 WebSocket
> 连接的 url / readyState / 时间戳。详见
> [`MCP_LookChromePageInfo_Def.md`](./MCP_LookChromePageInfo_Def.md) 4.3 节。

> 启动时会进行校验：端口范围、`log_level` 取值、`max_pages >= 1`；任何不合法都会被回退为默认值并写回磁盘。
> **JSON 语法错误**则视为致命错误：进程拒绝启动，不覆盖文件，等待人工修复。

### 10.2 Console / Network 采集健康度

`LookChromePageInfo info=console` 和 `info=network` 的返回值额外带两个字段：
- `collection_healthy: bool` — 最近 60s 内有新事件入队时为 `true`；超过 60s 无新事件入队时为 `false`(提示 CDP Console/Network domain 采集可能停滞)。
- `last_event_at: string(RFC3339)` — 最近一次事件入队的 UTC 时间。

**`collection_healthy=false` 采集健康提示**: 当 `collection_healthy=false` 时,提示 caller 改用 UI 断言 + 服务端日志 + 页内 fetch 探针,避免证据链断裂误导测试结论。

---

## 11. 版本与维护

- 版本号通过 `-v` 输出；遵循语义化版本。
- 开发、构建、测试与目录约定参见 [`CLAUDE.md`](./CLAUDE.md) 中的 SOP。
- 任何对接口字段、错误码、行为的变更必须同步本文件与对应的 `MCP_*_Def.md`，
  并在 PR 中显式列出 (这是 CLAUDE.md 内部 SOP 的强制项)。
