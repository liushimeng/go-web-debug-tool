# KILO.md — Kilo Agent 入口指针

> 本文件是 **Kilo Agent** 进入本仓库的最短路径。详细内容都在被链接的文档里，请不要把它们再复制到这里。

## 文档指引

- **Agent 接入主文档**：[`MCP_Proc_Def.md`](./MCP_Proc_Def.md) — 服务概览、CLI、认证、错误码、五个接口一览、典型流程。
- **开发与运维 SOP**：[`CLAUDE.md`](./CLAUDE.md) — 编译、目录结构、命名规则、修改 API 的强制流程。
- **SubAgent 拆分策略**：[`AGENT.md`](./AGENT.md) — 何时派生 SubAgent、上下文压缩、异常重连、资源清理。

## 项目简介

**GoWebDebugTool** 是一个 Go 实现的本地 HTTP 服务，通过 Chrome DevTools Protocol 远程驱动真实 Chrome，
对外提供 5 个统一信封 (`{code,message,data}`) 的 RESTful 接口，让 LLM Agent 能浏览、调试、采集网页。

默认监听 `http://localhost:28999`；启用 `auth_token` 时所有请求需带 `Authorization: Bearer <token>`
或 `X-Auth-Token: <token>`。

## 入口 API 列表

| 接口 | 用途 | 详细文档 |
|------|------|----------|
| `POST /NewChromePage` | 新建一个 Chrome 页面 | [`MCP_NewChromePage_Def.md`](./MCP_NewChromePage_Def.md) |
| `POST /ControlChromePage` | 在页面上执行动作 (click / input / eval_js / 等) | [`MCP_ControlChromePage_Def.md`](./MCP_ControlChromePage_Def.md) |
| `POST /LookChromePageInfo` | 查询页面信息 (console / network / dom / screenshot / 等) | [`MCP_LookChromePageInfo_Def.md`](./MCP_LookChromePageInfo_Def.md) |
| `POST /CloseChromePage` | 关闭页面，释放资源 | [`MCP_CloseChromePage_Def.md`](./MCP_CloseChromePage_Def.md) |
| `POST /ListChromePages` | 列出当前所有受管页面 | [`MCP_ListChromePages_Def.md`](./MCP_ListChromePages_Def.md) |

> 所有 `page_id` 形如 `p_xxxxxxxx`，由服务端生成，Agent 视为不透明字符串保存即可。
