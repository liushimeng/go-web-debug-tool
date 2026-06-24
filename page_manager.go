package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
)

// antiDetectWebdriverScript is injected into every new document via
// Page.addScriptToEvaluateOnNewDocument. It hides the WebDriver fingerprint
// (`navigator.webdriver`) and the related blink feature flag — even if a
// later flag toggle somehow re-enables them. Keep this minimal: it runs in
// every frame and we do not want surprises.
const antiDetectWebdriverScript = `Object.defineProperty(navigator, 'webdriver', {get: () => false, configurable: true});`

// PageState enumerates the lifecycle of a registered tab.
type PageState string

const (
	PageStateActive       PageState = "active"
	PageStateDisconnected PageState = "disconnected"
	PageStateClosed       PageState = "closed"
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
	ID        string
	Ctx       context.Context
	Cancel    context.CancelFunc
	TargetID  target.ID // CDP target id for this page; "" for stub/test contexts
	CreatedAt time.Time
	LastURL   string
	Title     string
	State     PageState

	mu      sync.Mutex
	console *ringBuf[ConsoleEvent]
	network *ringBuf[NetworkEvent]

	// actionMu serializes action execution on this entry. It guards the
	// (ctx, params, state) triple against concurrent requests on the same
	// page_id — chromedp is not safe for interleaved Run()s on a single
	// browser context. While held, the caller is free to swap entry-local
	// state (Ctx, etc.) without racing.
	actionMu sync.Mutex
}

// CreateCtxFunc is the (injectable) function that spins up a chromedp ctx for
// a fresh page. Real builds wire this to NewExecAllocator / NewRemoteAllocator;
// tests can inject a fake that returns a dummy context.
type CreateCtxFunc func(parent context.Context, opts CreatePageOpts) (context.Context, context.CancelFunc, error)

// CreatePageOpts feeds CreateCtxFunc.
type CreatePageOpts struct {
	URL              string
	Headless         bool
	UserDataDir      string
	RemoteDebugURL   string
	UseRemote        bool
	WaitUntil        string
	PageTimeout      time.Duration
	Width            int
	Height           int
	// AntiDetect propagates Config.AntiDetect. When true the freshly-spawned
	// Chrome receives --disable-blink-features=AutomationControlled +
	// --enable-automation=false and the navigator.webdriver shim. When false
	// the original chromedp default flags stay in effect.
	AntiDetect       bool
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

// New mints a page, navigates it and returns its (id,title,final_url).
func (pm *PageManager) New(url string, headless bool, waitUntil string) (string, string, string, error) {
	pm.mu.Lock()
	if len(pm.entries) >= pm.maxPages {
		pm.mu.Unlock()
		return "", "", "", ErrMaxPages
	}
	pm.mu.Unlock()

	opts := CreatePageOpts{
		URL:            url,
		Headless:       headless || pm.cfg.ChromeHeadless,
		UserDataDir:    pm.cfg.ChromeUserDataDir,
		RemoteDebugURL: pm.cfg.RemoteDebugURL,
		UseRemote:      pm.cfg.AutoConnect && pm.cfg.RemoteDebugURL != "",
		WaitUntil:      waitUntil,
		PageTimeout:    time.Duration(pm.cfg.PageTimeoutSeconds) * time.Second,
		Width:          pm.cfg.ChromeWidth,
		Height:         pm.cfg.ChromeHeight,
		AntiDetect:     pm.cfg.AntiDetect,
	}

	ctx, cancel, err := pm.createCtx(pm.rootCtx, opts)
	if err != nil {
		return "", "", "", fmt.Errorf("%w: %v", ErrCDPDisconnected, err)
	}

	id := genID()
	entry := &PageEntry{
		ID:        id,
		Ctx:       ctx,
		Cancel:    cancel,
		CreatedAt: time.Now().UTC(),
		LastURL:   url,
		State:     PageStateActive,
		console:   newRing[ConsoleEvent](500),
		network:   newRing[NetworkEvent](500),
	}

	pm.attachListeners(entry)

	// Resolve the chromedp target id (used later to enumerate sibling tabs).
	if tgt := chromedp.FromContext(ctx); tgt != nil && tgt.Target != nil {
		entry.TargetID = tgt.Target.TargetID
	}

	// Navigate and extract title/final url. If createCtx was a stub (no real
	// browser) the chromedp.Run below will likely fail — surface that as a
	// soft error: we still register the entry so tests can exercise Get/Close.
	title := ""
	finalURL := url
	if url != "" {
		runCtx, cancelRun := context.WithTimeout(ctx, opts.PageTimeout)
		defer cancelRun()
		err := chromedp.Run(runCtx,
			chromedp.Navigate(url),
			chromedp.Title(&title),
			chromedp.Location(&finalURL),
		)
		if err != nil {
			// Best-effort: still register, but tag state.
			entry.State = PageStateDisconnected
			if pm.logger != nil {
				pm.logger.Warnf("page %s navigate failed: %v", id, err)
			}
		}
	}
	entry.Title = title
	entry.LastURL = finalURL

	pm.mu.Lock()
	pm.entries[id] = entry
	pm.mu.Unlock()

	if entry.State == PageStateDisconnected {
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

// Close cancels & removes a page from the registry.
func (pm *PageManager) Close(id string) error {
	pm.mu.Lock()
	e, ok := pm.entries[id]
	if !ok {
		pm.mu.Unlock()
		return ErrPageNotFound
	}
	// 先从注册表移除，避免后续请求访问
	delete(pm.entries, id)
	pm.mu.Unlock()

	if e.Cancel != nil {
		e.Cancel()
	}
	e.State = PageStateClosed

	// 如果使用了自定义 UserDataDir，等待 Chrome 进程退出并清理锁文件
	if pm.cfg != nil && pm.cfg.ChromeUserDataDir != "" {
		// 给 Chrome 一点时间优雅退出
		time.Sleep(500 * time.Millisecond)
		// 清理可能的残留锁文件
		singletonLock := filepath.Join(pm.cfg.ChromeUserDataDir, "SingletonLock")
		if _, err := os.Stat(singletonLock); err == nil {
			_ = os.Remove(singletonLock)
		}
	}

	return nil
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
func (pm *PageManager) List() []PageInfo {
	pm.mu.RLock()
	defer pm.mu.RUnlock()
	out := make([]PageInfo, 0, len(pm.entries))
	for _, e := range pm.entries {
		out = append(out, PageInfo{
			PageID:    e.ID,
			URL:       e.LastURL,
			Title:     e.Title,
			CreatedAt: e.CreatedAt.Format(time.RFC3339),
			State:     string(e.State),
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
		if e.State == PageStateActive {
			return e
		}
	}
	return nil
}

// Shutdown cancels every page and the root context.
func (pm *PageManager) Shutdown() {
	pm.mu.Lock()
	for id, e := range pm.entries {
		if e.Cancel != nil {
			e.Cancel()
		}
		delete(pm.entries, id)
	}
	pm.mu.Unlock()
	if pm.rootCancel != nil {
		pm.rootCancel()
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
			e.mu.Unlock()
		case *network.EventRequestWillBeSent:
			e.mu.Lock()
			e.network.push(NetworkEvent{
				Timestamp: time.Now().UTC(),
				RequestID: string(v.RequestID),
				Phase:     "request",
				URL:       v.Request.URL,
				Method:    v.Request.Method,
			})
			e.mu.Unlock()
		case *network.EventResponseReceived:
			e.mu.Lock()
			e.network.push(NetworkEvent{
				Timestamp:  time.Now().UTC(),
				RequestID:  string(v.RequestID),
				Phase:      "response",
				URL:        v.Response.URL,
				Status:     v.Response.Status,
				StatusText: v.Response.StatusText,
				MimeType:   v.Response.MimeType,
			})
			e.mu.Unlock()
		case *target.EventTargetCreated:
			if pm.logger != nil {
				pm.logger.Debugf("target.Created type=%s url=%s", v.TargetInfo.Type, v.TargetInfo.URL)
			}
		}
	})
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
func defaultCreateCtx(parent context.Context, opts CreatePageOpts) (context.Context, context.CancelFunc, error) {
	var (
		allocCtx    context.Context
		allocCancel context.CancelFunc
	)

	if opts.UseRemote {
		// Connect to an already-running Chrome that exposes a CDP endpoint.
		allocCtx, allocCancel = chromedp.NewRemoteAllocator(parent, opts.RemoteDebugURL)
	} else {
		execOpts := append(chromedp.DefaultExecAllocatorOptions[:],
			chromedp.Flag("headless", opts.Headless),
			chromedp.WindowSize(opts.Width, opts.Height),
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
		if opts.UserDataDir != "" {
			execOpts = append(execOpts, chromedp.UserDataDir(opts.UserDataDir))
		}
		allocCtx, allocCancel = chromedp.NewExecAllocator(parent, execOpts...)
	}

	ctx, cancel := chromedp.NewContext(allocCtx)
	combined := func() {
		cancel()
		allocCancel()
	}
	// Ensure the allocator is actually started (NewContext is lazy).
	if err := chromedp.Run(ctx); err != nil {
		combined()
		return nil, nil, err
	}
	// Enable runtime+network for the listeners.
	if err := chromedp.Run(ctx,
		runtime.Enable(),
		network.Enable(),
	); err != nil {
		combined()
		return nil, nil, err
	}
	// Page-level shim: runs before any of the page's own scripts on every
	// navigation, so navigator.webdriver === false even on the first paint.
	// Best-effort: a failure here just means the flag/script layers above
	// remain in effect.
	if opts.AntiDetect {
		_ = chromedp.Run(ctx, chromedp.ActionFunc(func(ctx context.Context) error {
			_, err := page.AddScriptToEvaluateOnNewDocument(antiDetectWebdriverScript).Do(ctx)
			return err
		}))
	}
	return ctx, combined, nil
}

// RefreshMeta re-reads the entry's title + url from the live page. Best-effort:
// returns without error and leaves stale values if the CDP call fails.
func (pm *PageManager) RefreshMeta(e *PageEntry) {
	if e == nil || e.State != PageStateActive {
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
	// Use the browser-level context so target.GetTargets enumerates ALL pages.
	browserCtx := chromedp.FromContext(anchor.Ctx)
	if browserCtx == nil || browserCtx.Browser == nil {
		return nil
	}
	parentCtx, parentCancel := context.WithTimeout(anchor.Ctx, 2*time.Second)
	defer parentCancel()

	var infos []*target.Info
	if err := chromedp.Run(parentCtx, chromedp.ActionFunc(func(ctx context.Context) error {
		var err error
		infos, err = target.GetTargets().Do(ctx)
		return err
	})); err != nil {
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
