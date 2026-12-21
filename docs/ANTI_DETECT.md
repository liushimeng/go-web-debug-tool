# ANTI_DETECT.md — 反检测机制详解

> 本文档描述 GoWebDebugTool 的多层反检测 (Anti-Detect) 机制，帮助 Chrome 自动化
> 绕过常见的 bot 检测系统 (WAF、reCAPTCHA、Cloudflare 等)。

---

## 1. 设计目标

- 使被驱动的 Chrome 浏览器对目标网站**看起来像真人操作**
- 覆盖所有主流检测向量：WebDriver 标志、navigator 属性、Canvas/WebGL 指纹、浏览器 API
- 三层独立防护，任何一层失败不影响其它层

---

## 2. 防护层次总览

```
┌──────────────────────────────────────────────────┐
│  Layer 1: 启动标志层 (Chrome Launch Flags)         │
│  --enable-automation=false                        │
│  --disable-blink-features=AutomationControlled    │
├──────────────────────────────────────────────────┤
│  Layer 2: 页面注入层 (Page.addScript...)           │
│  每个新文档创建前自动执行的 JS shim                │
│  ├── navigator.webdriver = false                  │
│  ├── navigator.languages / plugins 伪装           │
│  ├── Canvas/WebGL 指纹噪点                        │
│  ├── chrome.runtime 伪装                          │
│  └── mediaDevices 伪装                            │
├──────────────────────────────────────────────────┤
│  Layer 3: 行为模拟层 (Human-Like Behavior)         │
│  ├── 后台鼠标抖动 (20-40s 间隔, ±1-3px)          │
│  ├── Bezier 曲线鼠标移动 (human_click)            │
│  └── 随机延迟逐字输入 (human_input)               │
└──────────────────────────────────────────────────┘
```

---

## 3. Layer 1: 启动标志层

在 `defaultCreateCtx()` 中，当 `AntiDetect=true` (默认) 时追加 Chrome 启动参数：

```go
chromedp.Flag("enable-automation", false),
chromedp.Flag("disable-blink-features", "AutomationControlled"),
```

效果：
- 移除 Chrome 顶部的 "Chrome is being controlled by automated software" 横幅
- 禁用 Blink 引擎的 `AutomationControlled` feature，阻止 `navigator.webdriver` 被自动设为 true

### 3.1 启动参数 `--user-agent`（2026-12-21）

headless 下 Chrome 的 UA 带 `HeadlessChrome`。页面级的 `Emulation.setUserAgentOverride` 只作用于主框架，
跨站 iframe（OOPIF）里的脚本和它发起的 XHR / fetch 仍然是 `HeadlessChrome`，按 UA 拦截的 WAF 会直接挡掉
（实测体彩网 `webapi.sporttery.cn` 回 567，页面显示「暂无数据」）。`defaultCreateCtx()` 因此在
`anti_detect=true` 且 headless 时追加：

```go
chromedp.Flag("user-agent", <不含 Headless 的 Chrome UA>)   // chrome_user_agent.go
```

UA 用本机 Chrome 的真实主版本号（`chrome --version`）拼接，取不到版本号时不加该参数。配置了
`default_user_agent` 时改用配置值。实现见 `chrome_user_agent.go`。

---

## 4. Layer 2: 页面注入层

通过 `Page.addScriptToEvaluateOnNewDocument` 在每个新文档创建前注入以下脚本：

### 4.1 navigator.webdriver 伪装

```javascript
Object.defineProperty(navigator, 'webdriver', {get: () => false, configurable: true});
```

确保所有页面（包括 SPA 路由跳转后的新文档）都看不到 `navigator.webdriver = true`。

### 4.2 navigator 属性伪装

```javascript
// 语言列表
Object.defineProperty(navigator, 'languages', {get: () => ['zh-CN', 'zh', 'en']});

// 插件列表 (模拟真实 Chrome 的 3 个内置插件)
Object.defineProperty(navigator, 'plugins', {get: () => [
  {name: 'Chrome PDF Plugin', ...},
  {name: 'Chrome PDF Viewer', ...},
  {name: 'Native Client', ...}
]});
```

目的：许多检测系统检查 `navigator.languages` 是否为空或 `navigator.plugins.length === 0`。

### 4.3 Canvas 指纹噪点

```javascript
CanvasRenderingContext2D.prototype.getImageData = function(...args) {
  const imageData = origGetImageData.apply(this, args);
  // 对最多 5 个随机像素添加 ±1 噪点
  ...
};
```

每次加载页面时噪点不同，使 Canvas 指纹不固定，避免被追踪。

### 4.4 WebGL 指纹噪点

```javascript
WebGLRenderingContext.prototype.getParameter = function(param) {
  if (param === 37445 || param === 37446) {
    return val + '​'; // 追加零宽空格
  }
  ...
};
```

对 `UNMASKED_VENDOR_WEBGL` 和 `UNMASKED_RENDERER_WEBGL` 返回值追加不可见字符。

### 4.5 chrome.runtime 伪装

```javascript
window.chrome.runtime = {
  sendMessage: function() {},
  connect: function() { return { onDisconnect: {...}, postMessage: ... }; },
  ...
};
```

模拟真实 Chrome 扩展环境的 `chrome.runtime` API。

### 4.6 mediaDevices 伪装

```javascript
navigator.mediaDevices.enumerateDevices = function() {
  // 无真实设备时返回模拟设备列表
  return [{kind: 'videoinput'}, {kind: 'audioinput'}, {kind: 'audiooutput'}];
};
```

---

## 5. Layer 3: 行为模拟层

### 5.1 后台鼠标抖动 (`runMouseJitter`)

- 每 20-40 秒在页面内发送微小鼠标移动事件
- 移动幅度 1-3 像素，围绕"静止点"随机偏移
- 使用 `crypto/rand` 生成随机数
- action 执行期间 (`actionMu` 锁竞争) 自动跳过

### 5.2 human_click (Bezier 曲线鼠标移动)

- 随机起点 (200-600, 200-500)
- 三次 Bezier 曲线路径 (12 个控制点)
- 每个控制点 10-30ms 随机延迟
- 点击前 50-150ms 随机暂停
- 按下→释放之间 30-80ms 延迟

### 5.3 human_input (人类打字模拟)

- 每字符 50-200ms 随机延迟
- 每 5-10 字符一次词边界暂停 (200-500ms)
- 使用 CDP `input.DispatchKeyEvent` 逐字输入

---

## 6. WebSocket 观察 Hook (`wsHookScript`)

**不是反检测机制**，而是用于观察页面 WebSocket 连接状态的辅助 hook：

- 包装 `window.WebSocket` 构造函数
- 在 `window.__gwdt_ws` 数组中登记每个连接
- 记录 url/protocol/readyState/时间戳
- 最多 20 条，超出丢弃最旧
- 供 `info=page_meta` 的 `ws_state` 字段读取

---

## 7. 配置

| 配置项 | 默认值 | 说明 |
|--------|--------|------|
| `anti_detect` | `true` | 启用 Layer 1 + Layer 2（headless 时含 3.1 的默认 UA） |
| `human_like` | `false` | 启用 Layer 3 后台鼠标抖动 |
| `default_user_agent` | `""` | 全局默认 UA，写入启动参数 `--user-agent`，对跨站 iframe 同样生效 |

请求级覆盖：
- `POST /NewChromePage` 的 `human_like: true` 可逐页启用鼠标抖动

---

## 8. 限制

- 反检测不保证 100% 绕过所有检测系统，某些高级指纹 (AudioContext、字体枚举) 尚未覆盖
- Canvas 噪点强度 (±1/5 像素) 有意设得很小，避免影响正常渲染
- Chrome 版本更新可能改变默认行为，需要持续维护

---

## 9. 非 CDP 插件模式的不同策略

`chrome_plugin_none_cdp/` 不复用上述 CDP 启动参数、新文档 shim 或鼠标抖动。它运行在用户正常、日常使用的 Chrome 中，通过 MV3 Service Worker 按需注入固定页面操作函数：

- 不开启远程调试端口，不使用 `chrome.debugger`；
- 不声明常驻 `content_scripts`，不写页面全局变量、固定 DOM/CSS 或 web accessible resources；
- 非受管 Tab 不注入、不读取、不列出，也不显示插件标识；
- 受管 Tab 同时获得三重可见标识：Chrome 原生红色 `GoWebDebugTool` 标签组、`GoWebDebugTool | ` 标题前缀和红色 G favicon；这些是**有意保留**的人工识别痕迹，不用于伪装页面内容；
- 固定 DOM 操作默认 `ISOLATED` world；`eval_js` 仅支持 `MAIN` 并受页面 CSP 限制；
- 登录、验证码、短信和人工核验必须等待人工，不绕过站点权限或风控。

这套策略减少的是 CDP 和常驻注入痕迹，**不构成不可检测保证**。标题标识是有意保留的可见变化，站点行为、频率、账号、IP 和指纹仍可能被检测。安装与完整边界见 [`../chrome_plugin_none_cdp/README.md`](../chrome_plugin_none_cdp/README.md)。
