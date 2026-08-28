# ARCHITECTURE.md — GoWebDebugTool 架构概览

> 本文档描述 GoWebDebugTool 的整体架构、模块分层、请求流转与核心设计决策。

---

## 1. 系统定位

GoWebDebugTool 是一个 **本地 HTTP 服务**，通过 Chrome DevTools Protocol (CDP) 远程驱动
真实 Chrome 浏览器，对外暴露 5 个 RESTful 接口，供 LLM Agent 完成页面浏览、调试与自动化采集。

```
┌─────────────┐     HTTP/JSON      ┌──────────────────┐     CDP/WebSocket     ┌─────────┐
│  LLM Agent  │ ────────────────── │  GoWebDebugTool  │ ──────────────────── │  Chrome  │
│ (Claude等)  │  5 个 RESTful 接口 │  (Go HTTP Server) │  chromedp + cdproto  │ Browser  │
└─────────────┘                    └──────────────────┘                       └─────────┘
```

---

## 2. 模块分层

```
┌───────────────────────────────────────────────────────┐
│                   HTTP Handler 层                       │
│  handler_new_page / handler_control_page / ...          │
│  职责: JSON 解析 → 参数校验 → 调用 PageManager          │
├───────────────────────────────────────────────────────┤
│              Action / Inspect 分派层                    │
│  chrome_actions.go  → DispatchAction / DispatchActionWithCtx
│  chrome_inspect.go  → DispatchInspect                   │
│  职责: action/info 名路由 → 参数提取 → CDP 操作        │
├───────────────────────────────────────────────────────┤
│                  页面管理层 (核心)                      │
│  page_manager.go → PageManager + PageEntry              │
│  职责: 页面注册/注销、CDP context 生命周期、            │
│        事件监听、Janitor 清理、反检测注入               │
├───────────────────────────────────────────────────────┤
│                  基础设施层                             │
│  config.go    → 配置加载/校验/回写                     │
│  logger.go    → 分级日志                               │
│  pid_manager.go → PID 文件 + 进程管理                  │
│  errors.go    → 错误码常量                             │
│  reconnect.go → CDP 断线重连策略                       │
│  chrome_proc_*.go → 平台特定的进程管理                 │
├───────────────────────────────────────────────────────┤
│              chromedp / cdproto (外部依赖)              │
│  CDP 客户端库，与 Chrome 的 DevTools Protocol 通信     │
└───────────────────────────────────────────────────────┘
```

---

## 3. 请求流转 (以 ControlChromePage 为例)

```
Agent 发送 POST /ControlChromePage
  │
  ▼
[中间件链: CORS → Auth → Log → Recover]
  │
  ▼
ControlPageHandler()
  ├── decodeJSON()           // 解析 {page_id, action, params}
  ├── pm.Get(page_id)        // 查找 PageEntry
  ├── 检查 PageState         // disconnected → 返回 2001
  ├── 刷新 LastUsedAt        // 防止 Janitor 回收
  ├── DispatchActionWithCtx() // action 分派
  │     ├── e.actionMu.Lock()  // 同一 page 串行化
  │     ├── 替换 e.Ctx 为超时 ctx
  │     ├── switch action { ... }  // 路由到具体实现
  │     └── e.actionMu.Unlock()
  ├── SyncWithBrowser()      // 检测新 Tab
  ├── RefreshMeta()          // 刷新 title/url
  └── WriteOK()              // 统一信封返回
```

---

## 4. 统一信封格式

所有接口返回统一的 JSON 信封：

```json
{
  "code": 0,
  "message": "ok",
  "data": { ... }
}
```

- `code = 0` 表示成功
- `code > 0` 表示错误，`message` 包含人类可读描述
- HTTP 状态码始终为 200（业务错误通过 code 区分）

详见 [`errors.go`](../errors.go) 中的错误码定义。

---

## 5. 五个 HTTP 接口

| 接口 | 方法 | 职责 | Handler 文件 |
|------|------|------|-------------|
| `/NewChromePage` | POST | 创建新页面，导航到指定 URL | `handler_new_page.go` |
| `/ControlChromePage` | POST | 执行 30+ 种页面操作 (click/input/eval_js/...) | `handler_control_page.go` |
| `/LookChromePageInfo` | POST | 查询 14 种页面信息 (console/network/dom/...) | `handler_look_page.go` |
| `/CloseChromePage` | POST | 关闭并释放页面资源 | `handler_close_page.go` |
| `/ListChromePages` | POST | 列出所有活跃页面 | `handler_list_pages.go` |

---

## 6. 并发模型

### 6.1 PageManager 读写锁

- `pm.mu sync.RWMutex` 保护 `entries map[string]*PageEntry`
- `Get()` / `List()` / `IDs()` 用 RLock
- `New()` / `Close()` / `handlePageClosed()` 用 Lock

### 6.2 PageEntry actionMu

- `entry.actionMu sync.Mutex` 保证同一 page_id 上的 action **串行执行**
- chromedp 在同一 browser context 上并发 `Run()` 不安全
- handler 入口获取锁 → 执行 action → 释放锁

### 6.3 环形缓冲

- `ringBuf[T]` 泛型环形缓冲，容量 500
- console 和 network 事件各自独立缓冲
- `push()` 和 `snapshot()` 通过 `entry.mu` 保护

### 6.4 Janitor 后台清理

- 独立 goroutine，每 30 秒扫描一次
- 三类回收规则：闲置 (5min) / 寿命 (4h) / 僵尸 (ctx.Err != nil)
- 通过 `janitorStop` channel 控制生命周期

---

## 7. Chrome 生命周期

详见 [`CHROME_LIFECYCLE.md`](./CHROME_LIFECYCLE.md)。

关键路径：
1. `New()` → `defaultCreateCtx()` → chromedp.NewExecAllocator → chromedp.NewContext → Navigate
2. `attachListeners()` → 注册 console/network/target/fetch 事件监听
3. Janitor 按闲置/寿命/僵尸规则回收
4. `Close()` → `cleanupEntry()` → 取消 page ctx → 引用计数归零时取消 alloc ctx → 清理 SingletonLock

---

## 8. 反检测机制

详见 [`ANTI_DETECT.md`](./ANTI_DETECT.md)。

核心思路：三层独立防护
1. **启动标志层**: `--enable-automation=false` + `--disable-blink-features=AutomationControlled`
2. **页面注入层**: `Page.addScriptToEvaluateOnNewDocument` 在每个文档创建前注入
3. **指纹伪装层**: Canvas/WebGL 噪点 + navigator 属性 + chrome.runtime + mediaDevices

---

## 9. 错误处理策略

### 9.1 错误分类

| 场景 | 错误码 | 后续行为 |
|------|--------|----------|
| CDP transport 断开 | 2001 | 重试一次，仍失败标记 disconnected |
| action 执行超时 | 2002 | 不标记 disconnected，page 仍可用 |
| 页面崩溃 | 2003 | 自动从注册表移除 |
| page_id 不存在 | 2000 | 提示重新 ListChromePages |
| JSON 解析失败 | 1000 | 返回原始错误信息 |
| 参数缺失/无效 | 1001 | 返回具体哪个参数有问题 |
| 未授权 | 1002 | auth_token 不匹配 |

### 9.2 错误路径规则

- 所有 handler 错误走 `WriteErr(w, code, msg)` → 统一信封
- 禁止直接 `http.Error()` → 会破坏信封格式
- `wrapAction()` 区分 ctx 超时 (2002) 和 transport 断开 (2001)

---

## 10. 配置体系

配置文件：`GoWebDebugTool.conf` (JSON 格式)

| 配置项 | 默认值 | 说明 |
|--------|--------|------|
| `listen_host` | `"localhost"` | 监听地址 |
| `listen_port` | `28999` | 监听端口 |
| `auth_token` | `""` | 认证令牌 (空=无认证) |
| `allow_origins` | `["*"]` | CORS 白名单 |
| `chrome_headless` | `false` | 无头模式 |
| `anti_detect` | `true` | 反检测 |
| `max_pages` | `32` | 最大页面数 |
| `page_timeout_seconds` | `60` | action 超时 |
| `chrome_idle_timeout_seconds` | `300` | 闲置回收 (5min) |
| `chrome_max_lifetime_seconds` | `14400` | 最大寿命 (4h) |
| `chrome_zombie_scan_interval_seconds` | `30` | Janitor 扫描周期 |
| `human_like` | `false` | 人类行为模拟 |
| `block_resources` | `[]` | 全局资源拦截 |
| `default_user_agent` | `""` | 全局 UA |
| `kill_stale_chrome_on_startup` | `true` | 启动时清理残留 Chrome |

---

## 11. 安全设计

1. **auth_token**: 通过 `Authorization: Bearer <token>` 或 `X-Auth-Token` 头传递
2. **CORS**: 默认允许所有来源，生产必须改白名单
3. **eval_js 风险**: 等同于在被调试页面执行任意 JS，必须启用 auth_token
4. **upload_file**: 只接受绝对路径，由 chromedp 接管文件选择器
5. **remote_debug_url**: 注意不要暴露到公网
