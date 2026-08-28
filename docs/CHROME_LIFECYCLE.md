# CHROME_LIFECYCLE.md — Chrome 页面生命周期管理

> 本文档详细描述 PageManager 如何管理 Chrome 页面的完整生命周期，包括创建、
> 事件监听、资源回收与优雅停机。

---

## 1. 生命周期状态机

```
                    New()                    操作完成/导航成功
  [不存在] ──────────────→ [active] ←──────────────────────┐
                              │                              │
                              │ CDP 断线 / 导航失败          │
                              ▼                              │
                        [disconnected] ──→ 重连成功 ──→ [active]
                              │
                              │ Close() / Janitor
                              ▼
                          [closed] ──→ 从 entries 移除 → [不存在]
```

状态常量 (在 `page_manager.go` 中定义)：
- `PageStateActive` — 正常可用
- `PageStateDisconnected` — CDP 连接断开，后续调用返回 2001
- `PageStateClosed` — 已关闭，资源已释放

---

## 2. 页面创建流程 (`New()`)

```
NewPageParams
    │
    ▼
1. 检查 max_pages 限制
    │
    ▼
2. 合并参数 (UserAgent/BlockResources: 请求 > 全局配置)
    │
    ▼
3. defaultCreateCtx(rootCtx, opts)
    ├── AutoConnect? → NewRemoteAllocator (接入已有 Chrome)
    │   否则        → NewExecAllocator (本地启动 Chrome)
    │                 ├── --enable-automation=false
    │                 ├── --disable-blink-features=AutomationControlled
    │                 └── WindowSize(width, height)
    │
    ├── chromedp.NewContext(allocCtx)    ← 懒启动
    ├── chromedp.Run(ctx)               ← 触发真正启动
    ├── runtime.Enable() + network.Enable()
    ├── AntiDetect?
    │   ├── page.AddScript: navigator.webdriver = false
    │   ├── page.AddScript: navigator.languages/plugins
    │   ├── page.AddScript: Canvas/WebGL 指纹噪点
    │   ├── page.AddScript: chrome.runtime 伪装
    │   └── page.AddScript: mediaDevices 伪装
    └── page.AddScript: wsHookScript (WebSocket 观察)
    │
    ▼
4. 创建 PageEntry (ID/ctx/console 环形缓冲/network 环形缓冲)
    │
    ▼
5. attachListeners(entry)
    ├── runtime.EventConsoleAPICalled → console.push()
    ├── network.EventRequestWillBeSent → network.push()
    ├── network.EventResponseReceived → network.push()
    ├── fetch.EventRequestPaused → 资源拦截逻辑
    ├── target.EventTargetCreated → 日志
    └── target.EventTargetDestroyed → handlePageClosed()
    │
    ▼
6. 启用资源拦截 (如果 blockResources 非空)
    └── fetch.Enable()
    │
    ▼
7. chromedp.Navigate(url) + Title + Location
    │
    ▼
8. 启动鼠标抖动 (如果 human_like=true)
    └── go entry.runMouseJitter(ctx)
    │
    ▼
9. 注册到 pm.entries[id] = entry
```

---

## 3. AllocCancel 引用计数

`cleanupEntry()` 释放 entry 资源时采用**引用计数语义**：

- 通过 `reflect.ValueOf(AllocCancel).Pointer()` 取函数指针地址
- 扫描剩余 entries，是否还有别的 entry 持有同一个 AllocCancel
  - **有**: 只调 `e.Cancel()` (关闭 page-level session)
  - **没有**: 调 `e.Cancel()` + `e.AllocCancel()` (杀掉 Chrome 进程)

这确保多页共享同一 Chrome 实例时，关闭单个页面不会杀掉整个浏览器。

---

## 4. Janitor 后台清理

### 4.1 三类回收规则

| 规则 | 配置项 | 默认值 | 判定条件 |
|------|--------|--------|----------|
| 闲置 | `chrome_idle_timeout_seconds` | 300s | `time.Since(LastUsedAt) > 300s` |
| 寿命 | `chrome_max_lifetime_seconds` | 14400s | `time.Since(CreatedAt) > 14400s` |
| 僵尸 | (自动) | — | `e.Ctx.Err() != nil` |

### 4.2 扫描流程

```
runJanitor() [每 30s 一次]
    │
    ▼
janitorScan()
    ├── RLock: 快照所有 entries，按规则分类
    ├── RUnlock: 释放锁，不阻塞 HTTP 请求
    └── 逐个 handlePageClosed(entry, reason)
```

### 4.3 LastUsedAt 刷新

以下入口会刷新 `entry.LastUsedAt`：
- `POST /NewChromePage` (创建时)
- `POST /ControlChromePage` (每次调用)
- `POST /LookChromePageInfo` (每次调用)
- `action=heartbeat` (保活专用)

---

## 5. 事件监听 (`attachListeners`)

### 5.1 Console 事件

```go
runtime.EventConsoleAPICalled → ConsoleEvent{
    Timestamp: time.Now().UTC(),
    Type:      string(v.Type),       // log/warn/error/info/...
    Text:      args 拼接,
}
```

### 5.2 Network 事件

```go
network.EventRequestWillBeSent → NetworkEvent{Phase: "request", URL, Method}
network.EventResponseReceived  → NetworkEvent{Phase: "response", URL, Status, MimeType}
```

### 5.3 资源拦截 (fetch.EventRequestPaused)

当 `blockResources` 非空时：
- 匹配的资源类型 → `fetch.FailRequest(requestID, BlockedByClient)` + 记录 blocked 事件
- 不匹配 → `fetch.ContinueRequest(requestID)`

### 5.4 目标销毁 (target.EventTargetDestroyed)

- 当被监控的 `TargetID` 被销毁时（用户手动关闭 / JS window.close / 崩溃）
- 自动触发 `handlePageClosed(e, closeReasonTargetDestroyed)`

---

## 6. SyncWithBrowser — 收编新 Tab

当 action 操作可能产生新 Tab（target=_blank, window.open, 弹窗）时：

```
ControlPageHandler:
    before = pm.IDs()
    result = DispatchAction(...)
    pm.SyncWithBrowser(entry)  // 枚举浏览器所有 target，收编未知的
    after = pm.IDs()
    spawned = after - before   // 新增的 page_id
```

SyncWithBrowser 实现：
1. 通过 `target.GetTargets()` 枚举浏览器所有 target
2. 过滤出 `type=page` 且不在已知集合中的 target
3. 为每个新 target 创建 `chromedp.NewContext(anchor.Ctx, WithTargetID(...))`
4. 注册到 entries 并 attachListeners

---

## 7. 优雅停机 (`Shutdown()`)

```
Shutdown()
    │
    ▼
1. 停止 Janitor (close janitorStop → 等待 janitorDone)
    │
    ▼
2. 快照所有 entries，收集唯一 allocCancel
    │
    ▼
3. 取消所有 page-level ctx (jitterCancel + Cancel)
    │
    ▼
4. 等待 rootCancel + allocCancel (最多 5s)
    │
    ▼
5. 清理 SingletonLock (如果配置了 UserDataDir)
```

---

## 8. 启动时 Chrome 孤儿清理

`startupChromeCleanup()` 在进程启动时运行：

1. 枚举当前进程 + 父进程 + 祖父进程的子孙进程树
2. 识别其中的 Chrome 进程（通过 /proc/<pid>/comm 判断）
3. SIGTERM → 等待 5s → SIGKILL

目的：上一次进程被 SIGKILL 时跳过了 cleanup，Chrome 可能残留为孤儿。
