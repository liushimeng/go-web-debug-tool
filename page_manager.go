package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/fetch"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
)

// ── 共享浏览器分配器注册表（Chrome 进程复用）──────────────────────────────
//
// 问题背景：chromedp v0.15 中，对"原始 allocator 上下文"（NewExecAllocator
// 的返回值，Browser==nil）调用 NewContext 时，每次 Run 都会 Allocate 一个
// 全新的 Chrome 进程——即"一个页面一个 Chrome 进程"。Chrome 的
// ProcessSingleton 机制禁止同一 UserDataDir（profile）下同时运行两个进程：
// 当第二个 NewChromePage 在首个 Chrome 存活期到达时（并发或连续建页），
// 二次启动 Chrome 会因 "SingletonLock: File exists" 直接失败，对外表现为
// CDP 2001 且报错信息晦涩难懂。
//
// 修复方案：按 allocKey（exec:<UserDataDir> / remote:<RemoteDebugURL>）维护
// 进程内共享注册表，每个注册表条目持有一个"锚点页面上下文"（anchorCtx：
// 对原始 allocator NewContext 后 Run 一次，真正拉起 Chrome 并持有 Browser）。
// 所有页面都通过 chromedp.NewContext(anchorCtx) 创建——父上下文 Browser
// 已非 nil，chromedp 会在同一 Chrome 上开新 tab，不再二次启动进程。并发建页
// 由注册表互斥锁串行化（Chrome 首次启动在锁内完成）。
//
// 生命周期：最后一个引用该 allocator 的 page entry 关闭时，cleanupEntry 会
// 调用共享的 teardown 函数（同一 func value，hasAllocSibling 因此能正确识别
// 兄弟页面）：取消原始 allocator 上下文杀掉 Chrome 并等待进程退出
// （ExecAllocator 的 cancelWait 会 a.wg.Wait()），再从注册表移除条目；
// 下一次建页重新拉起。不同实例（不同 UserDataDir）天然隔离。
var (
	allocRegMu sync.Mutex
	allocReg   = map[string]*sharedAllocEntry{}
)

// anchorInternalURL 是共享浏览器"锚点 tab"的内部专用 URL 标记。
// SyncWithBrowser 采纳新 tab 时跳过该 URL，使内部锚点对页面清单不可见。
const anchorInternalURL = "about:blank#gwdt-anchor"

// sharedAllocEntry 是注册表中的一个共享浏览器分配器。
type sharedAllocEntry struct {
	rawAllocCtx context.Context // NewExecAllocator 原始 allocator 上下文
	anchorCtx   context.Context // 锚点页面上下文：持有 Browser，所有页面复用它开新 tab
	cancel      context.CancelFunc
	// cancel 是"包装后的共享 teardown 函数"（同一 func value 存于注册表并返回
	// 给所有页面），这样 cleanupEntry 的 hasAllocSibling 能用 funcPtr 相等判断
	// 兄弟页面，也能在杀掉 Chrome 后同步清理注册表。
}

// allocKey 计算共享分配器的注册表 key。
func allocKey(opts CreatePageOpts) string {
	if opts.UseRemote {
		return "remote:" + opts.RemoteDebugURL
	}
	return "exec:" + opts.UserDataDir
}

// getOrCreateSharedAlloc 返回共享锚点上下文。created=true 表示本次调用新建了
// 分配器（含首次拉起 Chrome）；否则复用既有条目。create 为惰性工厂：
// NewExecAllocator 本身不启动 Chrome，真正启动由本函数在锁内通过
// chromedp.Run(anchorCtx) 完成，保证并发调用看不到半初始化的锚点。
func getOrCreateSharedAlloc(key string, create func() (context.Context, context.CancelFunc, error)) (anchorCtx context.Context, cancel context.CancelFunc, created bool, err error) {
	allocRegMu.Lock()
	defer allocRegMu.Unlock()

	if e, ok := allocReg[key]; ok &&
		e.rawAllocCtx != nil && e.rawAllocCtx.Err() == nil &&
		e.anchorCtx != nil && e.anchorCtx.Err() == nil {
		return e.anchorCtx, e.cancel, false, nil
	}

	rawAllocCtx, rawCancel, err := create()
	if err != nil {
		return nil, nil, false, err
	}
	// 锚点页面上下文：持有 Browser（Run 后 Chrome 真正启动）。所有页面以此为父。
	anchorCtx, anchorCancel := chromedp.NewContext(rawAllocCtx)
	if err := chromedp.Run(anchorCtx); err != nil {
		anchorCancel()
		rawCancel()
		return nil, nil, false, fmt.Errorf("start shared chrome: %w", err)
	}
	// 把锚点 tab 标记为内部页（best-effort）：导航到内部专用 URL。该 tab 用于
	// 持有 Browser 句柄、供所有页面继承开新 tab，不对外暴露——SyncWithBrowser
	// 采纳新 tab 时会跳过该 URL，避免内部页污染 ListChromePages 与 max_pages。
	// 注意：不要尝试 CloseTarget 关闭锚点 tab——它是浏览器里唯一的 tab，关掉
	// 会让 headless Chrome 直接退出（后续 newTarget 报 "no browser is open"）。
	// 页面 tab 的可见性改由 defaultCreateCtx 里的 ensurePageVisible 处理
	// （headless 下后创建的 tab 是 hidden，不产合成帧，截图会挂住）。
	_ = chromedp.Run(anchorCtx, chromedp.Navigate(anchorInternalURL))
	// 包装 teardown：取消原始 allocator 上下文（杀 Chrome 并等待进程退出，
	// chromedp 的 cancelWait 内部 a.wg.Wait()），随后移除注册表条目。
	// wrapped 存于注册表并返回给所有页面，funcPtr 比较基于 wrapped 自身。
	var wrapped func()
	wrapped = func() {
		rawCancel()
		dropSharedAlloc(key, wrapped)
	}
	allocReg[key] = &sharedAllocEntry{rawAllocCtx: rawAllocCtx, anchorCtx: anchorCtx, cancel: wrapped}
	return anchorCtx, wrapped, true, nil
}

// dropSharedAlloc 幂等移除注册表条目。cancel 非 nil 时仅当函数值一致才移除，
// 防止误删复用期间新注册的条目。
func dropSharedAlloc(key string, cancel context.CancelFunc) {
	allocRegMu.Lock()
	defer allocRegMu.Unlock()
	if e, ok := allocReg[key]; ok {
		if cancel == nil || funcPtr(e.cancel) == funcPtr(cancel) {
			delete(allocReg, key)
		}
	}
}

// antiDetectWebdriverScript is injected into every new document via
// Page.addScriptToEvaluateOnNewDocument. It hides the WebDriver fingerprint
// (`navigator.webdriver`) and the related blink feature flag — even if a
// later flag toggle somehow re-enables them. Keep this minimal: it runs in
// every frame and we do not want surprises.
const antiDetectWebdriverScript = `Object.defineProperty(navigator, 'webdriver', {get: () => false, configurable: true});`

// antiDetectNavigatorScript 补充 navigator 属性的伪装，使浏览器指纹更接近真实用户。
// 包括 languages、plugins 长度、platform 等。
const antiDetectNavigatorScript = `
Object.defineProperty(navigator, 'languages', {get: () => ['zh-CN', 'zh', 'en'], configurable: true});
Object.defineProperty(navigator, 'plugins', {get: () => {
  const arr = [
    {name: 'Chrome PDF Plugin', filename: 'internal-pdf-viewer', description: 'Portable Document Format'},
    {name: 'Chrome PDF Viewer', filename: 'mhjfbmdgcfjbbpaeojkfohaompmmhcnb', description: ''},
    {name: 'Native Client', filename: 'internal-nacl-plugin', description: ''}
  ];
  arr.refresh = () => {};
  return arr;
}, configurable: true});
`

// antiDetectFingerprintScript 注入 Canvas/WebGL 指纹噪点，使每次生成的指纹都有微小差异。
// Canvas: 在 getImageData 返回时对随机像素点添加 ±1 的噪点。
// WebGL: 对 getParameter 的 UNMASKED_RENDERER/VENDOR 结果追加不可见字符。
const antiDetectFingerprintScript = `
(function() {
  // Canvas 指纹噪点
  const origGetImageData = CanvasRenderingContext2D.prototype.getImageData;
  CanvasRenderingContext2D.prototype.getImageData = function(...args) {
    const imageData = origGetImageData.apply(this, args);
    const data = imageData.data;
    // 对最多 5 个随机像素位置添加 ±1 噪点
    const numNoise = Math.min(5, Math.floor(data.length / 4));
    for (let i = 0; i < numNoise; i++) {
      const idx = Math.floor(Math.random() * (data.length / 4)) * 4;
      data[idx] = Math.max(0, Math.min(255, data[idx] + (Math.random() > 0.5 ? 1 : -1)));
    }
    return imageData;
  };

  // WebGL 指纹噪点
  if (typeof WebGLRenderingContext !== 'undefined') {
    const origGetParameter = WebGLRenderingContext.prototype.getParameter;
    WebGLRenderingContext.prototype.getParameter = function(param) {
      // UNMASKED_VENDOR_WEBGL = 0x9245, UNMASKED_RENDERER_WEBGL = 0x9246
      if (param === 37445 || param === 37446) {
        const val = origGetParameter.call(this, param);
        if (typeof val === 'string') {
          return val + '​'; // 追加零宽空格
        }
      }
      return origGetParameter.call(this, param);
    };
  }
})();
`

// antiDetectChromeRuntimeScript 伪装 window.chrome.runtime，模拟真实 Chrome 环境。
const antiDetectChromeRuntimeScript = `
(function() {
  if (!window.chrome) window.chrome = {};
  if (!window.chrome.runtime) {
    window.chrome.runtime = {
      sendMessage: function() {},
      connect: function() { return { onDisconnect: { addListener: function() {} }, postMessage: function() {}, onMessage: { addListener: function() {} } }; },
      onConnect: { addListener: function() {} },
      onMessage: { addListener: function() {} }
    };
  }
})();
`

// wsHookScript 注入到每一个新文档(对所有页面常驻,与反检测 shim 同级),通过包装
// window.WebSocket 在 window.__gwdt_ws 上维护一份 WebSocket 注册表,供
// /LookChromePageInfo info=page_meta 读取(ws_state 字段)。浏览器本身没有
// 全局 WebSocket 注册表,这是目前最轻量的观察手段。
//
// 每个条目: {url, protocol, ready_state, ready_state_name, created_at, updated_at}
//   - ready_state: 原生 0-3 (CONNECTING/OPEN/CLOSING/CLOSED)
//   - updated_at: 最近一次 open/close/error 事件时间 (RFC3339-ish)
//
// 条数封顶 20,超出后丢弃最旧条目,避免长会话页面内存膨胀。
// 幂等守卫: 重复注入(SPA 内 add_script 补装)不会二次包装。
const wsHookScript = `(function(){
  try {
    if (window.__gwdt_ws_hooked) return;
    window.__gwdt_ws_hooked = true;
    if (typeof window.WebSocket !== 'function') { window.__gwdt_ws = []; return; }
    if (!Array.isArray(window.__gwdt_ws)) window.__gwdt_ws = [];
    var list = window.__gwdt_ws;
    var MAX = 20;
    var NAMES = ['CONNECTING','OPEN','CLOSING','CLOSED'];
    var Orig = window.WebSocket;
    var Wrapped = function(url, protocols){
      var ws = protocols === undefined ? new Orig(url) : new Orig(url, protocols);
      var rec = {
        url: String(url),
        protocol: (typeof protocols === 'string') ? protocols : '',
        ready_state: 0,
        ready_state_name: 'CONNECTING',
        created_at: new Date().toISOString(),
        updated_at: null
      };
      list.push(rec);
      if (list.length > MAX) list.splice(0, list.length - MAX);
      var bump = function(){
        try {
          rec.ready_state = ws.readyState;
          rec.ready_state_name = NAMES[ws.readyState] || String(ws.readyState);
          rec.updated_at = new Date().toISOString();
          if (!rec.protocol && ws.protocol) rec.protocol = ws.protocol;
        } catch (e) {}
      };
      ['open','close','error'].forEach(function(ev){ ws.addEventListener(ev, bump); });
      return ws;
    };
    Wrapped.prototype = Orig.prototype;
    Wrapped.CONNECTING = Orig.CONNECTING;
    Wrapped.OPEN = Orig.OPEN;
    Wrapped.CLOSING = Orig.CLOSING;
    Wrapped.CLOSED = Orig.CLOSED;
    try { Object.defineProperty(Wrapped, 'name', {value: 'WebSocket'}); } catch (e) {}
    window.WebSocket = Wrapped;
  } catch (e) {}
})();`

// antiDetectMediaDevicesScript 模拟媒体设备列表，避免被检测为无设备环境。
const antiDetectMediaDevicesScript = `
(function() {
  if (navigator.mediaDevices) {
    const origEnumerate = navigator.mediaDevices.enumerateDevices.bind(navigator.mediaDevices);
    navigator.mediaDevices.enumerateDevices = function() {
      return origEnumerate().then(devices => {
        if (devices.length === 0) {
          // 返回模拟设备列表
          return [
            { deviceId: 'abc123', kind: 'videoinput', label: 'Camera', groupId: 'group1' },
            { deviceId: 'def456', kind: 'audioinput', label: 'Microphone', groupId: 'group2' },
            { deviceId: 'ghi789', kind: 'audiooutput', label: 'Speakers', groupId: 'group3' }
          ];
        }
        return devices;
      });
    };
  }
})();
`

// PageState enumerates the lifecycle of a registered tab.
type PageState string

const (
	PageStateActive       PageState = "active"
	PageStateDisconnected PageState = "disconnected"
	PageStateClosed       PageState = "closed"
)

// closeReason 记录页面被关闭的原因，用于日志区分和问题排查。
type closeReason string

const (
	// closeReasonAPI: 通过 POST /CloseChromePage 接口主动关闭。
	closeReasonAPI closeReason = "api"
	// closeReasonCloseTab: 通过 ControlChromePage 的 close_tab action 关闭。
	closeReasonCloseTab closeReason = "close_tab"
	// closeReasonTargetDestroyed: CDP target.TargetDestroyed 事件触发
	//（用户手动关闭标签页 / JS 调用 window.close() / 页面崩溃）。
	closeReasonTargetDestroyed closeReason = "target_destroyed"
	// closeReasonIdle: janitor 因超过 chrome_idle_timeout_seconds 而强制清理。
	closeReasonIdle closeReason = "idle_timeout"
	// closeReasonLifetime: janitor 因超过 chrome_max_lifetime_seconds 而强制清理。
	closeReasonLifetime closeReason = "max_lifetime"
	// closeReasonNavigateFailed: 新建页面时导航超时 / 网络错误 / 页面加载失败。
	closeReasonNavigateFailed closeReason = "navigate_failed"
)

// ConsoleEvent captures a runtime.consoleAPICalled payload.
type ConsoleEvent struct {
	Timestamp time.Time `json:"timestamp"`
	Type      string    `json:"type"`
	Text      string    `json:"text"`
}

// NetworkEvent captures a request lifecycle entry.
type NetworkEvent struct {
	Timestamp  time.Time `json:"timestamp"`
	RequestID  string    `json:"request_id"`
	Phase      string    `json:"phase"` // request | response
	URL        string    `json:"url"`
	Method     string    `json:"method,omitempty"`
	Status     int64     `json:"status,omitempty"`
	StatusText string    `json:"status_text,omitempty"`
	MimeType   string    `json:"mime_type,omitempty"`
	// FrameURL 非空表示事件来自跨站 iframe（OOPIF）探针，值是该 iframe 的地址；
	// 为空表示来自主框架 / 同进程框架。
	FrameURL string `json:"frame_url,omitempty"`
}

// ringBuf is a thin generic ring buffer for Console/Network events.
type ringBuf[T any] struct {
	buf  []T
	head int // next write index
	size int
	cap  int
}

func newRing[T any](cap int) *ringBuf[T] {
	return &ringBuf[T]{buf: make([]T, cap), cap: cap}
}

func (r *ringBuf[T]) push(v T) {
	r.buf[r.head] = v
	r.head = (r.head + 1) % r.cap
	if r.size < r.cap {
		r.size++
	}
}

func (r *ringBuf[T]) snapshot() []T {
	out := make([]T, r.size)
	start := r.head - r.size
	if start < 0 {
		start += r.cap
	}
	for i := 0; i < r.size; i++ {
		out[i] = r.buf[(start+i)%r.cap]
	}
	return out
}

// PageEntry is a registered tab.
type PageEntry struct {
	ID     string
	Ctx    context.Context
	Cancel context.CancelFunc
	// AllocCancel closes the browser-level allocator context. Called only when
	// this is the last live entry sharing the allocator (see allocRefCount);
	// detaching a single entry from a shared Chrome must NOT close the
	// browser.
	AllocCancel context.CancelFunc
	TargetID    target.ID // CDP target id for this page; "" for stub/test contexts
	CreatedAt   time.Time
	// LastUsedAt is refreshed on every HTTP entry point (NewChromePage,
	// ControlChromePage, LookChromePageInfo). Used by the janitor to detect
	// idle entries that exceed chrome_idle_timeout_seconds.
	LastUsedAt time.Time
	LastURL    string
	Title      string
	State      PageState

	// LoadTimeout 为 true 表示：主文档已提交、页面可用，但页面的 load 事件
	// 在 page_timeout 内没有等到（通常是某个第三方资源连接挂起）。
	// 调用方据此判断是否需要额外等待资源再取 DOM。
	LoadTimeout bool

	mu      sync.Mutex
	console *ringBuf[ConsoleEvent]
	network *ringBuf[NetworkEvent]

	// lastConsolePush / lastNetworkPush 记录最近一次 console/network 事件
	// 入队的 UTC 时间,用于 LookChromePageInfo 返回采集健康度字段
	// network 日志在停止增长后,
	// 而页面实际仍在正常发起请求,证据链断裂)。
	// 判断策略: 距上次入队超过 collectionStaleThreshold(默认 60s) 即视为
	// 采集停滞(healthy=false),提示 caller 改用 UI 断言 + 服务端日志 +
	// 页内 fetch 探针。
	lastConsolePush time.Time
	lastNetworkPush time.Time

	// actionMu serializes action execution on this entry. It guards the
	// (ctx, params, state) triple against concurrent requests on the same
	// page_id — chromedp is not safe for interleaved Run()s on a single
	// browser context. While held, the caller is free to swap entry-local
	// state (Ctx, etc.) without racing.
	actionMu sync.Mutex

	// blockResources 资源拦截映射：key 为 CDP 资源类型字符串 (如 "Image",
	// "Stylesheet")，true 表示该类型请求应被 FailRequest。nil 表示不拦截。
	blockResources map[string]bool

	// jitterCancel 取消鼠标抖动 goroutine 的上下文。nil 表示未启用。
	jitterCancel context.CancelFunc

	// reqMethods：request 阶段的 HTTP 方法（键 -> 方法），供 response 事件回填 Method。
	// 见 chrome_network_events.go。
	reqMethods map[string]string

	// frameProbes：本页面跨站 iframe（OOPIF）采集探针的登记表（targetID -> 探针槽）；
	// frameProbeTotal 是页面生命周期内累计创建的探针数。见 chrome_frame_probe.go。
	frameProbes     map[target.ID]*frameProbeSlot
	frameProbeTotal int

	// dialogs 记录本页面最近的 JS 对话框（alert/confirm/prompt/beforeunload），
	// 由 attachListeners 里的 Page.javascriptDialogOpening 填充（见 chrome_dialogs.go）。
	dialogs []DialogEvent
}

func (e *PageEntry) pageState() PageState {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.State
}

func (e *PageEntry) setPageState(state PageState) {
	e.mu.Lock()
	e.State = state
	e.mu.Unlock()
}

// CreateCtxFunc is the (injectable) function that spins up a chromedp ctx for
// a fresh page. Real builds wire this to NewExecAllocator / NewRemoteAllocator;
// tests can inject a fake that returns a dummy context.
//
// The returned pageCancel must detach the page-level chromedp context (closing
// the tab session). allocCancel, when non-nil, must close the browser-level
// allocator (NewExecAllocator path) — for NewRemoteAllocator it is harmless
// but a no-op against the remote Chrome. cleanupEntry invokes allocCancel only
// when the last entry sharing this allocator is being torn down.
type CreateCtxFunc func(parent context.Context, opts CreatePageOpts) (ctx context.Context, pageCancel context.CancelFunc, allocCancel context.CancelFunc, err error)

// NewPageParams holds all parameters for creating a new page.
// Using a struct instead of separate arguments makes it easier to extend
// without breaking the signature each time a new option is added.
type NewPageParams struct {
	URL            string
	Headless       bool
	WaitUntil      string
	UserAgent      string   // per-request UA override; empty = use config default
	BlockResources []string // per-request resource types to block; nil = use config default
	HumanLike      bool     // enable human-like behavior simulation including mouse jitter
}

// CreatePageOpts feeds CreateCtxFunc.
type CreatePageOpts struct {
	URL      string
	Headless bool
	// NoSandbox 传递 Config.ChromeNoSandbox，控制是否给 Chrome 加 --no-sandbox。
	// 沙箱受限环境（macOS 非 GUI 会话 / 容器 / CI）必须为 true，否则 Chrome
	// 沙箱初始化失败会使其 DevTools 输出无法经 stdout pipe 到达 chromedp，
	// 表现为建页稳定 20s 超时（2001 context canceled）。
	NoSandbox      bool
	UserDataDir    string
	RemoteDebugURL string
	UseRemote      bool
	WaitUntil      string
	PageTimeout    time.Duration
	Width          int
	Height         int
	// AntiDetect propagates Config.AntiDetect. When true the freshly-spawned
	// Chrome receives --disable-blink-features=AutomationControlled +
	// --enable-automation=false and the navigator.webdriver shim. When false
	// the original chromedp default flags stay in effect.
	AntiDetect bool
	// UserAgent overrides the browser's User-Agent string via CDP
	// emulation.SetUserAgentOverride when non-empty.
	UserAgent string
	// LaunchUserAgent 是配置项 default_user_agent（不含请求级 user_agent 覆盖）。非空时
	// 作为 Chrome 启动参数 --user-agent，进程内所有框架（含跨站 iframe）统一生效。
	// 见 chrome_user_agent.go。
	LaunchUserAgent string
	// BlockResources lists resource types to intercept and fail (e.g.
	// "Image", "Stylesheet", "Font"). Empty slice means no blocking.
	BlockResources []string
	// HumanLike enables human-like behavior simulation.
	HumanLike bool
}

// PageManager keeps the live registry of chromedp contexts.
type PageManager struct {
	mu       sync.RWMutex
	entries  map[string]*PageEntry
	maxPages int
	logger   *Logger
	cfg      *Config

	// createCtx is the (injectable) factory; defaults to realCreateCtx().
	createCtx CreateCtxFunc

	// parent context cancelled at shutdown.
	rootCtx    context.Context
	rootCancel context.CancelFunc

	// janitorStop, when closed, signals runJanitor to exit. Lazily created
	// on first call to startJanitor; nil before that.
	janitorStop chan struct{}
	janitorDone chan struct{}
}

// NewPageManager builds a PageManager with the production createCtx factory.
func NewPageManager(cfg *Config, logger *Logger) *PageManager {
	rootCtx, rootCancel := context.WithCancel(context.Background())
	return &PageManager{
		entries:    map[string]*PageEntry{},
		maxPages:   cfg.MaxPages,
		logger:     logger,
		cfg:        cfg,
		createCtx:  defaultCreateCtx,
		rootCtx:    rootCtx,
		rootCancel: rootCancel,
	}
}

// StartJanitor 启动后台 janitor goroutine，周期性扫描闲置 / 寿命到期 / 僵尸
// entry 并清理。重复调用幂等：第二次开始会复用已存在的 channel 跳过重启。
func (pm *PageManager) StartJanitor() {
	pm.mu.Lock()
	if pm.janitorStop != nil {
		pm.mu.Unlock()
		return
	}
	pm.janitorStop = make(chan struct{})
	pm.janitorDone = make(chan struct{})
	stopCh := pm.janitorStop
	doneCh := pm.janitorDone
	pm.mu.Unlock()

	go pm.runJanitor(stopCh, doneCh)
}

// runJanitor 周期扫描 entries，按三类规则触发回收：
//  1. 闲置：time.Since(e.LastUsedAt) > ChromeIdleTimeoutSeconds
//  2. 寿命：time.Since(e.CreatedAt) > ChromeMaxLifetimeSeconds
//  3. 僵尸：e.Ctx.Err() != nil（CDP 连接断开 / Chrome 进程已死）
//
// 任一类规则 <= 0 视为禁用。整体 ChromeZombieScanIntervalSeconds <= 0 时
// 立即退出（外部已禁用 janitor）。
func (pm *PageManager) runJanitor(stop <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	interval := time.Duration(pm.cfg.ChromeZombieScanIntervalSeconds) * time.Second
	if interval <= 0 {
		if pm.logger != nil {
			pm.logger.Infof("janitor disabled (chrome_zombie_scan_interval_seconds=%d)", pm.cfg.ChromeZombieScanIntervalSeconds)
		}
		return
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			pm.janitorScan()
		}
	}
}

// janitorScan 执行一次 janitor 扫描：把命中的 entry 转交给 handlePageClosed
// 做统一清理。该函数对单 entry 状态做快照评估，不持有 pm.mu 长时间，避免
// 阻塞 HTTP 调用。
func (pm *PageManager) janitorScan() {
	idleTimeout := time.Duration(pm.cfg.ChromeIdleTimeoutSeconds) * time.Second
	lifetime := time.Duration(pm.cfg.ChromeMaxLifetimeSeconds) * time.Second
	now := time.Now()

	pm.mu.RLock()
	type cand struct {
		entry  *PageEntry
		reason closeReason
	}
	var cands []cand
	for _, e := range pm.entries {
		// 僵尸：CDP ctx 已经死了。
		if e.Ctx != nil && e.Ctx.Err() != nil {
			cands = append(cands, cand{e, closeReasonTargetDestroyed})
			continue
		}
		// 寿命：单 Chrome 进程最长存活。
		if lifetime > 0 && now.Sub(e.CreatedAt) > lifetime {
			cands = append(cands, cand{e, closeReasonLifetime})
			continue
		}
		// 闲置：HTTP 调用入口刷新 LastUsedAt。
		if idleTimeout > 0 && !e.LastUsedAt.IsZero() && now.Sub(e.LastUsedAt) > idleTimeout {
			// 正在录制的页面不是闲置页：录制可能长时间没有任何动作（录一段静态演示）
			if recorders.active(e.ID) != nil {
				continue
			}
			cands = append(cands, cand{e, closeReasonIdle})
		}
	}
	pm.mu.RUnlock()

	for _, c := range cands {
		if pm.logger != nil {
			switch c.reason {
			case closeReasonIdle:
				pm.logger.Infof("janitor idle: closing page %s (idle_for=%s, url=%s)",
					c.entry.ID, now.Sub(c.entry.LastUsedAt).Round(time.Second), c.entry.LastURL)
			case closeReasonLifetime:
				pm.logger.Infof("janitor lifetime: closing page %s (age=%s, url=%s)",
					c.entry.ID, now.Sub(c.entry.CreatedAt).Round(time.Second), c.entry.LastURL)
			case closeReasonTargetDestroyed:
				pm.logger.Infof("janitor zombie: closing page %s (ctx_err=%v, url=%s)",
					c.entry.ID, c.entry.Ctx.Err(), c.entry.LastURL)
			}
		}
		pm.handlePageClosed(c.entry, c.reason)
	}
}

// SetCreateCtx replaces the factory (used by tests).
func (pm *PageManager) SetCreateCtx(fn CreateCtxFunc) {
	pm.createCtx = fn
}

// genID produces a "p_xxxxxxxx" identifier.
func genID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return "p_" + hex.EncodeToString(b[:])
}

// buildBlockResourceMap 将用户提供的资源类型列表转换为 CDP 协议期望的格式（PascalCase）
// 并构建一个 map 用于快速查找
func buildBlockResourceMap(resources []string) map[string]bool {
	if len(resources) == 0 {
		return nil
	}
	m := make(map[string]bool, len(resources))
	// CDP 协议中 ResourceType 的标准格式映射
	resourceTypeMap := map[string]string{
		"document":       "Document",
		"stylesheet":     "Stylesheet",
		"image":          "Image",
		"media":          "Media",
		"font":           "Font",
		"script":         "Script",
		"texttrack":      "TextTrack",
		"xhr":            "XHR",
		"fetch":          "Fetch",
		"eventsource":    "EventSource",
		"websocket":      "WebSocket",
		"manifest":       "Manifest",
		"other":          "Other",
		"ping":           "Ping",
		"csp":            "CSPViolationReport",
		"preflight":      "Preflight",
		"signedexchange": "SignedExchange",
	}
	for _, r := range resources {
		r = strings.ToLower(strings.TrimSpace(r))
		if cdpType, ok := resourceTypeMap[r]; ok {
			m[cdpType] = true
		}
	}
	return m
}

// New mints a page, navigates it and returns its (id,title,final_url).
func (pm *PageManager) New(params NewPageParams) (string, string, string, error) {
	pm.mu.Lock()
	if len(pm.entries) >= pm.maxPages {
		pm.mu.Unlock()
		return "", "", "", ErrMaxPages
	}
	pm.mu.Unlock()

	// 确定 UserAgent：优先使用请求参数，其次使用全局配置
	userAgent := params.UserAgent
	if userAgent == "" {
		userAgent = pm.cfg.DefaultUserAgent
	}

	// 确定 BlockResources：优先使用请求参数，其次使用全局配置
	blockResources := params.BlockResources
	if blockResources == nil {
		blockResources = pm.cfg.BlockResources
	}

	opts := CreatePageOpts{
		URL:             params.URL,
		Headless:        params.Headless || pm.cfg.ChromeHeadless,
		NoSandbox:       pm.cfg.ChromeNoSandbox,
		UserDataDir:     pm.cfg.ChromeUserDataDir,
		RemoteDebugURL:  pm.cfg.RemoteDebugURL,
		UseRemote:       pm.cfg.AutoConnect && pm.cfg.RemoteDebugURL != "",
		WaitUntil:       params.WaitUntil,
		PageTimeout:     time.Duration(pm.cfg.PageTimeoutSeconds) * time.Second,
		Width:           pm.cfg.ChromeWidth,
		Height:          pm.cfg.ChromeHeight,
		AntiDetect:      pm.cfg.AntiDetect,
		UserAgent:       userAgent,
		LaunchUserAgent: pm.cfg.DefaultUserAgent,
		BlockResources:  blockResources,
		HumanLike:       params.HumanLike || pm.cfg.HumanLike,
	}

	ctx, cancel, allocCancel, err := pm.createCtx(pm.rootCtx, opts)
	if err != nil {
		return "", "", "", fmt.Errorf("%w: %v", ErrCDPDisconnected, err)
	}

	id := genID()
	blockResMap := buildBlockResourceMap(opts.BlockResources)
	if pm.logger != nil && len(blockResMap) > 0 {
		pm.logger.Infof("built blockResources map for page %s: %v", id, blockResMap)
	}
	now := time.Now().UTC()
	entry := &PageEntry{
		ID:             id,
		Ctx:            ctx,
		Cancel:         cancel,
		AllocCancel:    allocCancel,
		CreatedAt:      now,
		LastUsedAt:     now,
		LastURL:        params.URL,
		State:          PageStateActive,
		console:        newRing[ConsoleEvent](500),
		network:        newRing[NetworkEvent](500),
		blockResources: blockResMap,
	}

	pm.attachListeners(entry)

	// 资源拦截：在设置监听器后启用 Fetch 域
	if len(opts.BlockResources) > 0 {
		if pm.logger != nil {
			pm.logger.Infof("enabling resource blocking for page %s: %v", id, opts.BlockResources)
		}
		err := chromedp.Run(ctx, chromedp.ActionFunc(func(ctx context.Context) error {
			// 启用 Fetch 域拦截所有请求（不指定 patterns 表示拦截所有）
			return fetch.Enable().Do(ctx)
		}))
		if err != nil && pm.logger != nil {
			pm.logger.Errorf("failed to enable fetch domain for page %s: %v", id, err)
		}
	}

	// Resolve the chromedp target id (used later to enumerate sibling tabs).
	if tgt := chromedp.FromContext(ctx); tgt != nil && tgt.Target != nil {
		entry.TargetID = tgt.Target.TargetID
	}

	// Navigate and extract title/final url. If createCtx was a stub (no real
	// browser) the chromedp.Run below will likely fail — surface that as a
	// soft error: we still register the entry so tests can exercise Get/Close.
	title := ""
	finalURL := params.URL
	if params.URL != "" {
		// 容错导航：load 事件超时但主文档已提交时，按「可用」处理并置
		// LoadTimeout，避免第三方资源挂起就把已经打开的页面丢掉。
		loadTimeout, err := pm.navigateResilient(ctx, id, params.URL, opts.PageTimeout, &title, &finalURL)
		entry.LoadTimeout = loadTimeout
		if err != nil {
			// Best-effort: still register, but tag state.
			entry.setPageState(PageStateDisconnected)
			if pm.logger != nil {
				pm.logger.Warnf("page %s navigate failed: %v", id, err)
			}
		}
	}
	entry.Title = title
	entry.LastURL = finalURL

	// 启动人类行为模拟
	if opts.HumanLike {
		jitterCtx, jitterCancel := context.WithCancel(ctx)
		entry.jitterCancel = jitterCancel
		go entry.runMouseJitter(jitterCtx)
		if pm.logger != nil {
			pm.logger.Debugf("page %s started mouse jitter", id)
		}
	}

	pm.mu.Lock()
	pm.entries[id] = entry
	pm.mu.Unlock()

	if entry.pageState() == PageStateDisconnected {
		// 失败页面不能继续占用 max_pages 配额；立即幂等清理，避免调用方
		// 还要额外调用 /CloseChromePage，也避免断开页残留在 List 中。
		pm.handlePageClosed(entry, closeReasonNavigateFailed)
		// Surface a navigate failure as ErrCDPDisconnected so callers can map.
		return id, title, finalURL, fmt.Errorf("%w: navigation failed", ErrCDPDisconnected)
	}
	return id, title, finalURL, nil
}

// Get returns an entry by id or ErrPageNotFound.
func (pm *PageManager) Get(id string) (*PageEntry, error) {
	pm.mu.RLock()
	defer pm.mu.RUnlock()
	e, ok := pm.entries[id]
	if !ok {
		return nil, ErrPageNotFound
	}
	return e, nil
}

// Close cancels & removes a page from the registry (API-triggered).
func (pm *PageManager) Close(id string) error {
	pm.mu.Lock()
	e, ok := pm.entries[id]
	if !ok {
		pm.mu.Unlock()
		return ErrPageNotFound
	}
	delete(pm.entries, id)
	pm.mu.Unlock()

	pm.cleanupEntry(e, closeReasonAPI)
	return nil
}

// cleanupEntry 释放 PageEntry 持有的所有资源（context、jitter goroutine 等）。
// 调用方负责并发安全（已从 pm.entries 移除或持有写锁）。
//
// Browser-level AllocCancel 的触发采用引用计数语义：
//   - 把 entry 从 pm.entries 中删除后，扫描剩余 entry，看是否还有别的
//     entry 持有同一个 AllocCancel 函数指针（即共享同一个 Chrome 实例）。
//   - 还有：只调 e.Cancel()（关闭 page-level session），让 Chrome 继续存活。
//   - 没有：调 e.Cancel() + e.AllocCancel()（真正杀掉本地 Chrome）。
//
// allocCancelByIdentity 通过函数指针地址做等价比较，避免引入 alloc id 字段。
func (pm *PageManager) cleanupEntry(e *PageEntry, reason closeReason) {
	// 停止鼠标抖动 goroutine（如果启用）
	if e.jitterCancel != nil {
		e.jitterCancel()
	}

	// 正在录制的页面：先收尾，已录素材照常产出，不能随页面一起丢掉
	recorders.onPageClosed(e)

	// 停掉跨站 iframe 探针（必须在取消页面上下文之前，原因见 chrome_frame_probe.go）
	e.cancelFrameProbes()

	// 取消 page-level CDP context，释放 chromedp 资源
	if e.Cancel != nil {
		e.Cancel()
	}
	e.setPageState(PageStateClosed)

	if pm.logger != nil {
		pm.logger.Infof("page %s closed (reason=%s, url=%s)", e.ID, reason, e.LastURL)
	}

	// 是否还有其它活跃 entry 共享同一 AllocCancel？引用计数 0 才真正关 Chrome。
	shouldCloseAlloc := e.AllocCancel != nil && !hasAllocSibling(pm, e)

	if !shouldCloseAlloc {
		return
	}

	// 最后一个引用此 allocator 的 entry —— 真正关闭 browser-level allocator。
	if e.AllocCancel != nil {
		e.AllocCancel()
	}

	// 如果使用了自定义 UserDataDir，清理可能的残留锁文件
	if pm.cfg != nil && pm.cfg.ChromeUserDataDir != "" {
		time.Sleep(500 * time.Millisecond)
		singletonLock := filepath.Join(pm.cfg.ChromeUserDataDir, "SingletonLock")
		if _, err := os.Stat(singletonLock); err == nil {
			_ = os.Remove(singletonLock)
		}
	}
}

// hasAllocSibling 报告是否有其它活跃 entry 共享与 e 同一 AllocCancel 函数。
// 通过 reflect.ValueOf(...).Pointer() 取函数地址做等价比较。返回 true 表示
// "还有别的 entry 在用这个 Chrome"，cleanupEntry 应只关 page-level。
func hasAllocSibling(pm *PageManager, e *PageEntry) bool {
	if e.AllocCancel == nil {
		return false
	}
	target := funcPtr(e.AllocCancel)
	if target == 0 {
		return false
	}
	pm.mu.RLock()
	defer pm.mu.RUnlock()
	for _, other := range pm.entries {
		if other == e || other.ID == e.ID {
			continue
		}
		if other.AllocCancel == nil {
			continue
		}
		if funcPtr(other.AllocCancel) == target {
			return true
		}
	}
	return false
}

// funcPtr 通过 reflect 取函数指针地址（Go 1.18+ runtime.FuncForPC 替代路径）。
// 注意：相同源码位置的 cancel 函数可能由编译器内联后共享同一个 func value
// 指针；这里关心的是"是否同一个 allocator 实例"。本地 Exec 路径已改为
// 共享 allocator（同一注册表条目返回同一个 wrapped 闭包），故所有共享该
// Chrome 的 entry 的 AllocCancel 函数值相等；远程路径每次新建独立闭包，
// 地址不会撞。
func funcPtr(f any) uintptr {
	defer func() { recover() }()
	v := reflect.ValueOf(f)
	if v.Kind() != reflect.Func {
		return 0
	}
	return v.Pointer()
}

// handlePageClosed 安全地从注册表中移除 entry 并释放资源。
// 对同一个 entry 多次调用是安全的（幂等）：第二次调用时 entry 已不在 map 中，直接返回。
func (pm *PageManager) handlePageClosed(e *PageEntry, reason closeReason) {
	pm.mu.Lock()
	if _, ok := pm.entries[e.ID]; !ok {
		// 已被其他路径清理，幂等返回
		pm.mu.Unlock()
		return
	}
	delete(pm.entries, e.ID)
	pm.mu.Unlock()

	pm.cleanupEntry(e, reason)
}

// PageInfo is the summary used by ListChromePages.
type PageInfo struct {
	PageID    string `json:"page_id"`
	URL       string `json:"url"`
	Title     string `json:"title"`
	CreatedAt string `json:"created_at"`
	State     string `json:"state,omitempty"`
}

// List returns a snapshot of registered pages.
// 在返回前检查每个 entry 的 context 是否仍然存活；若已失效则自动清理，
// 作为 CDP 事件监听之外的防御层，防止极端情况下事件丢失导致的僵尸 entry。
func (pm *PageManager) List() []PageInfo {
	pm.mu.RLock()

	// 先收集需要清理的 entry（不修改 map 的同时收集）
	var deadEntries []*PageEntry
	for _, e := range pm.entries {
		if e.Ctx != nil && e.Ctx.Err() != nil {
			deadEntries = append(deadEntries, e)
		}
	}
	pm.mu.RUnlock()

	// 清理已失效的 entry
	for _, e := range deadEntries {
		pm.handlePageClosed(e, closeReasonTargetDestroyed)
	}

	pm.mu.RLock()
	defer pm.mu.RUnlock()
	out := make([]PageInfo, 0, len(pm.entries))
	for _, e := range pm.entries {
		out = append(out, PageInfo{
			PageID:    e.ID,
			URL:       e.LastURL,
			Title:     e.Title,
			CreatedAt: e.CreatedAt.Format(time.RFC3339),
			State:     string(e.pageState()),
		})
	}
	return out
}

// IDs returns the set of currently-known page_ids (used for spawn diffing).
func (pm *PageManager) IDs() map[string]struct{} {
	pm.mu.RLock()
	defer pm.mu.RUnlock()
	out := make(map[string]struct{}, len(pm.entries))
	for id := range pm.entries {
		out[id] = struct{}{}
	}
	return out
}

// AnyActiveEntry returns any active entry, used as a CDP anchor for
// browser-wide operations like target enumeration. Returns nil if none exist.
func (pm *PageManager) AnyActiveEntry() *PageEntry {
	pm.mu.RLock()
	defer pm.mu.RUnlock()
	for _, e := range pm.entries {
		if e.pageState() == PageStateActive {
			return e
		}
	}
	return nil
}

// Shutdown cancels every page and the root context, with a graceful Chrome
// close attempt followed by a hard kill if the allocator does not exit
// within the deadline. Stops the janitor first so it does not race against
// the teardown.
func (pm *PageManager) Shutdown() {
	// 1. 停止 janitor 后台 goroutine，避免它在我们 Shutdown 期间把 entry
	//    状态当成"zombie"反复触发 cleanupEntry。
	pm.mu.Lock()
	if pm.janitorStop != nil {
		select {
		case <-pm.janitorStop:
			// already closed
		default:
			close(pm.janitorStop)
		}
	}
	pm.mu.Unlock()
	if pm.janitorDone != nil {
		<-pm.janitorDone
	}

	// 2. 拿一份 entries 快照（释放锁后再 cleanupEntry），保留 allocCancel
	//    用于最后一次性 allocCancel 兜底。
	pm.mu.Lock()
	snapshot := make([]*PageEntry, 0, len(pm.entries))
	allocCancels := make(map[uintptr]context.CancelFunc)
	for id, e := range pm.entries {
		snapshot = append(snapshot, e)
		if e.AllocCancel != nil {
			allocCancels[funcPtr(e.AllocCancel)] = e.AllocCancel
		}
		delete(pm.entries, id)
	}
	pm.mu.Unlock()

	// 3. 取消所有 page-level ctx（触发 detach）。先停录制，让已录素材有机会落盘。
	recorders.stopAll(3 * time.Second)

	for _, e := range snapshot {
		if e.jitterCancel != nil {
			e.jitterCancel()
		}
		if e.Cancel != nil {
			e.Cancel()
		}
		e.setPageState(PageStateClosed)
	}

	// 4. graceful: 给 Chrome 5s 让浏览器侧 Browser.CommandClose 走完
	//    （写 cookie/storage/indexeddb）；超时则 rootCancel 强杀。
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	done := make(chan struct{})
	go func() {
		if pm.rootCancel != nil {
			pm.rootCancel()
		}
		// rootCancel 会级联到 allocCtx；下面再保险地 allocCancel 每个唯一 alloc。
		for _, ac := range allocCancels {
			ac()
		}
		close(done)
	}()
	select {
	case <-done:
	case <-timer.C:
		if pm.logger != nil {
			pm.logger.Warnf("graceful shutdown timeout, Chrome may have been SIGKILLed")
		}
		for _, ac := range allocCancels {
			ac()
		}
	}

	// 5. SingletonLock 兜底（仅在配置了 UserDataDir 时）。
	if pm.cfg != nil && pm.cfg.ChromeUserDataDir != "" {
		singletonLock := filepath.Join(pm.cfg.ChromeUserDataDir, "SingletonLock")
		if _, err := os.Stat(singletonLock); err == nil {
			_ = os.Remove(singletonLock)
		}
	}
}

// attachListeners wires chromedp.ListenTarget to record console + network +
// target.Created events for the entry. Safe to call for stub contexts: the
// recover() below absorbs chromedp's "invalid context" panic so unit tests
// using a vanilla context.Context don't crash.
func (pm *PageManager) attachListeners(e *PageEntry) {
	defer func() {
		if r := recover(); r != nil {
			if pm.logger != nil {
				pm.logger.Debugf("attachListeners skipped (non-chromedp ctx): %v", r)
			}
		}
	}()
	chromedp.ListenTarget(e.Ctx, func(ev any) {
		switch v := ev.(type) {
		case *runtime.EventConsoleAPICalled:
			var sb strings.Builder
			for i, arg := range v.Args {
				if i > 0 {
					sb.WriteString(" ")
				}
				if arg.Value != nil {
					sb.Write(arg.Value)
				} else if arg.Description != "" {
					sb.WriteString(arg.Description)
				}
			}
			text := sb.String()
			e.mu.Lock()
			e.console.push(ConsoleEvent{
				Timestamp: time.Now().UTC(),
				Type:      string(v.Type),
				Text:      text,
			})
			e.lastConsolePush = time.Now().UTC()
			e.mu.Unlock()
		case *network.EventRequestWillBeSent:
			e.mu.Lock()
			e.rememberRequestMethod(string(v.RequestID), v.Request.Method)
			e.network.push(NetworkEvent{
				Timestamp: time.Now().UTC(),
				RequestID: string(v.RequestID),
				Phase:     "request",
				URL:       v.Request.URL,
				Method:    v.Request.Method,
			})
			e.lastNetworkPush = time.Now().UTC()
			e.mu.Unlock()
		case *network.EventResponseReceived:
			e.mu.Lock()
			e.pushResponse(string(v.RequestID), v.Response.URL, e.requestMethod(string(v.RequestID)),
				v.Response.Status, v.Response.StatusText, v.Response.MimeType, "")
			e.mu.Unlock()
		case *fetch.EventRequestPaused:
			pm.handleRequestPaused(e, v)
		case *page.EventScreencastFrame:
			// 录屏帧：交给录制管理器（ack 在内部异步发出，绝不阻塞读循环）
			recorders.handleFrame(e, v)
		case *target.EventTargetCreated:
			if pm.logger != nil {
				pm.logger.Debugf("target.Created type=%s url=%s", v.TargetInfo.Type, v.TargetInfo.URL)
			}
		case *page.EventJavascriptDialogOpening:
			// 对话框会阻塞渲染进程主线程：不自动关闭的话，该 tab 上所有后续命令
			// 都会等到超时（实测每条 60s）。见 chrome_dialogs.go。
			pm.handleDialogOpening(e, v)
		case *page.EventJavascriptDialogClosed:
			e.recordDialogClosed()
		case *target.EventAttachedToTarget:
			// 跨站 iframe（OOPIF）有自己的 target 与 session，它发起的请求不会出现在本页的
			// network 事件里；挂一个探针把这些事件采回本页的环形缓冲（chrome_frame_probe.go）。
			pm.onChildTargetAttached(e, v, frameProbeRootDepth)
		case *target.EventTargetDestroyed:
			// 当目标页面被销毁时（用户手动关闭 / JS window.close() / 崩溃），
			// 自动从注册表中移除对应的 PageEntry 并释放资源。
			if e.TargetID != "" && v.TargetID == e.TargetID {
				pm.handlePageClosed(e, closeReasonTargetDestroyed)
			}
			// 页面内任意 target 被销毁都通知一次：iframe 被移除或页面跳转时回收对应探针。
			pm.stopFrameProbe(e, v.TargetID)
		}
	})
}

// handleRequestPaused 处理被 Fetch 域暂停的请求。
//
// §20260910-01 关键约束：本函数运行在 chromedp 连接读循环（ListenTarget 回调）
// 上。Continue/Fail 命令必须**异步**发出——若同步执行（旧实现用
// chromedp.Run(e.Ctx, ...)），命令会等待响应，而响应的分发依赖同一个读循环，
// 回调不返回读循环就无法分发，形成互等死锁：主文档（Document）请求被
// fetch.Enable()（无 patterns = 拦截全部）第一个 pause 后导航永远无法完成，
// NewChromePage 以 2001 + 60s 超时收场。本函数因此只做纯决策与日志，
// 实际派发给 dispatchFetchCommand（独立 goroutine）。
func (pm *PageManager) handleRequestPaused(e *PageEntry, v *fetch.EventRequestPaused) {
	if len(e.blockResources) == 0 {
		return
	}
	resourceType := string(v.ResourceType)
	dispatchFetchCommand(pm, e, e.blockResources[resourceType], v.RequestID, v.Request.URL, resourceType)
}

// dispatchFetchCommand 在独立 goroutine 中发送 ContinueRequest / FailRequest。
// 包级 var 形式便于单测替换（避免依赖真实 CDP 连接，参见
// TestDispatchFetchCommandNonBlocking）。
var dispatchFetchCommand = func(pm *PageManager, e *PageEntry, blocked bool, requestID fetch.RequestID, url, resourceType string) {
	if pm.logger != nil {
		pm.logger.Infof("Fetch paused: url=%s type=%s block=%v", url, resourceType, blocked)
	}
	go func() {
		defer func() {
			if r := recover(); r != nil {
				// 非 chromedp context（单测桩）调用 .Do 可能 panic，兜底避免拖垮进程。
				if pm.logger != nil {
					pm.logger.Warnf("fetch command dispatch panic: %v", r)
				}
			}
		}()
		// chromedp 的 executor（c.Target）只在 chromedp.Run 执行 Action 时通过
		// cdp.WithExecutor 绑定，裸页面 context 不带 executor（直接 .Do 会得到
		// "invalid context"）。此处在 goroutine 内自行解析 Session/Target 并绑定。
		c := chromedp.FromContext(e.Ctx)
		if c == nil || c.Target == nil {
			if pm.logger != nil {
				pm.logger.Warnf("fetch dispatch: page %s has no chromedp target, skip paused request %s", e.ID, requestID)
			}
			return
		}
		cctx := cdp.WithExecutor(e.Ctx, c.Target)
		var err error
		var name string
		if blocked {
			name = "FailRequest"
			err = fetch.FailRequest(requestID, network.ErrorReasonBlockedByClient).Do(cctx)
		} else {
			name = "ContinueRequest"
			err = fetch.ContinueRequest(requestID).Do(cctx)
		}
		if pm.logger != nil {
			pm.logger.Infof("%s returned: %v", name, err)
		}
		if err == nil && blocked {
			e.mu.Lock()
			e.network.push(NetworkEvent{
				Timestamp: time.Now().UTC(),
				RequestID: string(requestID),
				Phase:     "blocked",
				URL:       url,
				Method:    "",
				MimeType:  resourceType,
			})
			e.lastNetworkPush = time.Now().UTC()
			e.mu.Unlock()
		}
	}()
}

// ConsoleSnapshot returns the buffered console events.
func (e *PageEntry) ConsoleSnapshot() []ConsoleEvent {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.console.snapshot()
}

// NetworkSnapshot returns the buffered network events.
func (e *PageEntry) NetworkSnapshot() []NetworkEvent {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.network.snapshot()
}

// collectionStaleThreshold 是判断 console/network 采集是否停滞的阈值。
// network 日志在停止增长,而页面
// 实际仍在正常发起请求。设置 60s 阈值:距上次入队超过 60s 即视为采集停滞,
// 提示 caller 改用 UI 断言 + 服务端日志 + 页内 fetch 探针。
const collectionStaleThreshold = 60 * time.Second

// ConsoleHealth 返回 console 采集健康度。healthy=true 表示最近 60s 内有新
// 事件入队(或从未入队过但页面刚创建不久);healthy=false 表示采集可能停滞。
func (e *PageEntry) ConsoleHealth() (healthy bool, lastPush time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.lastConsolePush.IsZero() {
		// 从未入队过: 页面刚创建时视为健康(可能确实没有 console 输出)
		return true, e.lastConsolePush
	}
	return time.Since(e.lastConsolePush) < collectionStaleThreshold, e.lastConsolePush
}

// NetworkHealth 返回 network 采集健康度。healthy=true 表示最近 60s 内有新
// 事件入队;healthy=false 表示采集可能停滞(CDP Network domain 失连等)。
func (e *PageEntry) NetworkHealth() (healthy bool, lastPush time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.lastNetworkPush.IsZero() {
		return true, e.lastNetworkPush
	}
	return time.Since(e.lastNetworkPush) < collectionStaleThreshold, e.lastNetworkPush
}

// defaultCreateCtx is the production factory.
//
// IMPORTANT: When `auto_connect=true` AND `remote_debug_url` is set, this
// uses chromedp.NewRemoteAllocator (attaching to an existing Chrome over its
// DevTools WebSocket URL). Otherwise it uses chromedp.NewExecAllocator which
// spawns a fresh Chrome process locally.
//
// When opts.AntiDetect is true (default for Config.AntiDetect=true) the
// freshly-spawned Chrome receives --disable-blink-features=AutomationControlled
// + --enable-automation=false to disable Chrome's "controlled by automated
// software" banner and the WebDriver flag set by Blink. We also inject
// Page.addScriptToEvaluateOnNewDocument with a defineProperty shim so any
// later nav sees navigator.webdriver === false. Three independent layers
// (startup flag, blink feature, page-level shim) so that a flag regression
// alone won't re-expose the fingerprint.
// isSingletonLockError 判断 Chrome 启动失败是否因 ProcessSingleton 单例锁冲突：
// 同一 UserDataDir（profile）下已有另一个 Chrome 进程持有 SingletonLock 时，
// Chrome 为避免 profile 损坏会直接中止启动，stderr 形如
// "Failed to create .../SingletonLock: File exists" 与
// "Failed to create a ProcessSingleton for your profile directory"。
// 该 stderr 会被 chromedp 打包进 CDP 错误信息（对外表现为 2001）。
// 命中即说明"跨进程共用同一 profile"，应切换独立 profile 重试而非报错。
func isSingletonLockError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "singletonlock") ||
		strings.Contains(msg, "processsingleton") ||
		strings.Contains(msg, "profile directory")
}

func defaultCreateCtx(parent context.Context, opts CreatePageOpts) (context.Context, context.CancelFunc, context.CancelFunc, error) {
	var (
		anchorCtx    context.Context
		allocCancel  context.CancelFunc
		createdAlloc bool
	)

	if opts.UseRemote {
		// Connect to an already-running Chrome that exposes a CDP endpoint.
		// 远程浏览器自身管理多 tab，每次建页建立独立 CDP 连接即可。
		anchorCtx, allocCancel = chromedp.NewRemoteAllocator(parent, opts.RemoteDebugURL)
		createdAlloc = true
	} else {
		execOpts := append(chromedp.DefaultExecAllocatorOptions[:],
			chromedp.Flag("headless", opts.Headless),
			chromedp.Flag("no-sandbox", opts.NoSandbox),
			chromedp.WindowSize(opts.Width, opts.Height),
			// 禁用 Crashpad/Breakpad 崩溃报告：在 macOS 等受限环境下，
			// Crashpad 尝试访问 ~/Library/Application Support/Google/Chrome/
			// 时会因权限不足导致 Chrome 启动失败（CDP 2001）。
			// 这些标志对 Linux 平台无害，故在通用路径中统一添加。
			chromedp.Flag("disable-crashpad", true),
			chromedp.Flag("disable-breakpad", true),
			chromedp.Flag("disable-crash-reporter", true),
		)
		if opts.AntiDetect {
			// Override the chromedp default (--enable-automation=true) and
			// disable the Blink AutomationControlled feature so that
			// navigator.webdriver stays undefined unless we explicitly define it.
			execOpts = append(execOpts,
				chromedp.Flag("enable-automation", false),
				chromedp.Flag("disable-blink-features", "AutomationControlled"),
			)
		}
		// 浏览器级 UA：页面级 Emulation 覆盖管不到跨站 iframe 里的请求，所以配置的
		// default_user_agent 与反检测的默认 UA 都写进启动参数（chrome_user_agent.go）。
		if launchUA := browserLevelUserAgent(opts); launchUA != "" {
			execOpts = append(execOpts, chromedp.Flag("user-agent", launchUA))
		}
		if opts.UserDataDir != "" {
			execOpts = append(execOpts, chromedp.UserDataDir(opts.UserDataDir))
		}
		// 共享锚点：同一 profile 内所有页面复用同一 Chrome 进程（详见文件头
		// 注册表说明），彻底消除并发/连续建页二次启动 Chrome 的 SingletonLock。
		var err error
		anchorCtx, allocCancel, createdAlloc, err = getOrCreateSharedAlloc(allocKey(opts), func() (context.Context, context.CancelFunc, error) {
			allocCtx2, allocCancel2 := chromedp.NewExecAllocator(parent, execOpts...)
			return allocCtx2, allocCancel2, nil
		})
		if err != nil && opts.UserDataDir != "" && isSingletonLockError(err) {
			// 多实例共享同一 conf 的 chrome_user_data_dir 时（各实例独立进程），
			// 另一 GWDT 实例的 Chrome 正持有该 profile 的 SingletonLock，本实例
			// Chrome 为避免 profile 损坏直接中止启动（CDP 2001，错误文本晦涩）。
			// 进程内共享注册表只隔离"同一进程"，跨进程必须靠不同 UserDataDir。
			// 此处回退到"本进程独立 profile"重试一次（幂等：仍失败则返回原始
			// 错误），落实文件头设计注释"不同实例（不同 UserDataDir）天然隔离"。
			fallbackDir := fmt.Sprintf("%s-gwdt-pid-%d", opts.UserDataDir, os.Getpid())
			opts.UserDataDir = fallbackDir
			execOpts = append(execOpts, chromedp.UserDataDir(fallbackDir))
			anchorCtx, allocCancel, createdAlloc, err = getOrCreateSharedAlloc(allocKey(opts), func() (context.Context, context.CancelFunc, error) {
				allocCtx2, allocCancel2 := chromedp.NewExecAllocator(parent, execOpts...)
				return allocCtx2, allocCancel2, nil
			})
		}
		if err != nil {
			return nil, nil, nil, err
		}
	}

	// 页面上下文：父为锚点（本地 Exec 路径 Browser 已非 nil，chromedp 在同一
	// Chrome 上开新 tab；远程路径独立连接）。
	ctx, cancel := chromedp.NewContext(anchorCtx)
	// pageCancel 关闭 page-level ctx：detaches target 与所有 session，
	// 是"关闭单个 tab"的语义。
	// allocCancel 关闭 browser-level allocator：仅在最后一个引用此 allocator
	// 的 entry 退出时由 cleanupEntry 触发，用于真正杀掉本地 Chrome。
	pageCancel := func() { cancel() }
	// Ensure the allocator is actually started (NewContext is lazy).
	if err := chromedp.Run(ctx); err != nil {
		pageCancel()
		// 仅当本调用新建了 allocator（或远程连接）时才 teardown；
		// 复用路径失败属于页面级问题，不能连累其它页面的共享 Chrome。
		if createdAlloc {
			allocCancel()
		}
		return nil, nil, nil, err
	}
	// Enable runtime+network for the listeners.
	if err := chromedp.Run(ctx,
		runtime.Enable(),
		network.Enable(),
	); err != nil {
		pageCancel()
		if createdAlloc {
			allocCancel()
		}
		return nil, nil, nil, err
	}
	// 新页面 tab 在 headless 下是 hidden（共享锚点 tab 保持 visible），hidden tab
	// 不产合成帧，viewport 截图会挂住几十秒。建页时先 bringToFront 激活它；
	// 截图路径还会再确保一次（ensurePageVisible），多页并存时也不会漏。
	ensurePageVisible(ctx)
	// Page-level shim: runs before any of the page's own scripts on every
	// navigation, so navigator.webdriver === false even on the first paint.
	// Best-effort: a failure here just means the flag/script layers above
	// remain in effect.
	if opts.AntiDetect {
		_ = chromedp.Run(ctx, chromedp.ActionFunc(func(ctx context.Context) error {
			// webdriver 伪装
			if _, err := page.AddScriptToEvaluateOnNewDocument(antiDetectWebdriverScript).Do(ctx); err != nil {
				return err
			}
			// navigator 属性伪装
			if _, err := page.AddScriptToEvaluateOnNewDocument(antiDetectNavigatorScript).Do(ctx); err != nil {
				return err
			}
			// Canvas/WebGL 指纹噪点
			if _, err := page.AddScriptToEvaluateOnNewDocument(antiDetectFingerprintScript).Do(ctx); err != nil {
				return err
			}
			// chrome.runtime 伪装
			if _, err := page.AddScriptToEvaluateOnNewDocument(antiDetectChromeRuntimeScript).Do(ctx); err != nil {
				return err
			}
			// 媒体设备伪装
			if _, err := page.AddScriptToEvaluateOnNewDocument(antiDetectMediaDevicesScript).Do(ctx); err != nil {
				return err
			}
			return nil
		}))
	}

	// WebSocket 观察 hook: 常驻注入(与 anti_detect 无关),在每个新文档创建前
	// 包装 window.WebSocket,把连接登记到 window.__gwdt_ws 供 page_meta 读取。
	// Best-effort: 注入失败仅意味着 ws_state 为空数组。
	_ = chromedp.Run(ctx, chromedp.ActionFunc(func(ctx context.Context) error {
		_, err := page.AddScriptToEvaluateOnNewDocument(wsHookScript).Do(ctx)
		return err
	}))

	// 页面级 UA 覆盖（请求 / 配置的 user_agent；没有任何显式 UA 时给反检测兜底）
	applyPageUserAgentOverride(ctx, opts, nil)

	return ctx, pageCancel, allocCancel, nil
}

// RefreshMeta re-reads the entry's title + url from the live page. Best-effort:
// returns without error and leaves stale values if the CDP call fails.
func (pm *PageManager) RefreshMeta(e *PageEntry) {
	if e == nil || e.pageState() != PageStateActive {
		return
	}
	var title, loc string
	ctx, cancel := context.WithTimeout(e.Ctx, 2*time.Second)
	defer cancel()
	if err := chromedp.Run(ctx,
		chromedp.Title(&title),
		chromedp.Location(&loc),
	); err != nil {
		return
	}
	if title != "" {
		e.Title = title
	}
	if loc != "" {
		e.LastURL = loc
	}
}

// SyncWithBrowser enumerates the live page targets in the browser and registers
// any that are not yet tracked. Returns the list of newly-registered page_ids
// (typically zero or one — popups from a click, window.open, target=_blank).
//
// Only meaningful when at least one entry has a live CDP context. Safe to call
// when registry is empty: it returns nil.
func (pm *PageManager) SyncWithBrowser(anchor *PageEntry) []string {
	if anchor == nil || anchor.Ctx == nil {
		return nil
	}
	// Use the browser-level executor so target.GetTargets enumerates ALL pages.
	// 不能走 chromedp.Run(anchor.Ctx)：那条路径通过锚点 tab 的 session 发命令，
	// 锚点 tab 一旦被关掉（用户手动关 / 崩溃 / 被复用方清理）session 就没了，
	// 整个枚举会静默失败。browser 级 executor 只依赖 Browser 连接。
	browserCtx := chromedp.FromContext(anchor.Ctx)
	if browserCtx == nil || browserCtx.Browser == nil {
		return nil
	}
	parentCtx, parentCancel := context.WithTimeout(anchor.Ctx, 2*time.Second)
	defer parentCancel()

	browserExec := cdp.WithExecutor(parentCtx, browserCtx.Browser)
	infos, err := target.GetTargets().Do(browserExec)
	if err != nil {
		if pm.logger != nil {
			pm.logger.Debugf("SyncWithBrowser GetTargets failed: %v", err)
		}
		return nil
	}

	// Build the set of already-known target ids.
	pm.mu.RLock()
	known := make(map[target.ID]struct{}, len(pm.entries))
	for _, e := range pm.entries {
		if e.TargetID != "" {
			known[e.TargetID] = struct{}{}
		}
	}
	pm.mu.RUnlock()

	var newIDs []string
	for _, info := range infos {
		if info.Type != "page" {
			continue
		}
		// 跳过内部锚点 tab：共享浏览器注册表维护的 about:blank#gwdt-anchor
		// 是内部页，不对外暴露（参见 getOrCreateSharedAlloc）。
		if info.URL == anchorInternalURL {
			continue
		}
		if _, ok := known[info.TargetID]; ok {
			continue
		}
		// Adopt this page — wrap it in a fresh chromedp context tied to the
		// existing browser. Cancelling this ctx detaches from the target but
		// does NOT close the browser.
		pm.mu.Lock()
		if len(pm.entries) >= pm.maxPages {
			pm.mu.Unlock()
			break
		}
		pm.mu.Unlock()

		adoptCtx, adoptCancel := chromedp.NewContext(anchor.Ctx,
			chromedp.WithTargetID(info.TargetID),
		)
		// Lazy-init the target by running an empty action.
		if err := chromedp.Run(adoptCtx); err != nil {
			adoptCancel()
			if pm.logger != nil {
				pm.logger.Debugf("adopt target %s failed: %v", info.TargetID, err)
			}
			continue
		}
		_ = chromedp.Run(adoptCtx,
			runtime.Enable(),
			network.Enable(),
		)

		id := genID()
		entry := &PageEntry{
			ID:        id,
			Ctx:       adoptCtx,
			Cancel:    adoptCancel,
			TargetID:  info.TargetID,
			CreatedAt: time.Now().UTC(),
			LastURL:   info.URL,
			Title:     info.Title,
			State:     PageStateActive,
			console:   newRing[ConsoleEvent](500),
			network:   newRing[NetworkEvent](500),
		}
		pm.attachListeners(entry)
		pm.mu.Lock()
		pm.entries[id] = entry
		pm.mu.Unlock()
		newIDs = append(newIDs, id)
		if pm.logger != nil {
			pm.logger.Infof("adopted spawned tab %s (target=%s url=%s)", id, info.TargetID, info.URL)
		}
	}
	return newIDs
}

// runMouseJitter 在后台 goroutine 中定期发送微小的鼠标移动事件，
// 模拟人类存在的鼠标抖动行为。每 20-40 秒发送一次，移动幅度为 1-3 像素。
// 该函数会阻塞直到 ctx 被取消。
func (e *PageEntry) runMouseJitter(ctx context.Context) {
	// 使用 crypto/rand 生成随机数，避免 math/rand 的重复种子问题。
	randUint := func(max int) int {
		if max <= 0 {
			return 0
		}
		n, err := rand.Int(rand.Reader, big.NewInt(int64(max)))
		if err != nil {
			return 0
		}
		return int(n.Int64())
	}

	// 初始"静止点"
	baseX := float64(randUint(800) + 100)
	baseY := float64(randUint(600) + 100)

	for {
		// 随机间隔 20-40 秒
		interval := time.Duration(20+randUint(20)) * time.Second
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
			// 尝试获取 actionMu，如果失败说明有动作在执行，跳过本次抖动
			if !e.actionMu.TryLock() {
				continue
			}

			// 在静止点附近随机偏移 1-3 像素
			ox := float64(randUint(3)+1) * float64(randUint(2)*2-1) // ±(1..3)
			oy := float64(randUint(3)+1) * float64(randUint(2)*2-1)
			newX := baseX + ox
			newY := baseY + oy
			baseX = newX // 更新静止点为当前位置（模拟鼠标"停驻"）
			baseY = newY

			_ = chromedp.Run(ctx,
				chromedp.ActionFunc(func(ctx context.Context) error {
					return input.DispatchMouseEvent(input.MouseMoved, newX, newY).Do(ctx)
				}),
			)

			e.actionMu.Unlock()
		}
	}
}
