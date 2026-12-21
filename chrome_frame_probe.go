package main

import (
	"context"
	"errors"
	"net/url"
	"sync"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
)

// 跨站 iframe（OOPIF）采集探针。
//
// 背景（2026-12-21 修复）：跨站 iframe 是独立的 target（OOPIF），它的 network / console 事件
// 带自己的 sessionId，不会出现在页面 target 的事件流里。chromedp 也没有为自动附着的子
// session 建 executor，这些事件在 Browser.run 里直接被丢弃。结果是 info=network 完全看不到
// iframe 里的请求——很多站点的数据接口正是在跨站 iframe 里发出的（例如体彩网的历史开奖页
// www.lottery.gov.cn/kj/kjlb.html?dlt 把列表放在 static.sporttery.cn 的 iframe 里），
// Agent 用常规流程就找不到数据地址。
//
// 做法：页面监听器收到 Target.attachedToTarget（targetInfo.type == "iframe"）后，为该 iframe
// target 单独建一个 chromedp 子上下文（WithTargetID，等于多附着一个 DevTools session），在
// 子上下文上监听事件并写回**父页面**的环形缓冲：
//   - network：只收数据类请求（Document / Script / XHR / Fetch / EventSource / WebSocket / Other），
//     不收图片、字体、样式等静态资源，避免第三方 iframe 的噪声把主框架的事件挤出环形缓冲；
//     事件的 frame_url 字段标出它来自哪个 iframe。
//   - console：只收 error / assert 两类。
//   - 嵌套的跨站 iframe 同样处理，最多 frameProbeMaxDepth 层。
//
// 两条硬约束（实测得出，改动前务必看懂）：
//  1. chromedp 取消一个「WithTargetID 附着」的子上下文时，除了 detach 自己的 session，还会对
//     该 target 执行 Target.CloseTarget。对 iframe target 执行 CloseTarget 会把**整个页面**关掉
//     （实测：取消后页面的 CDP 命令全部超时）。所以停止探针前必须先把 Target.TargetID 清空
//     （detachFrameProbe），再取消。
//  2. 探针上下文用 context.WithoutCancel 派生，不继承页面上下文的取消。否则页面上下文被取消
//     时探针会被连带取消，绕过第 1 条的清空步骤。
//
// 探针在 iframe 开始加载之后才附着，所以 iframe 的首个文档请求和最早的几个子资源可能采不到；
// 页面脚本发出的数据请求都在加载之后，不受影响。探针全程 best-effort：任何一步失败都只记
// debug 日志，不影响页面本身。

const (
	// frameProbeRootDepth 是页面监听器直接看到的 iframe 的深度。
	frameProbeRootDepth = 1
	// frameProbeMaxDepth 限制嵌套跨站 iframe 的探针层数。
	frameProbeMaxDepth = 3
	// frameProbeMaxPerParent 限制单个页面同时挂着的探针数（防止 iframe 农场耗尽 CDP session）。
	frameProbeMaxPerParent = 16
	// frameProbeMaxTotal 限制单个页面生命周期内累计创建的探针数（页面反复跳转时兜底）。
	frameProbeMaxTotal = 200
	// frameProbeAttachTimeout 是附着一个 iframe target 的最长等待。
	frameProbeAttachTimeout = 15 * time.Second
	// frameProbeURLTimeout 是附着后读取 iframe 地址的最长等待。
	frameProbeURLTimeout = 3 * time.Second
)

// frameProbeSlot 是登记在父页面 PageEntry 上的一条探针记录。
type frameProbeSlot struct {
	depth  int
	ctx    context.Context // 子上下文；停止前要先清空它的 Target.TargetID
	cancel context.CancelFunc
}

// frameProbe 是一次运行中的探针：parent 是事件写回的页面，id 是 iframe 的 targetID。
type frameProbe struct {
	parent *PageEntry
	id     target.ID
	depth  int

	mu  sync.Mutex
	url string
}

func (p *frameProbe) setURL(url string) {
	if url == "" {
		return
	}
	p.mu.Lock()
	p.url = url
	p.mu.Unlock()
}

func (p *frameProbe) getURL() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.url
}

// detachFrameProbe 停止一个探针：先清空 Target.TargetID 再取消子上下文。
// chromedp 在上下文取消时会执行 Target.CloseTarget(Target.TargetID)，对 iframe target 这么做会
// 关掉整个页面；清空之后它只 detach 自己的 session。cancel 可能阻塞到 1 秒（等 detach 回包），
// 所以不要在 chromedp 的事件回调里同步调用。
func detachFrameProbe(ctx context.Context, cancel context.CancelFunc) {
	if c := chromedp.FromContext(ctx); c != nil && c.Target != nil {
		c.Target.TargetID = ""
	}
	cancel()
}

// ── 登记 / 回收（全部在 e.mu 下操作）──────────────────────────────────────

// reserveFrameProbe 为一个 iframe target 占位；已登记或超出上限时返回 false。
func (e *PageEntry) reserveFrameProbe(id target.ID, depth int) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.frameProbes == nil {
		e.frameProbes = make(map[target.ID]*frameProbeSlot)
	}
	if _, ok := e.frameProbes[id]; ok {
		return false
	}
	if len(e.frameProbes) >= frameProbeMaxPerParent || e.frameProbeTotal >= frameProbeMaxTotal {
		return false
	}
	e.frameProbes[id] = &frameProbeSlot{depth: depth}
	e.frameProbeTotal++
	return true
}

// setFrameProbeContext 登记探针的子上下文与取消函数。占位已被回收时返回 false（调用方应立即停止）。
func (e *PageEntry) setFrameProbeContext(id target.ID, ctx context.Context, cancel context.CancelFunc) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	slot, ok := e.frameProbes[id]
	if !ok {
		return false
	}
	slot.ctx, slot.cancel = ctx, cancel
	return true
}

// takeFrameProbe 摘除并返回探针记录；未登记时返回 nil。重复调用只有第一次拿到记录。
func (e *PageEntry) takeFrameProbe(id target.ID) *frameProbeSlot {
	e.mu.Lock()
	defer e.mu.Unlock()
	slot, ok := e.frameProbes[id]
	if !ok {
		return nil
	}
	delete(e.frameProbes, id)
	return slot
}

// frameProbeCount 返回当前登记的探针数（单测与日志用）。
func (e *PageEntry) frameProbeCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.frameProbes)
}

// cancelFrameProbes 停止并清空全部探针（页面关闭时调用）。在取消页面上下文**之前**调用：
// 探针上下文虽然不继承页面上下文的取消，但这里统一走 detachFrameProbe，保证不会触发
// Target.CloseTarget。
func (e *PageEntry) cancelFrameProbes() {
	e.mu.Lock()
	probes := e.frameProbes
	e.frameProbes = nil
	e.mu.Unlock()
	for _, slot := range probes {
		if slot.cancel != nil {
			go detachFrameProbe(slot.ctx, slot.cancel)
		}
	}
}

// ── 事件入口 ─────────────────────────────────────────────────────────────

// onChildTargetAttached 处理 Target.attachedToTarget：只关心 iframe，其它类型（新标签页、
// worker 等）保持原有流程。
func (pm *PageManager) onChildTargetAttached(parent *PageEntry, ev *target.EventAttachedToTarget, depth int) {
	if ev == nil || ev.TargetInfo == nil || ev.TargetInfo.Type != "iframe" {
		return
	}
	if depth > frameProbeMaxDepth || parent.Ctx == nil || parent.Ctx.Err() != nil {
		return
	}
	if !parent.reserveFrameProbe(ev.TargetInfo.TargetID, depth) {
		return
	}
	probe := &frameProbe{parent: parent, id: ev.TargetInfo.TargetID, depth: depth}
	probe.setURL(ev.TargetInfo.URL)
	go pm.runFrameProbe(probe)
}

// stopFrameProbe 按 targetID 停止探针（iframe 被移除、页面跳转、探针 session 被 detach）。
func (pm *PageManager) stopFrameProbe(parent *PageEntry, id target.ID) {
	if id == "" {
		return
	}
	slot := parent.takeFrameProbe(id)
	if slot == nil {
		return
	}
	if slot.cancel != nil {
		go detachFrameProbe(slot.ctx, slot.cancel)
	}
}

// runFrameProbe 为 iframe target 建子上下文并附着。在独立 goroutine 里调用。
func (pm *PageManager) runFrameProbe(probe *frameProbe) {
	parent := probe.parent
	// 非 chromedp 上下文（单测桩）或页面已关闭：放弃占位，避免 chromedp 去拉起一个真实的 Chrome。
	if chromedp.FromContext(parent.Ctx) == nil || parent.Ctx.Err() != nil {
		pm.stopFrameProbe(parent, probe.id)
		return
	}
	probeCtx := context.WithoutCancel(parent.Ctx)
	childCtx, cancel := chromedp.NewContext(probeCtx, chromedp.WithTargetID(probe.id))
	if !parent.setFrameProbeContext(probe.id, childCtx, cancel) {
		go detachFrameProbe(childCtx, cancel) // 占位已被回收（iframe 在附着完成前就被销毁）
		return
	}
	chromedp.ListenTarget(childCtx, func(ev any) {
		pm.handleFrameProbeEvent(probe, childCtx, ev)
	})

	done := make(chan error, 1)
	go func() { done <- chromedp.Run(childCtx) }()
	timer := time.NewTimer(frameProbeAttachTimeout)
	defer timer.Stop()
	var err error
	select {
	case err = <-done:
	case <-parent.Ctx.Done():
		err = parent.Ctx.Err()
	case <-timer.C:
		err = errors.New("attach iframe target timeout")
	}
	if err == nil {
		pm.watchFrameProbeSession(probe, childCtx)
		pm.refreshFrameProbeURL(probe, childCtx)
		return
	}
	if pm.logger != nil {
		pm.logger.Debugf("frame probe attach failed (depth=%d target=%s): %v", probe.depth, probe.id, err)
	}
	pm.stopFrameProbe(parent, probe.id)
}

// refreshFrameProbeURL 读取 iframe 当前的地址。attachedToTarget 事件里的 targetInfo.url 在
// iframe 刚创建时可能还是空的，而 iframe 的文档响应往往早于探针附着，所以要主动补一次；
// 读不到就留空，事件里随后用响应地址的 origin 兜底。
func (pm *PageManager) refreshFrameProbeURL(probe *frameProbe, childCtx context.Context) {
	var url string
	probeCtx, cancel := context.WithTimeout(childCtx, frameProbeURLTimeout)
	defer cancel()
	if err := chromedp.Run(probeCtx, chromedp.Location(&url)); err != nil {
		return
	}
	probe.setURL(url)
}

// watchFrameProbeSession 监听本探针 session 的 detach 事件。iframe target 被销毁时 Chrome 会先
// detach 它的全部 session，再发 targetDestroyed；detach 事件发给执行 attach 的 browser session，
// 所以要挂在 browser 级监听器上。探针上下文取消后监听器自动失效。
func (pm *PageManager) watchFrameProbeSession(probe *frameProbe, childCtx context.Context) {
	c := chromedp.FromContext(childCtx)
	if c == nil || c.Target == nil {
		return
	}
	sessionID := c.Target.SessionID
	chromedp.ListenBrowser(childCtx, func(ev any) {
		if d, ok := ev.(*target.EventDetachedFromTarget); ok && d.SessionID == sessionID {
			pm.stopFrameProbe(probe.parent, probe.id)
		}
	})
}

// handleFrameProbeEvent 把 iframe session 上的事件写回父页面。
func (pm *PageManager) handleFrameProbeEvent(probe *frameProbe, childCtx context.Context, ev any) {
	parent := probe.parent
	switch v := ev.(type) {
	case *network.EventRequestWillBeSent:
		if !frameProbeResourceWanted(v.Type) {
			return
		}
		parent.mu.Lock()
		parent.rememberRequestMethod(frameProbeMethodKey(string(probe.id), v.RequestID), v.Request.Method)
		parent.mu.Unlock()
	case *network.EventResponseReceived:
		if !frameProbeResourceWanted(v.Type) {
			return
		}
		if v.Type == network.ResourceTypeDocument {
			probe.setURL(v.Response.URL)
		}
		frameURL := probe.getURL()
		if frameURL == "" {
			frameURL = responseOrigin(v.Response.URL)
		}
		parent.mu.Lock()
		parent.pushResponse(string(v.RequestID), v.Response.URL,
			parent.requestMethod(frameProbeMethodKey(string(probe.id), v.RequestID)),
			v.Response.Status, v.Response.StatusText, v.Response.MimeType, frameURL)
		parent.mu.Unlock()
	case *runtime.EventConsoleAPICalled:
		if v.Type != runtime.APITypeError && v.Type != runtime.APITypeAssert {
			return
		}
		parent.mu.Lock()
		if parent.console != nil {
			parent.console.push(ConsoleEvent{
				Timestamp: time.Now().UTC(),
				Type:      string(v.Type),
				Text:      "[iframe] " + consoleArgsText(v.Args),
			})
			parent.lastConsolePush = time.Now().UTC()
		}
		parent.mu.Unlock()
	case *target.EventAttachedToTarget:
		// 嵌套的跨站 iframe：附着事件发到它父框架所在的 session，也就是本探针。
		pm.onChildTargetAttached(parent, v, probe.depth+1)
	case *target.EventTargetDestroyed:
		if v.TargetID == probe.id {
			pm.stopFrameProbe(parent, probe.id)
		}
	}
}

// frameProbeResourceWanted 判断 iframe 里的哪类请求值得采回父页面。
func frameProbeResourceWanted(t network.ResourceType) bool {
	switch t {
	case network.ResourceTypeDocument, network.ResourceTypeScript, network.ResourceTypeXHR,
		network.ResourceTypeFetch, network.ResourceTypeEventSource, network.ResourceTypeWebSocket,
		network.ResourceTypeOther:
		return true
	}
	return false
}

// responseOrigin 取响应地址的 scheme://host，解析失败时原样返回。
func responseOrigin(rawURL string) string {
	if u, err := url.Parse(rawURL); err == nil && u.Host != "" {
		return u.Scheme + "://" + u.Host + "/"
	}
	return rawURL
}

// consoleArgsText 把 console.* 的参数拼成一行文本。
func consoleArgsText(args []*runtime.RemoteObject) string {
	text := ""
	for i, arg := range args {
		if i > 0 {
			text += " "
		}
		if arg.Value != nil {
			text += string(arg.Value)
		} else if arg.Description != "" {
			text += arg.Description
		}
	}
	return text
}
