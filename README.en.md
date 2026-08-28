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

## 🛰️ GoWebDebugTool · Chrome DevTools MCP · Built for LLM Agents

</div>
<!-- markdownlint-restore -->

<div align="center">

[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](LICENSE)
[![PRs Welcome](https://img.shields.io/badge/PRs-welcome-brightgreen.svg)](CONTRIBUTING.md)
[![AI Agent Coded](https://img.shields.io/badge/AI--Agent-100%25-ff6b6b)](CLAUDE.md)
[![Chinese](https://img.shields.io/badge/lang-中文-red)](README.md) [![English](https://img.shields.io/badge/lang-English-blue)](README.en.md) [![日本語](https://img.shields.io/badge/lang-日本語-green)](README.ja.md)

</div>

---

> **🤖 100% AI Agent Auto-Programmed** — No human wrote a single line of code. No legacy hand-coding.
> The entire project (Go service, CDP client, 5 RESTful endpoints, Action / Inspect dual-channel,
> SPA anti-detect, daemon lifecycle, knowledge base) was autonomously written, tested, refactored,
> and released by AI Agents (Claude Code / Kilo / OpenCode / etc.).
>
> **⏱️ Loop Agent × Graphic Agent dual architecture · 24/7 non-stop programming** — The code in this repo
> is not a "one-shot session product", but the output of a continuous collaboration between a
> **Loop Agent (a scheduling agent that drives round-by-round, issue-by-issue, and report-by-report iteration)**
> and a **Graphic Agent (the asset / image agent)**, achieving **near-24-hour non-stop programming**:
> batch generation and documentation during the day, Loop Agent takes over the night shift to advance
> issues, run regressions, write lessons, and seamlessly hand off to the next shift.
> This repository is a full demonstration of "Agent Programming" capability.

---

## 📖 What is GoWebDebugTool?

**GoWebDebugTool** is a local HTTP service written in Go that drives a real Chrome browser through
the Chrome DevTools Protocol (CDP). It exposes **5 RESTful endpoints** to LLM Agents (Claude / Kilo /
other MCP clients) for page browsing, debugging, and automated data collection.

- **5 unified-envelope endpoints** — `{code, message, data}` so Agents consume them directly.
- **Auto-tracks new Tabs** — `spawned_page_id` is returned immediately, no polling needed.
- **Ring-buffered collection** — Console / Network logs with a `collection_healthy` health flag
  refreshed every 60 s, so evidence chains never silently break.
- **Action × Inspect dual channel** — Actions do things on the page, Inspect looks at what's there.
- **Daemon + PID lock** — `-d` for background keep-alive, `-u` for graceful shutdown, with
  automatic cleanup of orphaned Chrome children on startup.
- **Multi-instance isolation** — Run N GoWebDebugTool instances side-by-side, each with its own
  port, config dir, PID file, and Chrome process group.

---

## 🛰️ Five Endpoints at a Glance

| Endpoint | Purpose | Doc |
|----------|---------|-----|
| `POST /NewChromePage` | Create a new Chrome page | [`MCP_NewChromePage_Def.md`](./MCP_NewChromePage_Def.md) |
| `POST /ControlChromePage` | Execute an action on the page | [`MCP_ControlChromePage_Def.md`](./MCP_ControlChromePage_Def.md) |
| `POST /LookChromePageInfo` | Inspect page state | [`MCP_LookChromePageInfo_Def.md`](./MCP_LookChromePageInfo_Def.md) |
| `POST /CloseChromePage` | Close a page and release resources | [`MCP_CloseChromePage_Def.md`](./MCP_CloseChromePage_Def.md) |
| `POST /ListChromePages` | List all managed pages | [`MCP_ListChromePages_Def.md`](./MCP_ListChromePages_Def.md) |

`page_id` looks like `p_xxxxxxxx`, generated server-side. Agents should treat it as an opaque string.
If `auth_token` is configured, every request must carry `Authorization: Bearer <token>` or
`X-Auth-Token: <token>`.

---

## ⚙️ Tech Stack

| Layer | Choice |
|-------|--------|
| 🚪 Backend language | Go 1.22+ |
| 📡 CDP client | [`chromedp/chromedp`](https://github.com/chromedp/chromedp) v0.10+ + [`chromedp/cdproto`](https://github.com/chromedp/cdproto) |
| 🌐 HTTP / JSON / Logging / Signals | Go standard library — no extra web frameworks |
| 🧠 Browser | Real Chrome / Chromium from `PATH` |
| 🧰 Optional tool | `lighthouse` CLI (only used by `info=lighthouse`) |

---

## 🚀 Quick Start

### Prerequisites

- Go 1.22+
- Chrome / Chromium installed — `google-chrome --version` must print a version.
- Linux / macOS / WSL2 (Windows native users must set the Chrome path manually).

### Install & Build

```bash
# 1. Clone
git clone https://github.com/liusm191/GoWebDebugTool.git
cd GoWebDebugTool

# 2. Build
go build -o GoWebDebugTool .

# 3. Foreground (development)
./GoWebDebugTool

# 4. Daemon mode (background keep-alive)
./GoWebDebugTool -d

# 5. Graceful stop
./GoWebDebugTool -u

# 6. One-shot rebuild + restart
./rebuild_restart_app.sh
```

> On first launch, a default `GoWebDebugTool.conf` (JSON) is generated in the working directory.
> Bind address, port, `auth_token`, `allow_origins`, `log_*` are all configured here.
> The full schema is documented in [`MCP_Proc_Def.md`](./MCP_Proc_Def.md) §10.
>
> ⚠️ The config file is in `.gitignore` and is **never** committed. Guard your `auth_token`.

### Sanity Check

```bash
# Open the simplest possible page
curl -X POST http://localhost:28999/NewChromePage \
  -H "Content-Type: application/json" \
  -d '{"url":"https://example.com"}'

# Returns:
# {"code":0,"message":"ok","data":{"page_id":"p_xxxxxxxx", ...}}
```

### Multi-instance Isolation

Run N GoWebDebugTool instances side-by-side on the same host. Each gets its own port, config dir,
PID file, and Chrome process group — see [`docs/MULTI_INSTANCE.md`](./docs/MULTI_INSTANCE.md):

```bash
./GoWebDebugTool -c ./conf/inst1.json -d   # instance 1
./GoWebDebugTool -c ./conf/inst2.json -d   # instance 2
```

---

## 🛠️ Action / Inspect at a Glance

### Action (`/ControlChromePage`)

Drive the page like a human. Full reference: [`MCP_ControlChromePage_Def.md`](./MCP_ControlChromePage_Def.md).

- `click` / `human_click` — click a DOM element; `human_click` follows a Bézier curve with jittered delay.
- `input_text` / `clear_input` — write / clear text in inputs, transparently piercing Shadow DOM + same-origin iframes.
- `select_option` — single / multi-select, by `value` / `text` / `index`.
- `key_press` — presses keys, correctly handling `Enter` / `Tab` / `ArrowDown` (not silently typed as characters).
- `eval_js` / `eval_js_b64` — run JS in the page context, with optional base64 payload and `await_promise`.
- `upload_file` / `navigate` / `wait` / `heartbeat` / `screenshot` / `new_tab` …

### Inspect (`/LookChromePageInfo`)

Observe what is happening inside the page. Full reference: [`MCP_LookChromePageInfo_Def.md`](./MCP_LookChromePageInfo_Def.md).

- `console` / `network` — ring-buffered with a `collection_healthy` flag.
- `dom` / `elements` / `attributes` — subtree / selector-matched nodes / attribute dict.
- `cookies` / `local_storage` / `session_storage` — browser-side storage snapshots.
- `performance` / `metrics` / `lighthouse` — performance tracing & audit.
- `screenshot` — PNG / JPEG, with `full_page` or `clip` region.

---

## 📚 Documentation Index

| Entry | Purpose |
|-------|---------|
| [`MCP_Proc_Def.md`](./MCP_Proc_Def.md) | Agent onboarding: overview, CLI, auth, error codes, typical flow |
| [`MCP_NewChromePage_Def.md`](./MCP_NewChromePage_Def.md) | `/NewChromePage` params / returns / examples |
| [`MCP_ControlChromePage_Def.md`](./MCP_ControlChromePage_Def.md) | All `/ControlChromePage` actions in detail |
| [`MCP_LookChromePageInfo_Def.md`](./MCP_LookChromePageInfo_Def.md) | All `/LookChromePageInfo` info types in detail |
| [`MCP_CloseChromePage_Def.md`](./MCP_CloseChromePage_Def.md) | `/CloseChromePage` resource-release conventions |
| [`MCP_ListChromePages_Def.md`](./MCP_ListChromePages_Def.md) | `/ListChromePages` multi-page state query |
| [`CLAUDE.md`](./CLAUDE.md) | Developer SOP: directory layout, naming rules, the mandatory API-change flow |
| [`AGENTS.md`](./AGENTS.md) | SubAgent splitting strategy (must-read for Orchestrators) |
| [`docs/INDEX.md`](./docs/INDEX.md) | Knowledge-base index (architecture / lifecycle / anti-detect / reconnect / multi-instance) |

---

## 🧪 Tests

```bash
# Unit tests do NOT require a real Chrome — page_manager is validated via mock CDP context.
go test ./...
```

For true CDP end-to-end, prepare a Chrome-enabled host and drive it via `/NewChromePage` +
`/ControlChromePage action=eval_js`.

---

## 📁 Project Layout

```
.
├── main.go                       entry: CLI parsing, config load, HTTP server boot
├── config.go                     config load / validate / defaults / write-back
├── logger.go                     leveled logging with log_level filter
├── pid_manager.go                PID file read/write, daemon interlock
├── http_server.go                routes, CORS, auth middleware, unified envelope
├── page_manager.go               map[string]*PageEntry + RWMutex + ring buffer
├── handler_new_page.go           POST /NewChromePage
├── handler_control_page.go       POST /ControlChromePage dispatcher
├── handler_look_page.go          POST /LookChromePageInfo dispatcher
├── handler_close_page.go         POST /CloseChromePage
├── handler_list_pages.go         POST /ListChromePages
├── chrome_actions.go             all action implementations (click/input/eval_js/...)
├── chrome_inspect.go             all info implementations (console/network/dom/...)
├── reconnect.go                  CDP reconnect + target.Created subscription
├── errors.go                     error code constants and constructors
├── docs/                         knowledge base: architecture / lifecycle / Action / Inspect / anti-detect / reconnect / multi-instance
└── rebuild_restart_app.sh        one-shot rebuild + restart script
```

---

## ⚠️ Security Notes

- **`auth_token`** is empty by default for local dev. Set it to a non-empty value in any shared / production environment.
- **`allow_origins`** defaults to `["*"]` for local safety. Switch to a whitelist before any public exposure (e.g. `["http://localhost:5173"]`).
- **`eval_js`** is equivalent to letting arbitrary JS run inside the debugged page. `auth_token` must be set.
- **`upload_file`** accepts absolute paths only. Still, avoid feeding it sensitive paths.
- **`remote_debug_url`** — if you point at an existing Chrome instance, do not bind its debug port publicly.

---

## 🤝 Follow & Support

If this project is useful, come find me on the platforms below:

| Platform | Handle |
|----------|--------|
| Kuaishou | **封刀灌海** |
| Douyin | **封刀灌海** |
| Bilibili | **封刀灌海** |
| Xiaohongshu | **封刀灌海** |
| WeChat Channels | **封刀灌海** |

---

## ☕ Sponsor

Servers, API calls, and so on all keep costing money. If this project helped you, consider sponsoring:

| WeChat | Alipay |
|:------:|:------:|
| ![WeChat QR](ProjectPic/wechat_qr.jpg) | ![Alipay QR](ProjectPic/alipay_qr.jpg) |

> QR codes live in the repo's `ProjectPic/` folder and are visible directly on GitHub / Gitee after the first push.

**Contact**:

- 📱 Phone: `13520647302`
- 💬 WeChat: `liushimeng109117198`

---

## 📜 License

This project is released under the **MIT License** — see [`LICENSE`](./LICENSE).

---

## 🌟 Star / Watch / Fork

If this project is useful, please:

- ⭐ **Star** the repo — let more people discover the power of Agent-driven dev.
- 👁️ **Watch** — keep up with future iterations.
- 🍴 **Fork** — stand up your own Chrome MCP debugging platform.

---

**Version**: v1.0.0  |  **Last updated**: 2026-08-28  |  **Build**: Agent auto-built
