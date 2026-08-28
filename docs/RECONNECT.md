# RECONNECT.md — CDP 断线重连与错误分类

> 本文档描述 GoWebDebugTool 如何分类 CDP 错误、何时重试、以及错误到错误码的映射策略。

---

## 1. 核心设计原则

**ctx 超时 ≠ CDP 断线**

这是整个错误处理体系最重要的设计决策：

| 场景 | 表面现象 | 实际状态 | 正确处理 |
|------|----------|----------|----------|
| action 执行超时 | chromedp.Run 返回 "context canceled" | CDP 连接仍存活 | 2002 (ActionFailed)，page 仍可用 |
| CDP transport 断开 | chromedp.Run 返回 "websocket: close" | Chrome 进程已死/连接丢失 | 2001 (CDPDisconnected)，标记 disconnected |

如果把超时误判为断线，会导致：
1. page 被标记为 disconnected，后续所有调用都 fail-fast
2. 操作员看到误导性的 "CDP disconnected" 消息

---

## 2. runCDP — 带重试的 CDP 执行器

```go
func runCDP(ctx context.Context, tasks ...chromedp.Action) error
```

执行流程：

```
chromedp.Run(ctx, tasks...)
    │
    ├── 成功 → return nil
    │
    ├── ctx 超时? → return err (不重试，不标记断线)
    │
    └── transport 断开? → 重试一次
        │
        ├── 成功 → return nil
        ├── ctx 超时 → return err
        └── 再次 transport 断开 → return ErrCDPDisconnected
```

---

## 3. 错误分类函数

### 3.1 isCtxExpiry

判断错误是否为上下文生命周期错误：

```go
func isCtxExpiry(err error) bool
```

匹配条件：
- `context.Canceled`
- `context.DeadlineExceeded`
- 字符串包含 "context canceled"
- 字符串包含 "context deadline exceeded"
- 字符串包含 "net/http: request canceled"

### 3.2 isTransportDisconnect

判断错误是否为底层传输断开：

```go
func isTransportDisconnect(err error) bool
```

匹配条件：
- 字符串包含 "websocket: close"
- 字符串包含 "cdp: no targets"
- 字符串包含 "connection refused"
- 字符串包含 "page load error"

---

## 4. wrapAction — 错误到错误码映射

```go
func wrapAction(err error) error
```

在 `chrome_actions.go` 中定义，所有 action 实现函数的返回错误都经过此函数包装：

| 输入 | 输出 | HTTP Handler 映射 |
|------|------|-------------------|
| nil | nil | — |
| ctx 超时 | `ErrActionFailed: <原始错误>` | 2002 (page 仍可用) |
| transport 断开 | `ErrCDPDisconnected: <原始错误>` | 2001 (标记 disconnected) |
| 其它 | `ErrActionFailed: <原始错误>` | 2002 |

---

## 5. Handler 层错误处理

### ControlPageHandler

```go
switch {
case errors.Is(err, ErrInvalidParam):    → 1001
case errors.Is(err, ErrCDPDisconnected): → 2001 + 标记 entry.State = disconnected
case errors.Is(err, ErrActionFailed):    → 2002
default:                                 → 2002
}
```

### LookPageHandler

```go
switch {
case errors.Is(err, ErrInvalidParam):    → 1001
case errors.Is(err, ErrCDPDisconnected): → 2001 + 标记 entry.State = disconnected
default:                                 → 2002
}
```

---

## 6. 自动恢复路径

当 page 被标记为 `disconnected` 后，有以下恢复路径：

1. **Agent 调用 CloseChromePage** → 关闭旧 page → **NewChromePage** → 创建新 page
2. **Janitor 僵尸扫描** → `e.Ctx.Err() != nil` → 自动清理 → Agent 可重新创建

注意：GoWebDebugTool **不**自动重连已断线的 page。这是有意设计：
- 重连意味着新的 Chrome context，旧的登录态/Cookie/Storage 会丢失
- 让 Agent 决定是否重建 page 更安全

---

## 7. 超时保护层级

```
┌─────────────────────────────────────────────┐
│ Handler 层超时                               │
│ actionCtx = context.WithTimeout(e.Ctx,       │
│     page_timeout_seconds * 1s)               │
│ 默认 60s                                     │
├─────────────────────────────────────────────┤
│ 硬超时 (防 chromedp.Run 不响应 ctx cancel)   │
│ hardKill = AfterFunc(page_timeout_seconds*2) │
│ → entry.Cancel()                             │
│ 默认 120s                                    │
├─────────────────────────────────────────────┤
│ Janitor 寿命回收                             │
│ chrome_max_lifetime_seconds                  │
│ 默认 14400s (4h)                             │
└─────────────────────────────────────────────┘
```

---

## 8. 测试覆盖

`reconnect_test.go` 覆盖以下场景：
- 正常执行 → nil
- ctx 超时 → 不重试，返回 ctx 错误
- transport 断开 → 重试一次，成功则 nil
- transport 断开 → 重试一次，仍断开 → ErrCDPDisconnected
- 混合场景：第一次 transport 断开，重试后 ctx 超时
