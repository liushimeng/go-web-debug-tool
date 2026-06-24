# MCP_ListChromePages_Def — 列出受管 Chrome 页面

## 1. 用途

返回当前 `page_manager` 中所有 **存活** 的页面索引。常用于：

- Agent **启动**时同步真实状态，避免重复打开页面。
- 接到 `2000 page_id not found` 或 `2001 CDP disconnected` 后 **恢复上下文**：
  根据返回结果重新建立 `page_id ↔ 业务语义` 的映射。
- 主 Agent 在派发 SubAgent 前，确认当前页面拓扑结构 (有多少 Tab、各自 URL)。

## 2. URL

```
POST http://<listen_host>:<listen_port>/ListChromePages
Content-Type: application/json
```

认证规则同 [`MCP_Proc_Def.md`](./MCP_Proc_Def.md) 第 3 节。

## 3. Request Body 参数表

请求体可以为空对象，**当前版本不接受任何参数**。

| 字段 | 类型 | 必填 | 说明 |
|------|------|------|------|
| (无) | — | — | 请求体传 `{}` 即可。 |

> 为前向兼容预留：未来可能新增 `filter` 字段；现阶段传入未知字段会被忽略 (不返回 1001)。

## 4. Response Body 数据结构

```json
{
  "code": 0,
  "message": "ok",
  "data": {
    "pages": [
      {
        "page_id": "p_8f2a3c91",
        "url": "https://example.com/login",
        "title": "Login — Example",
        "created_at": "2026-06-24T09:14:55Z"
      }
    ]
  }
}
```

| 字段 | 类型 | 说明 |
|------|------|------|
| `pages` | array | 所有受管页面；可能为空数组。 |
| `pages[].page_id` | string | 形如 `p_xxxxxxxx`。 |
| `pages[].url` | string | 当前 URL (重定向后)；可能与 `/NewChromePage` 时的 URL 不一致。 |
| `pages[].title` | string | 最近一次采样到的 `document.title`。 |
| `pages[].created_at` | string | 创建时间，RFC3339 格式。 |

返回顺序按 `created_at` 升序。

## 5. 行为说明

1. 只返回 `page_manager` 已知的页面；通过浏览器内手动新建但未被服务端登记的页面 **不会** 出现 (一般不发生，因为
   服务端订阅了 `target.Created`)。
2. 若某个页面在过去发生过 `2003` 崩溃且尚未被 `/CloseChromePage` 清理，仍可能出现在列表中，
   但对其调用 `/ControlChromePage` / `/LookChromePageInfo` 会立即返回 `2003`。
3. 本接口不访问 CDP (除非需要刷新 title)，因此延迟稳定，不会被 `2001` 打断。

## 6. 错误码示例

| Code | 触发条件 |
|------|----------|
| 1000 | 请求体不是合法 JSON |
| 1002 | 未通过认证 |
| 3000 | 内部错误 |

> 本接口不会返回 `2000/2001/2002/2003`。

错误响应示例：

```json
{
  "code": 1002,
  "message": "unauthorized",
  "data": null
}
```

## 7. 调用示例

### 7.1 请求

```json
{}
```

### 7.2 成功响应 (有两个页面)

```json
{
  "code": 0,
  "message": "ok",
  "data": {
    "pages": [
      {
        "page_id": "p_8f2a3c91",
        "url": "https://example.com/login",
        "title": "Login — Example",
        "created_at": "2026-06-24T09:14:55Z"
      },
      {
        "page_id": "p_19bbe70d",
        "url": "https://docs.example.com/",
        "title": "Docs",
        "created_at": "2026-06-24T09:17:02Z"
      }
    ]
  }
}
```

### 7.3 成功响应 (无页面)

```json
{
  "code": 0,
  "message": "ok",
  "data": { "pages": [] }
}
```
