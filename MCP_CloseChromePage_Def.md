# MCP_CloseChromePage_Def — 关闭 Chrome 页面

## 1. 用途

关闭指定 `page_id` 对应的 Chrome 页面 (标签)，并 **释放服务端持有的所有相关资源**：
- chromedp 的 `context.Context` 及其 `cancel`。
- Console / Network 环形缓冲。
- 该 `page_id` 在 `page_manager` 中的索引项。

**Agent 必须** 在每个任务结束时调用本接口；否则该 `page_id` 会一直占用 `max_pages` 名额，
直到服务端进程退出。这是 SubAgent 协作的硬性约束 (详见 [`AGENT.md`](./AGENT.md) 第 6 节「资源清理保障」)。

## 2. URL

```
POST http://<listen_host>:<listen_port>/CloseChromePage
Content-Type: application/json
```

认证规则同 [`MCP_Proc_Def.md`](./MCP_Proc_Def.md) 第 3 节。

## 3. Request Body 参数表

| 字段 | 类型 | 必填 | 说明 |
|------|------|------|------|
| `page_id` | string | 是 | 目标页面 ID，形如 `p_xxxxxxxx`。 |

## 4. Response Body 数据结构

成功响应：

```json
{
  "code": 0,
  "message": "ok",
  "data": { "closed": true }
}
```

| 字段 | 说明 |
|------|------|
| `closed` | 固定为 `true`；语义化字段，便于客户端记日志。 |

## 5. 行为说明

1. 在 `page_manager` 查找 `page_id`：
   - 不存在 → 返回 `2000`。Agent 可视为「已经关掉了」，幂等地继续后续清理。
2. 取消 chromedp context (`cancel()`)，等待 Target 实际关闭 (上限 `page_timeout_seconds`)。
3. 删除环形缓冲与索引项。即使目标 Tab 因为浏览器进程异常而无法回收，索引项也会被清理，确保 `max_pages` 不被泄漏。
4. 若该 `page_id` 是当前浏览器的最后一个页面，**不会**自动退出 Chrome 进程；浏览器实例由 allocator 在服务关停时统一回收。
5. 关闭过程中的 CDP 异常 (例如远端已断开) 视为「目标即将被释放」，不返回 `2001`，而是正常返回 `closed: true`。
6. **自动感知**：如果用户直接在 Chrome 中手动关闭了标签页（或 JS 自动关闭），服务端会通过 CDP 事件自动感知并清理对应的 `PageEntry`，无需 Agent 额外调用本接口。再次 `/ListChromePages` 时该 page_id 已经消失。

## 6. 错误码示例

| Code | 触发条件 |
|------|----------|
| 1000 | 请求体不是合法 JSON |
| 1001 | `page_id` 缺失 |
| 1002 | 未通过认证 |
| 2000 | `page_id` 不存在 (例如已关闭过) |
| 3000 | 内部错误 (例如 cancel 长时间未返回) |

错误响应示例：

```json
{
  "code": 2000,
  "message": "page_id not found: p_xxxxxxxx",
  "data": null
}
```

## 7. 调用示例

### 7.1 请求

```json
{ "page_id": "p_8f2a3c91" }
```

### 7.2 成功响应

```json
{
  "code": 0,
  "message": "ok",
  "data": { "closed": true }
}
```

### 7.3 重复关闭 (幂等场景)

第二次对同一 `page_id` 调用：

```json
{
  "code": 2000,
  "message": "page_id not found: p_8f2a3c91",
  "data": null
}
```

> Agent 可把 `2000` 视为「已经处于目标状态」，**不应**重试。
