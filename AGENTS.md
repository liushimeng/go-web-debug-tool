# AGENTS.md — SubAgent 拆分策略 (Orchestrator 必读)

本文件定义了 **主 Agent 何时应该派生 SubAgent**、SubAgent 之间如何分工与回流数据，以及围绕
`GoWebDebugTool` 五接口的协作约束。

接口字段与错误码的权威定义在 [`MCP_Proc_Def.md`](./MCP_Proc_Def.md)；本文件只讨论 **使用策略**。
完整知识库索引见 [`docs/INDEX.md`](./docs/INDEX.md)。

---

## 1. 多标签页状态管理

主 Agent **必须** 持有一张全局的 `page_id ↔ 业务语义` 索引表 (例如：`p_8f2a3c91 → "登录页"`)。

- 启动或长时间空闲后，先调用 [`/ListChromePages`](./MCP_ListChromePages_Def.md)
  同步真实状态，再决定是否复用 / 新建页面。
- 任何 `2000 page_id not found` 都视为「本地索引漂移」，**立即** 重新拉取 `/ListChromePages` 修正。
- `/ControlChromePage` 响应中的 `spawned_page_id` **必须** 在收到的一瞬间登记到索引表，
  否则后续 SubAgent 无法定位新 Tab。
- 推荐为每个 `page_id` 附带元数据 `{ purpose, opened_by_agent, opened_at }`，便于清理与排错。

---

## 2. 高级调试能力

主 Agent 在性能 / 审计场景应优先通过 [`/LookChromePageInfo`](./MCP_LookChromePageInfo_Def.md) 获取数据：

- **Performance Trace**：`info=performance`，通过 `params.action = "start"` 与 `"stop"` 成对调用。
  长流程中应在「主要交互前」start、「关键渲染完成后」stop，区间尽量收紧，避免 trace 过大。
- **Lighthouse**：`info=lighthouse`，**耗时 10-60 秒**，需要环境安装 `lighthouse` CLI；
  若返回 `2002 lighthouse CLI not found`，Agent 应回退到 `info=performance` + `info=metrics` 的组合。
- **Metrics**：`info=metrics`，即时 JS 堆 / 布局计数等，开销极低，可在 SubAgent 中高频采集后汇总。

---

## 3. 安全与权限控制

- **`auto_connect`**：若开启，服务启动时会自动连到 `remote_debug_url` 指向的已有 Chrome 实例；
  Agent **不应** 假设浏览器是「干净」状态，调用前先 `/ListChromePages` 看真实情况。
- **`auth_token`**：生产环境必填；SubAgent 由主 Agent 传递 token，禁止硬编码到 prompt。
- **`allow_origins`**：浏览器扩展或 Web UI 接入需要 CORS 时配置；公网暴露必须改成白名单。
- 主 Agent **不要** 把 `auth_token` 通过截图或日志透出给最终用户。

---

## 4. SubAgent 任务拆分标准 (核心)

### 4.1 触发条件 (满足任意一条即可派生 SubAgent)

- **≥ 2 个页面联动**：例如登录页 → 业务页 → 第三方 OAuth 回调页。
- **单流程超过 10 步**：连续的填表 / 上传 / 等待 / 断言；主 Agent 上下文会被刷爆。
- **需要并行采集多页面信息**：例如同时抓 3 个域名的 `info=network` 比对接口耗时。
- **涉及上传或长时间等待**：`upload_file` + `wait`，或 `lighthouse` (10-60 秒)。

### 4.2 拆分方式

- **主 Agent 持有页面索引表**：业务语义 ↔ `page_id` 的映射。
- **每个 SubAgent 仅持有 1-2 个 `page_id`**：所有操作都围绕这两个 ID 展开，**不需要** 知道其他页面的存在。
- **SubAgent 收到的 prompt 必须包含**：
  - 所负责的 `page_id` 列表 (字面值)。
  - 服务地址与 `auth_token`。
  - 期望的输出 schema (见 4.3)。

### 4.3 数据回流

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

### 4.4 上下文压缩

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

## 5. 异常处理与重连机制

| 错误码 | 含义 | SubAgent 推荐策略 |
|--------|------|---------------------|
| `2000` | `page_id` 不存在 | 上报主 Agent；不要重试。 |
| `2001` | CDP 断开 | 等待 1-3 秒后重试一次；连续 3 次失败则向主 Agent 报「需要重建页面」。 |
| `2003` | 页面崩溃 | 立刻调用 `/CloseChromePage` 清理；本任务失败，由主 Agent 决定是否重开页面重做。 |
| `2002` | 动作执行失败 | 视具体 message 决定：selector 没找到 → 让 `/LookChromePageInfo info=elements` 重新定位再试；其他通常不重试。 |

主 Agent 的重试预算应是 **有限的**：建议同一原子任务最多 3 次重连，超出后把错误上抛给用户，而不是无限循环。

---

## 6. 资源清理保障

- 每个 `page_id` 的生命周期由 **创建它的 Agent** 负责。
- SubAgent 结束时 **必须** 对自己创建的所有 `page_id` 调用
  [`/CloseChromePage`](./MCP_CloseChromePage_Def.md)；返回 `2000` 视为已清理，不重试。
- 主 Agent 在派发 SubAgent 时如果显式传入了既有 `page_id`，那么该 `page_id` **不属于 SubAgent**，
  SubAgent 不应自行关闭，避免影响其他 SubAgent。
- 服务自身的 graceful shutdown 会在 `SIGINT/SIGTERM` 时取消所有 page 与 allocator，
  但 Agent 不应依赖这一兜底。

---

## 7. 日志与可观测性

- 服务端日志默认写在 `log_file` (`./GoWebDebugTool.log`)；级别由 `log_level` 控制。
- 每个 HTTP 请求记录：`method` / `path` / `page_id` / `action` 或 `info` / `latency_ms` / `code`。
- SubAgent **不应** 主动去读服务端日志；排错信息应该走 HTTP 响应的 `message` 字段。
- 主 Agent 若需要审计，建议在自身侧记录每一次 HTTP 请求/响应的摘要，而非依赖服务端日志。

---

## 8. 配置热校验反馈

- 服务启动期会一次性校验 `GoWebDebugTool.conf`：
  - **JSON 语法错误** → 进程以非零退出，**不会** 覆盖文件，等待人工修复。
  - 字段越界 (端口 / `log_level` / `max_pages`) → 回退默认值并写回，`Warn` 一条提示。
- 主 Agent 如发现 `GoWebDebugTool` 进程无法启动，应优先提示用户检查配置文件首行报错；
  **不要** 自动 `rm` 或重写该文件 (会丢失用户自定义)。
- 配置项变更后必须重启进程才生效；当前版本不支持运行期热加载。
