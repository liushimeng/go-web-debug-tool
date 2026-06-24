# GoWebDebugTool

> 一个 Go 实现的本地 HTTP 服务，通过 Chrome DevTools Protocol (CDP) 远程驱动真实 Chrome 浏览器，
> 为 LLM Agent (Claude / Kilo / 其它 MCP 客户端) 提供页面浏览、调试、自动化采集能力。

- 单进程常驻，默认监听 `http://localhost:28999`
- 5 个 RESTful 接口，统一信封 `{code, message, data}`
- 自动追踪新开 Tab，`spawned_page_id` 直接回传
- Console / Network 环形缓冲，Agent 按需取摘要
- 支持守护模式 (`-d`)、优雅停止 (`-u`)、PID 互锁

---

## 安装与构建

依赖：Go 1.22+，Chrome 已安装于系统 PATH。

```sh
git clone https://github.com/liusm191/GoWebDebugTool.git
cd GoWebDebugTool
go build -o GoWebDebugTool .
```

可选：性能审计需要外部 `lighthouse` CLI (Node.js 工具链)。未安装时
`/LookChromePageInfo info=lighthouse` 会返回 `2002`，其他接口不受影响。

---

## 运行

| 操作 | 命令 |
|------|------|
| 前台运行 (开发) | `./GoWebDebugTool` |
| 守护进程模式 | `./GoWebDebugTool -d` |
| 停止 | `./GoWebDebugTool -u` |
| 指定配置文件 | `./GoWebDebugTool -c /path/to/conf` |
| 查看版本 | `./GoWebDebugTool -v` |
| 一键重建并重启 | `./rebuild_restart_app.sh` |

首次启动会在工作目录生成 `GoWebDebugTool.conf` (JSON)。监听地址、端口、`auth_token`、
`allow_origins`、`log_*` 等均通过该文件配置。完整字段表见
[`MCP_Proc_Def.md`](./MCP_Proc_Def.md) 第 10 节。

---

## 五个接口一览

| 接口 | 用途 | 文档 |
|------|------|------|
| `POST /NewChromePage` | 新建 Chrome 页面 | [`MCP_NewChromePage_Def.md`](./MCP_NewChromePage_Def.md) |
| `POST /ControlChromePage` | 在页面上执行动作 | [`MCP_ControlChromePage_Def.md`](./MCP_ControlChromePage_Def.md) |
| `POST /LookChromePageInfo` | 查询页面信息 | [`MCP_LookChromePageInfo_Def.md`](./MCP_LookChromePageInfo_Def.md) |
| `POST /CloseChromePage` | 关闭页面 | [`MCP_CloseChromePage_Def.md`](./MCP_CloseChromePage_Def.md) |
| `POST /ListChromePages` | 列出受管页面 | [`MCP_ListChromePages_Def.md`](./MCP_ListChromePages_Def.md) |

`page_id` 形如 `p_xxxxxxxx`，由服务端生成；Agent 视为不透明字符串保存。
若配置了 `auth_token`，所有请求需要带 `Authorization: Bearer <token>`
或 `X-Auth-Token: <token>`。

---

## 文档入口

- **Agent 接入主文档**：[`MCP_Proc_Def.md`](./MCP_Proc_Def.md) — 概览、CLI、认证、错误码、典型流程。
- **开发者 SOP**：[`CLAUDE.md`](./CLAUDE.md) — 目录结构、命名规则、修改 API 的强制流程。
- **SubAgent 拆分策略**：[`AGENT.md`](./AGENT.md) — 主 Agent 何时派生 SubAgent，如何回流数据。
- **Kilo 入口指针**：[`KILO.md`](./KILO.md)

---

## License

详见 LICENSE 文件 (TBD)。
