# MCP_BatchEval_Def — 批量执行 eval_js

## 1. 用途

在指定 `page_id` 的页面上**一次性串行执行多条** `eval_js` 表达式，把 N 次 HTTP 往返折叠成一次。
本接口是 [MCP_ControlChromePage_Def.md](./MCP_ControlChromePage_Def.md) 中 `action=eval_js` 的批量优化版本，
针对 [UseReport/测试工具使用报告_20260902_141143.md](./UseReport/测试工具使用报告_20260902_141143.md) §4.3
长期建议「批量接口：考虑新增 `/BatchEval` 接口，减少 HTTP 往返次数」而设计。

## 2. URL

```
POST http://<listen_host>:<listen_port>/BatchEval
Content-Type: application/json
```

认证规则同 [`MCP_Proc_Def.md`](./MCP_Proc_Def.md) 第 3 节：若配置了 `auth_token`，请求头必须携带
`Authorization: Bearer <token>` 或 `X-Auth-Token: <token>`。

## 3. Request Body 参数表

| 字段 | 类型 | 必填 | 说明 |
|------|------|------|------|
| `page_id` | string | 是 | 目标页面 ID，形如 `p_xxxxxxxx`。 |
| `items` | array | 是 | eval_js 批量执行项列表，**长度 1-64**（超过 64 直接返回 1001）。 |
| `fail_fast` | bool | 否 | 默认 `false`。`true` 时任一条目失败立即中断后续，结果集 `truncated=true`。 |
| `per_item_timeout_ms` | int | 否 | 批量统一设置每条 `Runtime.evaluate` 的子预算（毫秒）。若 `item.params.timeout_ms` 已显式给出，则该项不被覆盖。 |

### 3.1 `items` 单项结构

| 字段 | 类型 | 必填 | 说明 |
|------|------|------|------|
| `label` | string | 否 | 自定义标签，用于把第几条对应到业务步骤；服务端原样回显。 |
| `params` | object | 是 | 与 `ControlChromePage action=eval_js` 的 `params` 完全一致：`expression` / `expression_b64` / `script` / `script_b64` / `await_promise` / `timeout_ms`（可单独覆盖）。 |

## 4. Response Body 数据结构

```json
{
  "code": 0,
  "message": "ok",
  "data": {
    "results": [
      {
        "index": 0,
        "label": "step-1",
        "ok": true,
        "code": 0,
        "result": { "type": "number", "value": 42 }
      },
      {
        "index": 1,
        "label": "step-2",
        "ok": false,
        "code": 2002,
        "message": "action execution failed: selector not found"
      }
    ],
    "succeeded": 1,
    "failed": 1,
    "duration_ms": 1234,
    "truncated": false
  }
}
```

| 字段 | 说明 |
|------|------|
| `results` | 与 `items` 顺序严格对齐的执行结果数组。 |
| `results[i].index` | 条目索引（与请求 `items` 数组索引一致）。 |
| `results[i].label` | 回显请求中的 `label`（若有）。 |
| `results[i].ok` | `true`=eval 成功，读 `result` 字段；`false`=失败，读 `code`/`message` 字段。 |
| `results[i].code` | 失败时对齐外部信封语义（2002/3000 等），可直接当 `ErrActionFailed` 处理；成功时固定 `0`。 |
| `results[i].result` | 表达式求值结果（与 `eval_js` 返回值结构一致），失败时省略。 |
| `succeeded` | 成功条数。 |
| `failed` | 失败条数。 |
| `duration_ms` | 整批执行总耗时（毫秒）。 |
| `truncated` | 仅 `fail_fast=true` 且发生失败时为 `true`，表示后续条目被跳过。 |

**整体 `code` 语义**：
- `code=0`：HTTP 层正常受理（不代表所有条目成功）。单条失败不改变整体信封，需要看每条 `results[i].ok`。
- `code=1001`：参数错误（如 `page_id` 缺失、`items` 为空、超过 64 条上限）。
- `code=2000`：`page_id` 不存在。
- `code=2001`：页面已断连。

## 5. 行为说明

1. 服务端先用 `page_id` 在 `page_manager` 查找对应 chromedp context；找不到返回 `2000`。
2. 整批受 `page_timeout_seconds` 软超时 + `page_timeout_seconds*2` 兜底硬超时保护，
   与 `ControlChromePage` 的两层超时机制一致。
3. **串行执行**。chromedp 在同一 page ctx 上并发 `Run()` 不安全；服务端持有 `entry.actionMu`，
   保证与同一页面上的其它 action 互斥（不会出现 eval_js 与 reload 交叉）。
4. 单条 `params.timeout_ms` 未给出时，优先用 `per_item_timeout_ms`（若给定）；仍未给出则走 `page_timeout_seconds` 软超时。
5. 若 `fail_fast=true` 且任一条目失败，剩余条目跳过，`results` 中不包含跳过项，
   `truncated=true` 提示。

## 6. 错误码示例

| Code | 触发条件 |
|------|----------|
| 1000 | 请求体不是合法 JSON |
| 1001 | `page_id`/`items` 缺失，或 `items` 为空，或超过 64 条上限 |
| 1002 | 未通过 `auth_token` 校验 |
| 2000 | `page_id` 不存在或已关闭 |
| 2001 | CDP 断开 |
| 3000 | 服务端内部错误 |

错误响应示例：

```json
{
  "code": 1001,
  "message": "items exceeds max 64 (got 70)",
  "data": null
}
```

## 7. 调用示例

### 7.1 简单批量执行

请求：

```json
{
  "page_id": "p_8f2a3c91",
  "items": [
    {
      "label": "check-button",
      "params": { "expression": "document.querySelector('#chatBtnOK').disabled === false" }
    },
    {
      "label": "get-title",
      "params": { "expression": "document.title" }
    },
    {
      "label": "fetch-weather",
      "params": {
        "expression": "(async()=>{const r=await fetch('https://api.example.com/weather');return await r.json();})()",
        "await_promise": true
      }
    }
  ],
  "per_item_timeout_ms": 10000
}
```

响应：

```json
{
  "code": 0,
  "message": "ok",
  "data": {
    "results": [
      { "index": 0, "label": "check-button", "ok": true, "code": 0, "result": { "type": "boolean", "value": false } },
      { "index": 1, "label": "get-title", "ok": true, "code": 0, "result": { "type": "string", "value": "Sample Room" } },
      { "index": 2, "label": "fetch-weather", "ok": true, "code": 0, "result": { "type": "object", "value": { "temp": 22, "city": "Shanghai" } } }
    ],
    "succeeded": 3,
    "failed": 0,
    "duration_ms": 412,
    "truncated": false
  }
}
```

### 7.2 fail_fast 模式

请求：

```json
{
  "page_id": "p_8f2a3c91",
  "items": [
    { "label": "step-1", "params": { "expression": "document.title" } },
    { "label": "step-2", "params": { "expression": "throw new Error('故意失败')" } }
  ],
  "fail_fast": true
}
```

响应：

```json
{
  "code": 0,
  "message": "ok",
  "data": {
    "results": [
      { "index": 0, "label": "step-1", "ok": true, "code": 0, "result": { "type": "string", "value": "Sample Room" } },
      { "index": 1, "label": "step-2", "ok": false, "code": 2002, "message": "action execution failed: Error: 故意失败" }
    ],
    "succeeded": 1,
    "failed": 1,
    "duration_ms": 87,
    "truncated": true
  }
}
```

## 8. 设计要点

- **串行 + 互斥**：本接口与 `ControlChromePage` 共用 `entry.actionMu`，不会出现并发执行；
  与单条 `eval_js` 相比，N 次 HTTP 往返折叠成一次，对高频轮询场景（如每 200ms 调一次）收益明显。
- **单条失败不影响后续**：默认 `fail_fast=false` 时，一条失败不会中断剩余条目；
  返回的 `results` 按原序保留所有条目，方便 caller 决策重试或跳过。
- **超时分层**：整批受 `page_timeout_seconds` 兜底；单条可用 `item.params.timeout_ms`
  或批量 `per_item_timeout_ms` 独立限制；与 `ControlChromePage action=eval_js` 的 `timeout_ms` 语义一致。
- **安全上限**：单请求最多 64 条，防止单请求把服务端拖死；若需要更大批量，建议分批调用。
- **不引入新协议字段**：本接口仅返回信封 + 结果集，无新 action/info 语义，
  便于 SubAgent 复用现有 `eval_js` 知识。

## 9. 与其它接口的关系

- **`ControlChromePage action=eval_js`**：单条入口，本接口是其批量优化版。
- **`ControlChromePage action=heartbeat`**：轻量心跳，用于保活；本接口每次调用也会刷新 `LastUsedAt`。
- **`LookChromePageInfo info=ping`**：轻量探活，不执行任意 JS；适合批次开始前快速健康检查。
- 本接口**不触发**新标签 / 新窗口（不像 `new_tab`），因此 `spawned_page_id` 不适用。
