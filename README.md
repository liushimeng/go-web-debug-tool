<!-- markdownlint-disable -->
<div align="center">

[🇨🇳 中文](README.md) · [🇬🇧 English](README.en.md) · [🇯🇵 日本語](README.ja.md)

---

```
╔══════════════════════════════════════════════════════════════╗
║    ____         ____             ____             _     _    ║
║   / ___| ___   |  _ \  ___   __| | __ )  __ _  __| | __| |   ║
║  | |  _ / _ \  | | | |/ _ \ / _` |  _ \ / _` |/ _` |/ _` |   ║
║  | |_| | (_) | | |_| | (_) | (_| | |_) | (_| | (_| | (_| |   ║
║   \____|\___/  |____/ \___/ \__,_|____/ \__,_|\__,_|\__,_|   ║
║                                                              ║
║   Chrome DevTools · MCP for LLM Agent · Page Automation     ║
╚══════════════════════════════════════════════════════════════╝
```

## 🛰️ GoWebDebugTool · Chrome DevTools MCP · 为 LLM Agent 而生

</div>
<!-- markdownlint-restore -->

<div align="center">

[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](LICENSE)
[![PRs Welcome](https://img.shields.io/badge/PRs-welcome-brightgreen.svg)](CONTRIBUTING.md)
[![AI Agent Coded](https://img.shields.io/badge/AI--Agent-100%25-ff6b6b)](CLAUDE.md)
[![Chinese](https://img.shields.io/badge/lang-中文-red)](README.md) [![English](https://img.shields.io/badge/lang-English-blue)](README.en.md) [![日本語](https://img.shields.io/badge/lang-日本語-green)](README.ja.md)

</div>

---

> **🤖 100% AI Agent 自动编程** —— 无人工手写一行代码，无古法编程。
> 整个项目(Go 服务、CDP 客户端、5 个 RESTful 接口、Action / Inspect 双通道、SPA 反检测、守护进程管理、知识库)
> 全部由 AI Agent(Claude Code / Kilo / OpenCode 等)自主编写、测试、重构、发布。

> **⏱️ Loop Agent × Graphic Agent 双架构 · 24/7 不间断编程处理** —— 本仓库的代码生成并非
> "一次性会话产出",而是 **Loop Agent(循环调度 Agent,按轮次 / 按 issue / 按测试报告持续驱动)**
> 与 **Graphic Agent(图形 / 图像生成 Agent)** 协同工作,实现 **接近 24 小时不间断的编程处理**:
> 白天跑批、修图、整理文档,夜里由 Loop Agent 接力推进 issue、自动跑回归、写 lesson、下次接力时无缝继续。
> 本仓库是「Agent 编程」能力的一次完整展示。

---

## 📖 项目简介

**GoWebDebugTool** 是一个用 Go 实现的本地 HTTP 服务,通过 Chrome DevTools Protocol (CDP)
远程驱动真实 Chrome 浏览器,对 LLM Agent(Claude / Kilo / 其它 MCP 客户端)暴露 5 个
RESTful 接口,完成页面浏览、调试与自动化采集。

- **5 个统一信封接口**:`{code, message, data}`,Agent 可直接消费。
- **自动追踪新开 Tab**:`spawned_page_id` 直接回传,主 Agent 无需轮询。
- **环形缓冲采集**:Console / Network 日志按 60 秒健康度标记,杜绝证据链断裂。
- **Action × Inspect 双通道**:Action 是「对页面做点什么」,Inspect 是「看看页面有什么」。
- **网页操作录制（双模式）**:`record` 按步骤操作页面并录成 H.264 MP4,带可选光标/点击涟漪;插件模式支持需一次授权的 `tab_capture` 与无授权的 `visible_tab` 降级源,见 [`docs/RECORDING.md`](./docs/RECORDING.md)。
- **守护进程 + PID 互锁**:`-d` 后台保活,`--u` 优雅停止,自动清理残留 Chrome 子进程。
- **多实例隔离**:同时跑 N 个 GoWebDebugTool,各自端口 + 配置目录 + 进程组完全隔离。

### 两种明确分工的工作模式

| 模式 | 产品定位 | 浏览器连接 | 主要用途 |
| --- | --- | --- | --- |
| **CDP 调试模式** | Web 页面调试与诊断 | `chromedp` / Chrome DevTools Protocol | DOM、可信输入、Console、Network、性能 Trace、Lighthouse |
| **Chrome 插件模式** | 人工监督下的数据采集与页面交互 | MV3 扩展 + 本地 HTTP/WebSocket，**完全非 CDP** | 日常 Chrome 的受管 Tab、DOM、表单、导航、可见截图、人工等待 |

插件模式使用正常、日常 Chrome，不使用独立沙盒；只操作显式受管且标题带
`GoWebDebugTool | ` 前缀的 Tab，其他页面不注入、不列出、不标识。
遇到登录、短信、验证码或人工核验时，两种模式都只等待人工完成，不绕过站点权限或风控。
插件降低 CDP 与常驻页面痕迹，但不承诺不可检测。

插件安装、独立 MCP 和接口文档见
[`chrome_plugin_none_cdp/README.md`](./chrome_plugin_none_cdp/README.md)，完整设计见
[`20261130_144451_chrome_plugin_none_cdp_solution.md`](./20261130_144451_chrome_plugin_none_cdp_solution.md)。
**版本匹配（插件 0.8.0）**：扩展靠人工在 `chrome://extensions` 重载，桥接 / MCP 靠脚本重建，三方版本会漂移。桥接按 hello 上报的
版本 / 协议 / 能力判定 `version_match`，不匹配时旧扩展不认识的命令直接返回 `2105`（`data.hint` 是处理步骤），扩展 ≥ 0.5.0 时自动重载一次；
Chrome 侧在选项页、工具栏角标与每个受管 Tab 标题上提示；`GET http://127.0.0.1:29100/` 是不依赖扩展的诊断页。见 [`docs/EXTENSION_VERSION_MATCH.md`](./docs/EXTENSION_VERSION_MATCH.md)。

---

## 🛰️ 五个接口一览

| 接口 | 用途 | 文档 |
|------|------|------|
| `POST /NewChromePage` | 新建 Chrome 页面 | [`MCP_NewChromePage_Def.md`](./MCP_NewChromePage_Def.md) |
| `POST /ControlChromePage` | 在页面上执行动作 | [`MCP_ControlChromePage_Def.md`](./MCP_ControlChromePage_Def.md) |
| `POST /LookChromePageInfo` | 查询页面信息 | [`MCP_LookChromePageInfo_Def.md`](./MCP_LookChromePageInfo_Def.md) |
| `POST /CloseChromePage` | 关闭页面 | [`MCP_CloseChromePage_Def.md`](./MCP_CloseChromePage_Def.md) |
| `POST /ListChromePages` | 列出受管页面 | [`MCP_ListChromePages_Def.md`](./MCP_ListChromePages_Def.md) |

`page_id` 形如 `p_xxxxxxxx`,由服务端生成;Agent 视为不透明字符串保存。
若配置了 `auth_token`,所有请求需要带 `Authorization: Bearer <token>`
或 `X-Auth-Token: <token>`。

另外提供两个**人类向**的 GET 接口,便于用浏览器直接看图:

| 接口 | 用途 | 文档 |
|------|------|------|
| `GET /Screenshot?page_id=<id>&full_page=1&format=png&token=<token>` | 返回原始图片字节,浏览器直接渲染 | [`docs/SCREENSHOT_WEB.md`](./docs/SCREENSHOT_WEB.md) |
| `GET /Screenshots?token=<token>` | 截图画廊:列出全部受管页面并内嵌实时缩略图 | [`docs/SCREENSHOT_WEB.md`](./docs/SCREENSHOT_WEB.md) |

---

## ⚙️ 技术栈

| 模块 | 选型 |
|------|------|
| 🚪 后端语言 | Go 1.22+ |
| 📡 CDP 客户端 | [`chromedp/chromedp`](https://github.com/chromedp/chromedp) v0.10+ + [`chromedp/cdproto`](https://github.com/chromedp/cdproto) |
| 🌐 HTTP / JSON / 日志 / 信号 | Go 标准库,无任何额外 Web 框架 |
| 🧠 浏览器 | 系统 PATH 中的真实 Chrome / Chromium |
| 🧰 可选工具 | `lighthouse` CLI(仅 `info=lighthouse` 用到) |

---

## 🚀 快速启动

### 前置要求

- Go 1.22+
- Chrome / Chromium 已安装,执行 `google-chrome --version` 能正常输出版本号。
- Linux / macOS / WSL2(Windows 原生需手动配置 Chrome 路径)

### 安装与构建

```bash
# 1. 克隆仓库
git clone https://github.com/liusm191/GoWebDebugTool.git
cd GoWebDebugTool

# 2. 一键编译
go build -o GoWebDebugTool .

# 3. 前台运行(开发调试)
./GoWebDebugTool

# 4. 守护进程模式(后台保活)
./GoWebDebugTool -d

# 5. 优雅停止
./GoWebDebugTool -u

# 6. 一键重建并重启
./rebuild_restart_app.sh
```

> 首次启动会在工作目录生成 `GoWebDebugTool.conf`(JSON)。
> 监听地址、端口、`auth_token`、`allow_origins`、`log_*` 等均通过该文件配置。
> 完整字段表见 [`MCP_Proc_Def.md`](./MCP_Proc_Def.md) 第 10 节。
>
> ⚠️ 配置文件已加入 `.gitignore`,**不会** 被提交到仓库;线上请妥善保管 `auth_token`。

### 验证服务

```bash
# 拉起一个最简单的 page
curl -X POST http://localhost:28999/NewChromePage \
  -H "Content-Type: application/json" \
  -d '{"url":"https://example.com"}'

# 返回值形如:
# {"code":0,"message":"ok","data":{"page_id":"p_xxxxxxxx", ...}}
```

### 多实例隔离

同一台机器上可以同时运行 N 个 GoWebDebugTool,各自端口 / 配置目录 / PID 文件 /
Chrome 子进程组完全隔离(详见 [`docs/MULTI_INSTANCE.md`](./docs/MULTI_INSTANCE.md)):

```bash
# 实例 1
./GoWebDebugTool -c ./conf/inst1.json -d
# 实例 2
./GoWebDebugTool -c ./conf/inst2.json -d
```

---

## 🛠️ Action / Inspect 双通道一览

### Action(`/ControlChromePage`)

模拟人类对页面的操作。完整清单见 [`MCP_ControlChromePage_Def.md`](./MCP_ControlChromePage_Def.md)。

- `click` / `human_click`:点击 DOM 元素;`human_click` 沿贝塞尔曲线移动鼠标,带抖动延迟。
- `input_text` / `clear_input`:向输入框写入 / 清空文本,自动穿透 Shadow DOM + 同源 iframe。
- `select_option`:单选 / 多选 `<select>`,支持 `value` / `text` / `index` 多种索引方式。
- `key_press`:按键,正确处理 `Enter` / `Tab` / `ArrowDown` 等特殊键名(不会误序列化为字符)。
- `eval_js` / `eval_js_b64`:在页面上下文执行 JS,支持 base64 payload,可选 `await_promise`。
- `wait_for`:条件轮询(与插件模式同一套条件词表),含挑战页就绪 `challenge:true`——反爬站点导航后先等挑战页过去再等业务选择器(≥ 0.8.3)。
- `upload_file` / `navigate` / `wait` / `heartbeat` / `screenshot` / `new_tab` / `search_web` / 录制 `record` …

### Inspect(`/LookChromePageInfo`)

观察页面里发生了什么。完整清单见 [`MCP_LookChromePageInfo_Def.md`](./MCP_LookChromePageInfo_Def.md)。

- `console` / `network`:环形缓冲采集,带 `collection_healthy` 健康度标记。
- `dom` / `elements` / `attributes`:DOM 子树 / 选择器匹配节点 / 属性字典。
- `cookies` / `local_storage` / `session_storage`:浏览器侧存储快照。
- `performance` / `metrics` / `lighthouse`:性能追踪与审计。
- `screenshot`:页面截图(PNG / JPEG),支持 `full_page` / `clip` 区域裁剪。

---

## 📚 文档导航

| 入口 | 说明 |
|------|------|
| [`MCP_Proc_Def.md`](./MCP_Proc_Def.md) | Agent 接入主文档:概览、CLI、认证、错误码表、典型流程 |
| [`MCP_NewChromePage_Def.md`](./MCP_NewChromePage_Def.md) | `/NewChromePage` 入参 / 返回 / 示例 |
| [`MCP_ControlChromePage_Def.md`](./MCP_ControlChromePage_Def.md) | `/ControlChromePage` 所有 action 详解 |
| [`MCP_LookChromePageInfo_Def.md`](./MCP_LookChromePageInfo_Def.md) | `/LookChromePageInfo` 所有 info 详解 |
| [`MCP_CloseChromePage_Def.md`](./MCP_CloseChromePage_Def.md) | `/CloseChromePage` 资源释放约定 |
| [`MCP_ListChromePages_Def.md`](./MCP_ListChromePages_Def.md) | `/ListChromePages` 多 page 状态查询 |
| [`CLAUDE.md`](./CLAUDE.md) | 开发者 SOP:目录结构、命名规则、修改 API 的强制流程 |
| [`AGENTS.md`](./AGENTS.md) | SubAgent 拆分策略(Orchestrator 必读) |
| [`docs/INDEX.md`](./docs/INDEX.md) | 知识库总目录(架构 / 生命周期 / 反检测 / 重连 / 多实例) |
| [`docs/SCREENSHOT_WEB.md`](./docs/SCREENSHOT_WEB.md) | 浏览器直开截图与截图画廊(`GET /Screenshot`、`GET /Screenshots`) |
| [`docs/RECORDING.md`](./docs/RECORDING.md) | CDP / 非 CDP 插件网页操作录制：参数、授权、降级、错误码与示例 |
| [`docs/EXTENSION_VERSION_MATCH.md`](./docs/EXTENSION_VERSION_MATCH.md) | 插件版本匹配：桥接 / MCP / 扩展三方对齐、`2105` 门禁、自动重载、Chrome 侧提示与升级流程 |
| [`chrome_plugin_none_cdp/README.md`](./chrome_plugin_none_cdp/README.md) | **非 CDP 插件模式**：日常 Chrome、受管 Tab、独立 MCP、人工等待 |

---

## 🧪 自动化测试

```bash
# 不依赖真实 Chrome 跑测试,page_manager 通过 mock CDP context 验证
go test ./...
```

CDP 真实端到端请自行准备一台带 Chrome 的环境,然后通过 `/NewChromePage` +
`/ControlChromePage action=eval_js` 自检。真实录制用
`GWDT_RECORD_E2E=1 go test -run TestRecordingRealChrome -v .`；插件真实浏览器录制在父仓库
用 `BREEZE_WEB_RECORD_E2E=1` 跑 `tests/test_plugin_recording_e2e.py`。

---

## 📁 项目结构

```
.
├── main.go                       入口;解析 CLI、加载 config、启动 HTTP server
├── config.go                     配置加载 / 校验 / 默认值 / 回写
├── logger.go                     分级日志,按 log_level 过滤
├── pid_manager.go                PID 文件读写、守护进程互锁
├── http_server.go                路由、CORS、auth 中间件、统一信封封装
├── page_manager.go               map[string]*PageEntry + RWMutex + 环形缓冲
├── handler_new_page.go           POST /NewChromePage
├── handler_control_page.go       POST /ControlChromePage 分派器
├── handler_look_page.go          POST /LookChromePageInfo 分派器
├── handler_close_page.go         POST /CloseChromePage
├── handler_list_pages.go         POST /ListChromePages
├── handler_screenshot_web.go     GET /Screenshot 与 GET /Screenshots(浏览器直开截图 / 画廊)
├── chrome_actions.go             所有 action 的具体实现 (click/input/eval_js/...)
├── chrome_recording.go           CDP 网页录制（screencast / 脚本步骤 / 光标叠层）
├── recorder/                     双模式共享录制引擎（时间轴 / ffmpeg MP4 / AVI 兜底）
├── chrome_inspect.go             所有 info 的具体实现 (console/network/dom/...)
├── chrome_inspect_screenshot.go  截图捕获实现(POST base64 与原始字节共用)
├── chrome_plugin_none_cdp/       非 CDP MV3 插件、独立 Go 桥接与 stdio MCP
├── reconnect.go                  CDP 断线重连、target.Created 订阅
├── errors.go                     错误码常量与构造函数
├── docs/                         知识库:架构 / 生命周期 / Action / Inspect / 反检测 / 重连 / 多实例 / 截图直开
└── rebuild_restart_app.sh        一键重建并重启脚本
```

---

## ⚠️ 安全提醒

- **`auth_token`** 默认空,本机调试请忽略;生产 / 共享环境 **必须** 设置非空值,否则任何能访问到端口的请求都可驱动浏览器。
- **`allow_origins`** 默认 `["*"]`,仅本地使用安全;公网暴露前必须改为白名单(例如 `["http://localhost:5173"]`)。
- **`eval_js`** 等同于让外部代码在被调试页面里跑任意 JS;启用 `auth_token` 是必须项。
- **`upload_file`** 只接受绝对路径,但仍应避免传入敏感路径。
- **`remote_debug_url`** 若配合外部已有 Chrome 实例,注意该端口不要绑公网。

---

## 🤝 关注与支持

如果你觉得这个项目有趣,欢迎关注我在各平台的账号,观看完整的演示视频:

| 平台 | 搜索账号 |
|------|---------|
| 快手 | **封刀灌海** |
| 抖音 | **封刀灌海** |
| B站 | **封刀灌海** |
| 小红书 | **封刀灌海** |
| 微信视频号 | **封刀灌海** |

---

## ☕ 打赏支持

项目的服务器、API 调用等均有持续成本。如果这个项目对你有帮助或你觉得有趣,欢迎打赏支持:

| 微信打赏 | 支付宝打赏 |
|:--------:|:----------:|
| ![微信收款码](ProjectPic/wechat_qr.jpg) | ![支付宝收款码](ProjectPic/alipay_qr.jpg) |

> 打赏二维码位于仓库 `ProjectPic/` 目录;首次 push 后可在 GitHub / Gitee 直接查看。

**联系方式**:

- 📱 手机:`13520647302`
- 💬 微信:`liushimeng109117198`

---

## 📜 协议

本项目以 **MIT License** 开放源代码 —— 详见 [`LICENSE`](./LICENSE) 文件。

---

## 🌟 Star / Watch / Fork

如果这个项目对你有帮助,请:

- ⭐ **Star** 本仓库 —— 让更多人看到 Agent 编程的力量
- 👁️ **Watch** —— 跟进后续迭代
- 🍴 **Fork** —— 在你的环境里再造一座 Chrome MCP 调试平台

---

**版本**:v1.0.0  |  **最后更新**:2026-08-28  |  **构建**:Agent 自动构建
