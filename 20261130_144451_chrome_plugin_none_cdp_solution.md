# Chrome 插件非 CDP 模式：完整解决方案

> 时间：2026-11-30 14:44:51  
> 基线：子模块 `main` 已执行 `git pull --ff-only`，起点提交 `bc3cd30`。  
> 目标：在保留现有 CDP 调试能力的同时，新增独立 MV3 Chrome 插件、本地桥接服务与 stdio MCP，完成可见 Chrome 中的页面读取、交互和人工接管等待。

## 1. 产品定位与边界

| 维度 | CDP 模式（现有 `GoWebDebugTool`） | 插件模式（新增 `chrome_plugin_none_cdp`） |
| --- | --- | --- |
| 产品定位 | Web 页面调试、诊断、性能分析 | 在人工监督下进行页面数据采集与交互 |
| 浏览器连接 | Chrome DevTools Protocol / `chromedp` | MV3 Service Worker + `chrome.tabs` / `chrome.scripting` |
| Chrome 启动 | 可创建受管 Chrome，可连接调试端口 | 使用用户正常打开的可见 Chrome；不启动调试端口 |
| 主要能力 | DOM、可信输入、Console、Network、Trace、存储、性能 | Tab、DOM、表单、导航、截图、按需 JS、条件等待 |
| 页面痕迹 | CDP 特征及可能的新文档注入 | 无常驻 content script、无页面 DOM 节点、无固定全局变量 |
| 人工处理 | 长等待、人工登录/验证码后继续 | 一等能力：`wait_for` / `wait_human` |
| 不承诺 | 绕过登录、权限、验证码或风控 | 不可被检测、自动通过验证码、绕过站点权限 |

插件模式降低的是 CDP 自动化特征和常驻页面痕迹，不是“隐身”保证。站点仍可依据账号、频率、行为、IP、浏览器指纹及页面副作用进行判断。两种模式都只用于用户有权访问的页面，遇到登录、短信、验证码、人工核验时暂停，由人完成后再继续；不实现任何绕过。

本方案**不使用 `chrome.debugger`**，因为它本质仍是 DevTools 协议，不符合非 CDP 目标。MV3 也不承诺后台修改响应体；需要响应体、Console、性能 trace 时回到 CDP 模式。

## 2. 总体架构

```text
Agent / MCP Client
       │ stdio JSON-RPC
       ▼
gowebplugin -mcp ───────────────┐
                                │ HTTP + Bearer Token
curl / 其他 Agent ──────────────┤
                                ▼
                     gowebplugin（本地桥接）
                     127.0.0.1:29100（默认）
                                │ WebSocket，首包 Token 鉴权
                                ▼
                  MV3 Service Worker（extension）
                                │ 按需 chrome.scripting.executeScript
                                ▼
                     用户正在使用的 Chrome Tab
```

### 2.1 进程划分

- 现有 `GoWebDebugTool` 完全保留，继续负责 CDP 模式。
- 新增单一可执行文件 `gowebplugin`：默认运行桥接 HTTP/WebSocket 服务；`-mcp` 时作为独立 stdio MCP 客户端进程连接桥接服务。
- 插件与 Go 进程通过 WebSocket 通信。浏览器 WebSocket 不能自定义认证头，因此采用“严格 Origin 校验 + 首包 Token + 常量时间比较”。
- REST/MCP 请求与扩展命令通过 UUID `request_id` 关联；每个请求有独立 context、超时和响应通道，扩展断连时统一失败，不无限挂起。

### 2.2 扩展权限与低痕迹策略

- MV3，只有后台 `service_worker.js`，**不声明 `content_scripts`**。
- 权限：`tabs`、`scripting`、`storage`；主机权限为 HTTP/HTTPS 页面。
- 不声明 `web_accessible_resources`，不向页面暴露固定扩展资源。
- 默认在 `ISOLATED` world 中按命令注入自包含函数；不写全局变量、不插入 DOM/CSS。唯一有意的可见变化是受管页面标题前缀。
- 插件运行在用户正常、日常使用的 Chrome 中，不使用 CDP、独立沙盒或专用 Profile。
- 只有通过插件新建/受管 `new_tab`，或调用方保留 `page_id` 并显式 `attach` 的 Tab 才可操作和列出，其他 Tab 即使知道数字 ID 也会被拒绝。
- 受管 Tab 标题为 `GoWebDebugTool | 原标题`，SPA 标题变化后由隔离世界监听器重新标记；同时加入 Chrome 原生红色 `GoWebDebugTool` 标签组并替换 favicon。`detach` 移除全部标识并解除接管。非受管页面不注入、不列出、不标识。
- 受管状态存于 `chrome.storage.local`，浏览器启动事件清空，避免复用失效 Tab ID；浏览器整体重启后重新创建目标页，不复用旧 `page_id`。
- 固定 DOM 操作默认在隔离环境。MV3 CSP 不允许隔离世界任意字符串 eval，因此 `eval_js` 仅支持 `MAIN`（默认）并受页面 CSP 限制；MAIN world 不代表无痕迹。
- 点击和输入使用 DOM 事件，兼容常见 React 受控输入框；它们不是 CDP 的可信输入事件，个别控件可能需要人工操作。
- 截图使用 `chrome.tabs.captureVisibleTab`，仅截取当前可见窗口，不等价于 CDP 全页截图。

## 3. 目录设计

```text
chrome_plugin_none_cdp/
├── manifest.json              # MV3 清单、固定公钥（稳定扩展 ID）
├── service_worker.js          # WebSocket、Tab 管理、按需脚本执行
├── page_operation.js          # 自包含 DOM 操作函数（由 SW 序列化注入）
├── options.html/.js           # 桥接地址设置与连接状态
├── README.md                  # 安装、构建、MCP、能力边界
├── bridge/
│   ├── config.go              # 配置、随机 Token、loopback/Origin 校验
│   ├── types.go               # 统一请求/响应与页面模型
│   ├── hub.go                 # 单扩展连接、请求路由、超时/断连
│   ├── server.go              # REST、WebSocket、bootstrap、安全中间件
│   ├── client.go              # MCP 到桥接服务的 HTTP 客户端
│   ├── mcp.go                 # stdio MCP initialize/tools/list/tools/call
│   └── *_test.go              # 无 Chrome 单元与集成测试
└── cmd/gowebplugin/main.go     # serve / -mcp 两种入口
```

测试用例、测试配置、Token、截图、测试浏览器 Profile、职位采集结果一律放在子工程之外；仓库内只保留通用测试夹具和单元测试。

## 4. 配置与安全

默认配置 `./chrome_plugin_none_cdp/bridge.conf`，运行时文件加入 `.gitignore`：

```json
{
  "listen_host": "127.0.0.1",
  "listen_port": 29100,
  "auth_token": "<首次启动随机生成>",
  "extension_origin": "chrome-extension://<固定扩展 ID>",
  "command_timeout_ms": 60000,
  "max_human_wait_ms": 3600000
}
```

安全措施：

1. 只接受 loopback 监听地址；拒绝 `0.0.0.0`、`::` 和非回环地址。
2. 首次启动生成至少 256 bit 随机 Token，配置文件权限 `0600`，不输出到日志。
3. REST 使用 `Authorization: Bearer` 或 `X-Auth-Token`；使用常量时间比较。
4. WebSocket `CheckOrigin` 必须精确匹配已配置扩展 Origin；首包认证后才能收发命令。
5. `manifest.key` 只是固定扩展 ID 的公钥，不是私钥或访问凭证。
6. `/v1/extension/bootstrap` 只向精确匹配的扩展 Origin 返回 WebSocket 地址和 Token；普通 HTTP/HTTPS Origin 一律拒绝，避免恶意网页读取本地凭证。非浏览器客户端可伪造 Origin，因此服务仍必须只监听回环地址，Token 文件仍需保护。
7. 请求体限制大小，页面文本、DOM 和元素列表均设置上限；WebSocket 仅允许一个扩展控制端，新连接替换旧连接时使旧请求明确失败。
8. Token 不进入 URL 查询字符串、截图、页面 DOM 或测试报告。

## 5. REST API

统一信封：`{"code":0,"message":"ok","data":{...}}`。除 bootstrap/WebSocket 外均需 Token。

| 接口 | 用途 |
| --- | --- |
| `POST /v1/status` | 桥接与扩展连接状态、扩展 ID、当前时间 |
| `POST /v1/pages/list` | 仅列出显式受管且仍存在的 HTTP/HTTPS Tab，不暴露其他日常页面 |
| `POST /v1/pages/new` | 新建 Tab，等待加载；主文档可用但超时则返回 `load_timeout=true` |
| `POST /v1/pages/control` | 导航、DOM 交互、JS、等待、截图等动作 |
| `POST /v1/pages/look` | 页面元信息、文本、DOM、元素、属性、存储、截图 |
| `POST /v1/pages/close` | 关闭指定 Tab |
| `POST /v1/pages/wait-human` | 阻塞等待人工完成后的页面条件成立 |

`page_id` 使用 `ext_<chrome_tab_id>`，只在本浏览器会话内有效。关闭或导航后由调用方重新 list 校准，不缓存为永久身份。

### 5.1 Action 首批范围

- Tab/导航：`new_tab`、`close_tab`、`navigate`、`back`、`forward`、`reload`。
- DOM：`click`、`input_text`、`clear_input`、`select_option`、`key_press`、`scroll`、`scroll_to`。
- 执行：`eval_js`（`expression`、`await_promise`、`world=ISOLATED|MAIN`）。
- 等待：`wait`（固定时长或 selector）、`wait_for`（selector/text/url_contains/ready_state，可组合）。

### 5.2 Inspect 首批范围

- `page_meta`、`url`、`title`、`ping`。
- `text`、`dom`、`elements`、`attributes`。
- `local_storage`、`session_storage`（可能含敏感数据，仅按需读取）。
- `screenshot`（可见窗口 PNG）。

### 5.3 错误码

| Code | 含义 |
| --- | --- |
| 1000 / 1001 / 1002 | JSON 错误 / 参数错误 / 未授权 |
| 2000 | Tab 不存在或不可操作 |
| 2002 | 页面动作执行失败 |
| 2100 | 扩展未连接或连接中断 |
| 2101 | 扩展命令超时 |
| 2102 | 人工等待到期，条件仍未满足 |
| 3000 | 服务内部错误 |

## 6. 人工交互闭环

`wait-human` 接受 `page_id`、`timeout_ms`、提示信息 `message` 和 `ready` 条件：

```json
{
  "page_id": "ext_123",
  "timeout_ms": 600000,
  "message": "请完成登录或验证码；不要关闭此标签页",
  "ready": {"selector": ".job-list", "url_contains": "/zhaopin/"}
}
```

扩展每秒重新探测当前文档，允许等待期间发生跨页导航和执行上下文销毁；条件全部成立才返回成功。超时只报告“仍在等待人工”，不自动刷新、不点击验证码、不提交短信码。调用方可延长等待或终止任务。

## 7. stdio MCP

启动：

```bash
go build -o /path/out/gowebplugin ./chrome_plugin_none_cdp/cmd/gowebplugin
/path/out/gowebplugin -c /path/bridge.conf             # 桥接
/path/out/gowebplugin -mcp -c /path/bridge.conf        # MCP stdio
```

工具：`plugin_status`、`plugin_list_pages`、`plugin_new_page`、`plugin_control_page`、`plugin_look_page`、`plugin_close_page`、`plugin_wait_human`。

实现 `initialize`、通知、`ping`、`tools/list`、`tools/call`；输出仅为换行分隔 JSON-RPC，日志写 stderr，工具结果以 JSON 文本返回，非零业务码设置 `isError=true`。不引入第三方 MCP SDK，保持协议层小而可测。

## 8. 测试方案与验收

1. 原有 CDP 测试：`go test ./...` 不回归。
2. Go 新增测试：配置生成/权限、loopback 与 Origin、Token、REST 信封、WebSocket 鉴权、并发请求路由、断连、超时、MCP initialize/tools/list/tools/call。
3. JavaScript 静态检查：`node --check`；manifest 校验权限中无 `debugger`、无常驻 content scripts、无 web accessible resources。
4. 真实 Chrome：通过 `chrome://extensions` 人工加载/重载扩展到**日常使用的正常 Chrome**，不使用独立沙盒或 Profile，不带 `--remote-debugging-port/pipe`。只操作插件新建且带 `GoWebDebugTool | ` 前缀的受管 Tab；既有页面不点击、不导航、不关闭。
5. 通用页面闭环：新建页面 → 输入/点击 → 读取 DOM/文本 → MAIN/ISOLATED eval → 截图 → 条件等待 → 关闭。
6. MCP 闭环：真实 stdio 客户端执行 initialize、tools/list、status/list/look。
7. 猎聘验收：打开 `https://www.liepin.com`，通过可见 UI 搜索“AI”，等待职位列表，提取标题、公司、薪资、地点、链接等实际存在字段；截图和 JSON 结果保存到 `/tmp/gowebplugin-e2e-20261130`。
8. 若出现登录/验证码/人工核验，保持页面并等待人工，绝不绕过；若站点阻止未登录搜索，则如实记录受阻状态，不伪造职位结果。
9. 隔离与标识：非受管 Tab 不出现在列表、不能被操作且标题不变；受管 Tab 显示 `GoWebDebugTool | `；`detach` 后恢复普通标题且拒绝后续操作。
10. 最后重新构建并运行最新二进制，复跑单测与端到端；核对暂存区后提交、推送子模块，必要时再更新主仓库子模块指针。

---

## 10. 实现与验证记录（2026-11-30）

- 扩展版本 `0.3.0`，桥接与 MCP 同版本；`manifest_version`、`ExtensionVersion` 由 `bridge/manifest_test.go` 断言一致。
- Go 侧：`go test -race ./...` 全部通过；过程中发现并修复了原有 CDP `PageManager` 的 `PageState` 数据竞争（改为 `pageState()/setPageState()` 加锁）。
- 真实 Chrome（日常 Chrome，非 CDP、非沙盒）：新建受管页、输入、点击、条件等待、MAIN world eval、SPA 标题重标记、可见窗口截图、`detach` 后拒绝读取/关闭、`attach` 显式恢复全部通过。
- 独立 stdio MCP：7 个工具、并发 `ping`、人工等待取消、`image` 类型截图全部通过。
- 猎聘验收：`https://www.liepin.com` 首页搜索框输入 `AI` 成功，搜索结果页 `https://www.liepin.com/zhaopin/?key=AI` 可用。未登录态 DOM 提取到 40 条带真实详情链接的职位；登录态 DOM（日常 Chrome 已登录）提取到 42 条，含标题、地点、薪资、经验、学历、公司与 `job_id`，登录态卡片不暴露详情链接（需点击获取），不做伪造。
- 受管标识：红色 `GoWebDebugTool` 标签组 + `GoWebDebugTool | ` 标题 + 红色 G favicon；`/v1/pages/list` 返回 `group_title` / `group_color` 供自动断言。
- 测试脚本、配置、Token、截图与采集结果全部位于子工程外（`/tmp/gowebplugin-e2e-20261130`），子工程只保留通用夹具与单元测试。
- 已知环境因素：macOS 锁屏/休眠时 Chrome 的 Tab API 会挂起，表现为命令超时；唤醒后立即恢复，属系统状态而非接口缺陷。

### 增量记录（2026-12-06）：站点不可达信号与未提交标签页（扩展 / 桥接 0.5.0）

- 问题（经济知识库采集实测）：地址打不开时标签页停在 Chrome 错误页，`status=complete`、脚本注入全被拒；`new` / `navigate` 要等满超时才返回带 `load_timeout=true` 的「成功」，后续 `look` 只报 `2002 Frame with ID 0 is showing error page`；DNS 解析慢于超时的情况返回 `2000 tab has not committed…`。未提交的受管 Tab 还在 `pages/list` 里不可见、`close` 不掉，成为看不见的遗留标签页。
- 修复：`2004` 立即失败、`new` / `new_tab` 失败自动关闭（`keep_failed=true` 保留）、`2101` + `data.reason=not_committed` 带回 `page_id`、`pages/list` 按目标地址列出未提交 Tab（`committed=false`）、`close` 不要求已提交、`wait_for` 提交前继续等、错误信封透传 `data`；`idle_ms` 口径写入文档（从最后一条命令结束起算，`list` 不计入）。详见 [`chrome_plugin_none_cdp/README.md`](./chrome_plugin_none_cdp/README.md) §4.6。
- 验证：`go test ./chrome_plugin_none_cdp/...`、`node --test chrome_plugin_none_cdp/tests/service_worker.test.js`（17 例，mock Chrome）通过。真实 Chrome 修复前对照：连接被拒 / TLS 失败 → 8 秒后 `load_timeout=true`；DNS 解析慢于超时 → 8 秒后 `2000`。修复后的真实 Chrome 实测：需先重载扩展（旧版 Service Worker 不会自行换代码，见下一条），重载后用同一组地址复测。
- 扩展自重载：`POST /v1/extension/reload` 让 Service Worker 调 `chrome.runtime.reload()`，磁盘上的新脚本生效后重连桥接。实测 Service Worker 被桥接心跳与重连定时器一直唤着（桥接停 95 秒也不会空闲重启），不重载则旧代码一直运行。
- 权限不变（未新增 `webNavigation`），只能给出「错误页」原因，拿不到 Chrome 的网络错误码。

## 9. 已知限制

- `chrome://`、Chrome Web Store、其他扩展页面及受保护页面不可注入。
- 跨源 iframe 需要单独注入和后续扩展，首批只保证顶层 frame。
- DOM 合成事件不等于真实用户输入；文件选择器和部分系统控件不支持自动操作。
- 可见窗口截图会随窗口遮挡、最小化和 Retina 缩放变化。
- Service Worker 可能休眠；WebSocket onMessage/onClose 事件会唤醒它，后台使用 alarms/keepalive 与指数退避重连，命令服务必须容忍重连。
- 网络响应体、Console 历史、Performance Trace、Lighthouse 不属于非 CDP 插件能力。

## 增量记录（2026-12-06，0.5.1）：不依赖 eval 的同源取数 / 下载

- 问题：经济知识库管线在达拉斯联储等站点上走插件回退下载 PDF 时，`eval_js` 报
  `EvalError: Evaluating a string as JavaScript violates the following Content Security Policy directive`——这些页面的
  `script-src` 不含 `unsafe-eval`，MAIN world 的动态 eval 被页面 CSP 拒绝；页内 fetch / 下载此前只有这一条通道。
- 方案：新增 `look info=fetch`（及 `fetch_chunk` / `fetch_clear`）。它是 `page_operation.js` 里的固定函数，经
  `chrome.scripting.executeScript` 注入隔离世界，不做字符串求值，因此不受页面 CSP 约束；只允许同源地址，默认 `credentials: omit`。
  文本直接返回；二进制在页内转 base64 后按片暂存（最多两份），逐片取回后由调用方清除。附件下载不再受 `eval_js` 的 1 MiB 返回上限与页面 CSP 限制。
- 兼容：桥接对 `info` 透传，Go 侧只升级版本常量；旧扩展遇到该 `info` 返回 `unsupported non-CDP inspection`，调用方据此回退 `eval_js`。
- 文档：`chrome_plugin_none_cdp/README.md` §4.2 / §4.3 / §4.6（判定表新增「页面脚本策略禁止 unsafe-eval」一行）、两份 Agent 入口同步。
- 测试：`tests/service_worker.test.js` 新增 3 例（隔离世界注入与结果透传、二进制分片拼回原始字节并清除、跨源地址拒绝与被拒不抛错），共 21 例。

## 增量记录（2026-12-09，0.6.0）：带请求体的同源取数、响应头、大正文与 Service Worker 重启不误回收

- 问题（模型知识库采集实测）：魔搭社区列表接口是 `PUT /api/v1/dolphin/models` + JSON 请求体，而它的页面 CSP 禁止
  `unsafe-eval`（`eval_js` 报 `EvalError`），`look info=fetch` 又只支持 GET——两条通道都走不通。HuggingFace 列表接口一页
  100 条带文件清单约 70~110 万字符，超过 `fetch` 的 90 万字符上限；游标翻页靠响应头 `Link`，`fetch` 不回响应头；
  默认 60 秒命令超时会掐断慢请求；接口偶尔把模型卡里未转义的引号拼进 JSON，整页解析失败。
- 修复：`fetch` 新增 `method` / `body` / `content_type` / `headers`（白名单：内容协商类与 `x-*`，凭据头一律拒绝）、
  `response_headers`、被拒时带回 `error_text`、`max_chars` 上限提到 800 万；桥接 `commandTimeout` 与 MCP `ToolTimeout`
  跟随 `fetch` 的 `timeout_ms`（仍受 `max_human_wait_ms` 约束）。MCP 工具描述补充 `fetch` 系列 `info`。
- 附带修复：受管 Tab 的最后触碰时间只在 Service Worker 内存里，SW 重启后下一次空闲扫描会把所有受管 Tab 当成「从未触碰」
  整体关掉；现在启动时把重启时刻当作每个受管 Tab 的最后触碰。
- 通用配方（重列表页站点）：页面 `load` 迟迟不触发时，页内同源请求会被页面自己的资源请求排队饿死（HuggingFace 镜像列表页
  首个请求实测 82~289 秒）；受管页改用接口自身的轻量同源地址后 1 秒返回。接口返回非法 JSON 时按数组逐对象解析，
  坏对象丢掉出错的成员后保留其余字段。
- 验证：`node --test chrome_plugin_none_cdp/tests/service_worker.test.js`（25 例：新增 PUT + JSON 体与白名单请求头、
  凭据头 / 未知方法 / GET 带体在发请求前拒绝、被拒请求带回响应头与正文开头、超过旧上限的正文不截断、SW 重启不误回收）、
  `go test -race ./chrome_plugin_none_cdp/...`（新增 `commandTimeout` 与 MCP 超时跟随 `fetch` 截止时间）通过；
  真实 Chrome 对魔搭（PUT）、HuggingFace 镜像（`Link` 游标 + 110 万字符）实测通过。
