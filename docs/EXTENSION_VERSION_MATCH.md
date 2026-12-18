# 插件模式版本匹配：桥接 / MCP / Chrome 扩展三方对齐与提示体系

> 时间：2026-12-18  
> 基线：子模块 `main` @ `ad54e7d`，插件 0.7.0（桥接 = 扩展 = 0.7.0）  
> 目标版本：**0.8.0**  
> 适用范围：`chrome_plugin_none_cdp/`（非 CDP 插件模式）的 Go 桥接、stdio MCP 与 MV3 扩展。根工程 CDP 模式不涉及。

---

## 1. 背景与问题

插件模式由三个**独立部署、独立更新**的部分组成：

| 部分 | 产物 | 版本来源 | 更新方式 |
| --- | --- | --- | --- |
| 桥接 | `gowebplugin`（HTTP + WebSocket） | `bridge/types.go` 的 `ExtensionVersion` | `go build` 后重启进程 |
| MCP | `gowebplugin -mcp`（stdio JSON-RPC） | 同一常量，编译进 MCP 二进制 | 替换二进制后**重启 Agent / MCP 客户端** |
| 扩展 | MV3 Service Worker | `manifest.json` 的 `version` | **人工**在 `chrome://extensions` 点「重新加载」或重新「加载已解压的扩展程序」 |

扩展的安装与更新必须人工操作 Chrome 的插件管理页，而桥接 / MCP 可以被脚本重建。`git pull` 之后三者的版本很容易漂移：

1. 源码已是新版，浏览器里的扩展仍是旧版（没点「重新加载」）——旧扩展没有新版的 `info` / 错误码，表现为「`fetch` 不支持」「`2004` 变成等满超时」等**像站点问题**的故障。
2. 扩展已重载成新版，桥接二进制还是旧的——扩展上报的新字段被旧桥接丢弃，行为不可预期。
3. 桥接已重启成新版，Agent 里的 MCP 进程仍是旧二进制——MCP 不转发新工具 / 新参数。

0.7.0 及之前只在 `/v1/status` 里放了一个 `extension_outdated: true`，调用方不主动查就看不到；Chrome 里没有任何提示；MCP 进程完全不参与版本判断。

## 2. 现状代码分析（0.7.0）

| 位置 | 现状 | 缺口 |
| --- | --- | --- |
| `bridge/types.go` `ExtensionVersion` | 桥接与 MCP 共用的唯一版本常量 | 没有「协议版本」「最低可协作扩展版本」的概念 |
| `bridge/manifest_test.go` | 断言 `manifest.json` 的 `version == ExtensionVersion` | 只约束**磁盘源码**，不约束**浏览器里正在运行的扩展** |
| `bridge/hub.go` `extensionHello` | hello 带 `extension_version` | 不带协议版本与能力清单；桥接无法知道旧扩展到底支持哪些命令 |
| `bridge/hub.go` `Run()` | 校验 Token 后直接发布连接、发 `hello_ok` | `hello_ok` 不带回任何版本信息，扩展无从得知自己过旧 |
| `bridge/hub.go` `Call()` | 任何命令都直接发给扩展 | 没有「这条命令当前扩展认不认」的门禁，旧扩展只能回 `2002 unsupported non-CDP action`，调用方分不清是「扩展过旧」还是「参数错」 |
| `bridge/hub.go` `Status()` | `versionLess(ext, bridge)` → `extension_outdated` | 只识别「扩展 < 桥接」；扩展比桥接新（桥接过旧）、协议不一致、未上报版本都识别不出来 |
| `bridge/server.go` | 只有 JSON API（全部 Bearer 鉴权） | 没有供人直接打开的诊断页；扩展过旧时人无从得知该做什么 |
| `bridge/mcp.go` / `client.go` | MCP 进程只做 HTTP 转发 | 不比较自身版本与桥接版本；`initialize` 的说明文字没有版本指引；工具结果里没有版本警告 |
| `service_worker.js` `connect()` | hello 上报 `extension_version`；`hello_ok` 只用来置 `socketAuthenticated` | 收到匹配结果也不展示；工具栏图标、选项页、受管 Tab 标题都不会反映版本状态 |
| `service_worker.js` `handleCommand()` | `switch (action)` 分派 | 没有可枚举的能力清单可供上报 |
| `options.html` / `options.js` | 只显示扩展 ID / 是否连上 / 桥接地址 | 无版本信息、无处理步骤、无「重新加载」入口 |
| `page_operation.js` `badge` | 固定标题前缀 `GoWebDebugTool \| ` 与红色 G 图标 | 版本异常时受管页没有任何可见标识 |
| 文档 | README 只描述 `extension_outdated` | 没有错误码、升级流程、Agent 处理方式 |

## 3. 目标与非目标

**目标**

1. 桥接成为版本匹配的**唯一权威**：按「协议版本 + 最低扩展版本 + 能力清单」判定匹配结果，并在命令发出前做门禁。
2. 不匹配时，**所有相关 Chrome 页面**都给出足够的提示：扩展选项页（横幅 + 处理步骤 + 一键重载 / 打开 `chrome://extensions`）、扩展工具栏角标、每个受管 Tab 的标题与图标，以及一个**不依赖扩展**的桥接诊断页 `GET /`。
3. MCP 服务参与匹配：`initialize` 指引、专用工具 `plugin_check_version`、不匹配时每次工具结果都带警告。
4. 能自愈的场景自动自愈：扩展 ≥ 0.5.0 但落后于桥接时，桥接自动让扩展重载一次（带防循环守卫）；不能自愈的场景给出明确的人工步骤。
5. 错误码 `2105` 专用于「版本不匹配」，`data` 里带齐处理所需字段，Agent 不需要再去读文档。

**非目标**

- 不做自动安装 / 自动更新扩展（品牌 Chrome 忽略 `--load-extension`，安装只能人工）。
- 不做桥接 / MCP 二进制的自动重建，只给出命令。
- 不改变 CDP 模式与受管 Tab 的安全边界（不绕过登录 / 验证码，不注入常驻脚本）。

## 4. 版本模型

```text
                 ┌──────────────┐  HTTP + Bearer   ┌──────────────┐  WebSocket + hello  ┌──────────────┐
 Agent ─ stdio ─▶│ MCP 进程      │─────────────────▶│ 桥接          │◀───────────────────│ MV3 扩展      │
                 │ mcp_version   │                  │ bridge_version│  extension_version  │ (Chrome 里)   │
                 └──────────────┘                  │ protocol      │  protocol_version   └──────────────┘
                                                   │ min_extension │  capabilities
                                                   └──────────────┘
```

四个量：

| 量 | 定义 | 作用 |
| --- | --- | --- |
| `bridge_version` | 桥接二进制的 `ExtensionVersion` | 匹配基准 |
| `protocol_version` | 扩展 ↔ 桥接 WebSocket 报文协议版本（`bridge/compat.go` 与扩展 `version.js` 各有一份，测试保证一致）。**只在出现不兼容的报文变更时递增** | 不一致即视为无法协作，除清理类命令外全部拒绝 |
| `min_extension_version` | 桥接愿意协作的最低扩展版本（0.8.0 起为 `0.5.0`，即支持 `extension_reload` 的首个版本） | 低于它的扩展无法自愈，只能提示人工重载 |
| `capabilities` | 扩展上报的命令清单（`click`、`look:fetch`…）。旧扩展不上报时，桥接用内置的「命令 → 最低扩展版本」表 | 按命令精确门禁，而不是一刀切 |

### 4.1 匹配结果

`match` 取值与处置（`VersionMatch`）：

| `match` | 条件 | `compatible` | 门禁 | 处置 |
| --- | --- | --- | --- | --- |
| `ok` | `ext == bridge` 且协议一致 | true | 无 | — |
| `extension_outdated` | `min ≤ ext < bridge` | true | 仅拒绝扩展尚不支持的命令（`2105`） | 桥接自动发一次 `extension_reload`（`reload_advised=true`）；仍不一致则提示手动重载 |
| `extension_too_old` | `ext < min` | false | 除清理类命令外全部拒绝 | 提示到 `chrome://extensions` 重载 / 重装 |
| `bridge_outdated` | `ext > bridge` | true | 按能力清单 | 提示重新编译并重启桥接 |
| `protocol_mismatch` | 协议版本不一致 | false | 除清理类命令外全部拒绝 | 提示两侧更新到同一版本 |
| `unknown` | 扩展未上报版本 | false | 除清理类命令外全部拒绝 | 提示重载 / 重装 |
| `disconnected` | 扩展未连接 | false | 全部 `2100`（原有行为） | 提示唤醒 / 连接扩展 |

清理类命令（`list` / `close` / `close_tab` / `close_all`）在任何匹配结果下都放行，保证调用方永远能收尾；`extension_reload` 在 `compatible=true` 时放行。

### 4.2 命令 → 最低扩展版本（`commandMinVersion`）

| 命令 | 最低扩展版本 |
| --- | --- |
| `extension_reload` | 0.5.0 |
| `look` + `info=fetch` / `fetch_chunk` / `fetch_clear` | 0.5.1 |
| `look` + `info=fetch` 且带 `method` / `body` / `headers` / `response_headers` | 0.6.0 |
| `start_recording` / `stop_recording` / `recording_status` / `record` | 0.7.0 |
| 其余 | 0.0.0（始终可用） |

扩展上报了 `capabilities` 时以清单为准（更精确），没上报时才查这张表。

## 5. 协议变更

### 5.1 hello（扩展 → 桥接）

```json
{
  "type": "hello", "token": "…", "extension_id": "dmjbeokdnjmfaijgcalbplhceclaepgd",
  "extension_version": "0.8.0", "protocol_version": 1,
  "capabilities": ["list", "new", "close", "…", "look:fetch", "look:screenshot"]
}
```

### 5.2 hello_ok（桥接 → 扩展，新增字段）

```json
{
  "type": "hello_ok", "extension_id": "dmjbeokdnjmfaijgcalbplhceclaepgd",
  "bridge_version": "0.8.0", "protocol_version": 1, "min_extension_version": "0.5.0",
  "version_match": "extension_outdated", "compatible": true, "reload_advised": true,
  "hint": "Chrome 插件版本过旧：扩展 0.7.0 < 桥接 0.8.0。桥接会自动让扩展重载一次；…"
}
```

旧桥接（< 0.8.0）不发这些字段：新扩展把「缺少 `bridge_version`」视为 `bridge_outdated`。旧扩展忽略未知字段，不受影响。

### 5.3 `/v1/status` 新增字段

```json
{
  "extension_connected": true, "extension_version": "0.7.0",
  "bridge_version": "0.8.0", "extension_outdated": true,
  "auto_reload_outdated_extension": true, "status_page": "http://127.0.0.1:29100/",
  "version_match": {
    "match": "extension_outdated", "compatible": true, "reload_advised": true,
    "bridge_version": "0.8.0", "protocol_version": 1, "min_extension_version": "0.5.0",
    "extension_version": "0.7.0", "extension_protocol_version": 1,
    "extension_capabilities": null, "hint": "Chrome 插件版本过旧：…"
  }
}
```

`extension_outdated` 保留（语义不变：`ext < bridge`），新增 `version_match` 对象为权威。

### 5.4 错误码 `2105`（Extension version mismatch）

```json
{
  "code": 2105,
  "message": "Chrome extension 0.7.0 does not support action \"start_recording\" (requires extension 0.7.0, bridge 0.8.0): reload the extension at chrome://extensions or POST /v1/extension/reload",
  "data": {
    "reason": "action_unsupported", "action": "start_recording", "required_version": "0.7.0",
    "extension_version": "0.7.0", "bridge_version": "0.8.0", "min_extension_version": "0.5.0",
    "match": "extension_outdated", "hint": "…", "status_page": "http://127.0.0.1:29100/"
  }
}
```

`data.reason`：`extension_too_old` / `extension_outdated` / `bridge_outdated` / `protocol_mismatch` / `unknown` / `action_unsupported` / `not_in_capabilities`。

### 5.5 `GET /`：桥接诊断页（新增）

- 人类在 Chrome 里直接打开 `http://127.0.0.1:29100/`，看到桥接版本、扩展版本、匹配结果与**分场景的处理步骤**；每 5 秒自动刷新。
- 不需要 Token（页面不含 Token、不含受管页地址，只展示版本与连接状态）；仍受 Host 校验与 loopback 监听约束，不发 CORS 头，第三方网页读不到内容；响应带 `nosniff` / `DENY` / `no-store`。
- 这是**唯一不依赖扩展**的提示面：扩展完全坏掉 / 过旧时仍然可用。Agent 在 `2105` 的 `data.status_page` 里拿到地址后转告用户。

## 6. 桥接实现

| 文件 | 变更 |
| --- | --- |
| `bridge/compat.go`（新） | `ProtocolVersion`、`MinExtensionVersion`、`VersionMatch`、`MatchVersion()`、`CheckCommand()`、`commandMinVersion`、`versionLess` / `versionAtLeast`（自 `hub.go` 迁入） |
| `bridge/hub.go` | hello 多收 `protocol_version` / `capabilities`；`Run()` 计算 `VersionMatch`、`hello_ok` 带回匹配结果、按配置自动发一次 `extension_reload`；`Call()` 发命令前 `CheckCommand`，不通过直接回 `2105`（命令不出桥接）；`Status()` 输出 `version_match` |
| `bridge/status_page.go`（新） | `GET /` 诊断页渲染（`html/template`，全部动态文本转义） |
| `bridge/server.go` | 注册 `GET /{$}`；`/v1/status` 附 `status_page` / `auto_reload_outdated_extension`；`NewServer` 把配置注入 Hub |
| `bridge/config.go` | 新增 `auto_reload_outdated_extension`（默认 `true`） |
| `bridge/types.go` | `CodeExtensionVersionMismatch = 2105`；`ExtensionVersion = "0.8.0"` |

### 6.1 自动重载与防循环

- 触发：`auto_reload_outdated_extension=true` 且 `match=extension_outdated`（扩展 ≥ 0.5.0 才认识 `extension_reload`）。
- 守卫：桥接进程内按**扩展版本号**记一次（`autoReloaded[ext]`）。磁盘源码仍是旧版时重载后还是旧版，不会再触发第二次；桥接重启后计数清零，最多再来一次。
- 时机：`hello_ok` 与 `config` 推送之后延迟 1 秒再发，此时连接刚建立、在途命令最少；重载期间在途命令按既有约定以 `2100` 失败。
- `extension_too_old`（< 0.5.0）不自动重载：旧扩展不认识该命令，只能提示人工。

## 7. MCP 实现

| 文件 | 变更 |
| --- | --- |
| `bridge/client.go` | `Client.Version`（MCP 二进制版本）、`Status()`、带 TTL（10 s）的版本缓存 `versionWarning()` |
| `bridge/mcp.go` | `initialize` 的 `serverInfo.version` 与 `instructions`（版本指引 + 当前匹配摘要，桥接不可达时如实说明）；新增工具 `plugin_check_version`；非状态类工具调用在已知不匹配时追加一条警告 `text` content |

- `plugin_check_version`：返回 `{mcp_version, bridge_version, bridge_reachable, extension_version, match, compatible, hint, status_page, mcp_matches_bridge}`，是 Agent 开工前的第一步。
- 警告追加在 `content` 末尾，`content[0]` 仍是原有信封，不改变既有解析。
- MCP 只做「提醒」，不做拦截：门禁的权威在桥接，避免两边规则不一致。

## 8. Chrome 侧提示

| 提示面 | 触发 | 表现 | 适用 |
| --- | --- | --- | --- |
| **扩展选项页** `options.html` | `hello_ok` 带回非 `ok` 的匹配结果（存 `chrome.storage.local.bridge_version_status`，选项页监听变化实时刷新） | 顶部红色横幅：匹配结果 + 桥接给出的处理步骤；按钮「重新加载扩展」「打开 chrome://extensions」；版本表（扩展 / 桥接 / 协议 / 最低版本） | 扩展 ≥ 0.8.0 |
| **工具栏角标** | 同上 | 图标红色 `!` 角标，悬停标题「插件版本过旧（0.7.0 < 桥接 0.8.0），点「选项」查看处理步骤」 | 扩展 ≥ 0.8.0 |
| **受管 Tab 标题 / 图标** | 同上，`badge` 操作新增 `notice` 参数，重连后对全部受管 Tab 重新打标 | 标题 `GoWebDebugTool ⚠插件过旧 \| 原标题`（前缀 `GoWebDebugTool` 不变），favicon 换成橙色 `!`；匹配恢复后自动换回 | 扩展 ≥ 0.8.0 |
| **桥接诊断页** `GET /` | 任何时候 | 见 §5.5 | 任何版本（含扩展未安装） |
| **Agent 侧** | `2105` / `plugin_check_version` / 工具结果警告 | `hint` + `status_page`，Agent 原文转告用户 | 任何版本 |

旧扩展（< 0.8.0）收不到新字段、也没有新 UI，这是人工安装方式的固有限制；对它只能靠桥接诊断页、Agent 转告与自动重载（≥ 0.5.0）。**从 0.8.0 起**，扩展自己就能把提示显示在所有相关 Chrome 页面上。

`notice` 文案：`extension_outdated` / `extension_too_old` → 「插件过旧」；`bridge_outdated` → 「桥接过旧」；`protocol_mismatch` / `unknown` → 「版本不匹配」。

## 9. 升级与安装流程

| 场景 | 现象 | 处理 |
| --- | --- | --- |
| 源码更新、桥接已重建重启、扩展未重载（≥ 0.5.0） | `match=extension_outdated`，桥接自动发 `extension_reload` | 通常无需人工；`/v1/status` 几秒内变成 `ok` |
| 同上但磁盘源码仍是旧版 | 自动重载一次后仍 `extension_outdated` | `git pull` 后到 `chrome://extensions` 重载；或移除后重新「加载已解压的扩展程序」选 `chrome_plugin_none_cdp` |
| 扩展 < 0.5.0 | `match=extension_too_old`，命令全部 `2105` | 人工到 `chrome://extensions` 重载 / 重装（诊断页有步骤） |
| 扩展已重载、桥接二进制未重建 | `match=bridge_outdated`，受管 Tab 标题「⚠桥接过旧」 | `go build -o /tmp/gowebplugin ./chrome_plugin_none_cdp/cmd/gowebplugin` 后重启桥接 |
| 桥接已重启、MCP 二进制未替换 | `plugin_check_version.mcp_matches_bridge=false`，每次工具结果带警告 | 替换 MCP 二进制并重启 Agent / MCP 客户端 |
| 扩展完全没装 / 没连上 | `extension_connected=false`，`match=disconnected` | 打开诊断页；按 README 安装；打开一次扩展选项页唤醒 Service Worker |

**本次 0.7.0 → 0.8.0 的实际步骤**：`git pull` → `chrome_plugin_none_cdp/scripts/upgrade_bridge.sh`（编译到新文件名、确认没有别人的受管页、停旧进程、换二进制、后台启动、等扩展重连并打印 `version_match`；扩展 ≥ 0.5.0 时自动重载）→ 看到 `版本匹配：扩展 0.8.0 = 桥接 0.8.0` → 替换 MCP 二进制并重启 Agent / MCP 客户端。

> 不要在旧桥接运行时手工 `go build -o /tmp/gowebplugin`：本机 `go build -o` 是原地覆盖（inode 不变），macOS 会让运行中的旧进程因代码签名失效被 SIGKILL。总是先编译到新文件名，停旧进程后再 `mv`。

## 10. 测试与验收

| 层 | 用例 | 文件 |
| --- | --- | --- |
| Go 单元 | 版本比较；七种 `match` 的判定；`CheckCommand` 对 0.4.1 / 0.5.0 / 0.7.0 / 当前版 / 桥接过旧 / 协议不一致 / 上报能力清单的门禁；清理类命令始终放行 | `bridge/compat_test.go` |
| Go 集成 | hello_ok 带回匹配字段；旧扩展的 `new` 在桥接被拒 `2105` 且**不发给扩展**；`list` 照常透传；`/v1/status` 的 `version_match`；`GET /` 含提示且不含 Token；自动重载只发一次 | `bridge/server_test.go` |
| Go MCP | 工具数 8；`plugin_check_version` 结构；`initialize` 指引；桥接版本不同时工具结果追加警告 | `bridge/mcp_test.go` |
| Go 契约 | `manifest.json` 版本 == `ExtensionVersion`；`version.js` 的协议常量 == `ProtocolVersion`；SW hello 带 `protocol_version` | `bridge/manifest_test.go` |
| Node | hello 上报协议版本与能力清单，且清单覆盖全部分派动作；`hello_ok` 匹配结果写入存储、角标、受管 Tab 标题 `notice`；旧桥接（无字段）判为 `bridge_outdated`；`ok` 清除提示；选项页消息 `extension_reload` / `open_extensions_page` | `tests/service_worker.test.js` |

验收命令：

```bash
go test -race ./chrome_plugin_none_cdp/...
node --test chrome_plugin_none_cdp/tests/service_worker.test.js   # Node ≥ 18
go build -o /tmp/gowebplugin ./chrome_plugin_none_cdp/cmd/gowebplugin && /tmp/gowebplugin -v
```

真实链路验收（不影响生产桥接，用独立端口与配置）：`gowebplugin -c /tmp/vmatch.conf`（端口 29199）→ 用 `curl` 以旧版本 hello 配对 → `/v1/status` 显示 `extension_outdated`、`new` 返回 `2105`、`GET /` 显示提示。

## 11. 风险与回滚

| 风险 | 缓解 |
| --- | --- |
| 门禁过严：扩展 < 0.5.0 的用户升级桥接后被全拒 | 错误信封带完整处理步骤与诊断页地址；清理类命令始终放行；`auto_reload_outdated_extension` 可关 |
| 自动重载打断在途命令 | 只在连接刚建立时发一次（每个扩展版本一次）；在途命令按既有 `2100` 约定处理；可用配置关闭 |
| 旧桥接 + 新扩展被误判 | `bridge_outdated` 不拦截命令，只提示 |
| 诊断页泄露信息 | 不含 Token / 受管页地址；Host 校验 + 无 CORS + `no-store` |
| 能力清单与实际分派漂移 | 清单由分派表 `Object.keys()` 派生，Node 测试断言覆盖全部动作 |

回滚：把 `manifest.json` 与 `ExtensionVersion` 改回 0.7.0 并重载扩展 / 重启桥接即可；`2105` 与新字段都是增量，旧调用方不受影响。

## 12. 文件清单

- 代码：`bridge/compat.go`、`bridge/status_page.go`、`bridge/hub.go`、`bridge/server.go`、`bridge/config.go`、`bridge/types.go`、`bridge/client.go`、`bridge/mcp.go`、`cmd/gowebplugin/main.go`
- 扩展：`version.js`（新）、`service_worker.js`、`page_operation.js`、`options.html`、`options.js`、`manifest.json`（0.8.0）
- 测试：`bridge/compat_test.go`（新）、`bridge/server_test.go`、`bridge/mcp_test.go`、`bridge/manifest_test.go`、`tests/service_worker.test.js`
- 文档：本文、`chrome_plugin_none_cdp/README.md`、`chrome_plugin_none_cdp/CLAUDE.md` / `AGENTS.md`、根 `CLAUDE.md` / `AGENTS.md` / `README.md`、`MCP_Proc_Def.md`、`docs/INDEX.md`、父仓库 `Docs/AI-Tool/Note_Tool_GoWebDebugTool.md`
