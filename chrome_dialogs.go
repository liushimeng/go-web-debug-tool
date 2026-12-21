package main

import (
	"context"
	"time"

	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

// DialogEvent 记录一次页面 JS 对话框（alert / confirm / prompt / beforeunload）。
type DialogEvent struct {
	Timestamp     time.Time `json:"timestamp"`
	Type          string    `json:"type"`                     // alert | confirm | prompt | beforeunload
	Message       string    `json:"message"`                  // 对话框文案
	URL           string    `json:"url"`                      // 触发对话框的页面地址
	DefaultPrompt string    `json:"default_prompt,omitempty"` // prompt 的默认输入
	Handled       string    `json:"handled,omitempty"`        // auto_dismiss | auto_accept | closed
}

// dialogRingCap 每个页面保留的对话框记录条数。
const dialogRingCap = 20

// handleDialogOpening 记录 Page.javascriptDialogOpening 并自动关闭对话框。
//
// 为什么必须自动关闭：Page 域启用时，未处理的 alert/confirm/prompt 会阻塞渲染进程
// 主线程（CDP 文档原话 "will stall the page execution"），该 tab 上所有后续命令
// （eval_js / click / screenshot / navigate …）都会一直等到超时（实测每条 60s），
// 而对话框不会自己消失——工具此前完全没有处理这个事件，任何带 alert 的页面都会
// 把工具卡死。
//
// 处理策略：
//   - beforeunload → accept=true（放行导航，否则 navigate 会被取消）；
//   - 其它 → accept=false（alert 无所谓；confirm/prompt 返回 false，不会替用户
//     确认删除等危险操作）。需要「确定」语义时用 eval_js 覆盖 window.confirm。
//
// 命令必须异步发出：本函数运行在 chromedp 读循环的监听器里，同步等待响应会死锁。
func (pm *PageManager) handleDialogOpening(e *PageEntry, v *page.EventJavascriptDialogOpening) {
	accept := v.Type == page.DialogTypeBeforeunload
	handled := "auto_dismiss"
	if accept {
		handled = "auto_accept"
	}
	e.mu.Lock()
	e.dialogs = append(e.dialogs, DialogEvent{
		Timestamp:     time.Now().UTC(),
		Type:          string(v.Type),
		Message:       v.Message,
		URL:           v.URL,
		DefaultPrompt: v.DefaultPrompt,
		Handled:       handled,
	})
	if len(e.dialogs) > dialogRingCap {
		e.dialogs = e.dialogs[len(e.dialogs)-dialogRingCap:]
	}
	e.mu.Unlock()
	if pm.logger != nil {
		pm.logger.Warnf("page %s dialog %s: %q (%s)", e.ID, v.Type, v.Message, handled)
	}
	go func() {
		_ = runCDP(e.Ctx, chromedp.ActionFunc(func(c context.Context) error {
			return page.HandleJavaScriptDialog(accept).Do(c)
		}))
	}()
}

// recordDialogClosed 记录 Page.javascriptDialogClosed（自动处理后浏览器回的事件）。
func (e *PageEntry) recordDialogClosed() {
	e.mu.Lock()
	if n := len(e.dialogs); n > 0 && e.dialogs[n-1].Handled == "" {
		e.dialogs[n-1].Handled = "closed"
	}
	e.mu.Unlock()
}

// DialogSnapshot 返回最近的对话框记录（最多 20 条，新的在后）。
func (e *PageEntry) DialogSnapshot() []DialogEvent {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]DialogEvent, len(e.dialogs))
	copy(out, e.dialogs)
	return out
}

// inspectDialog 返回本页面最近的 JS 对话框记录（info=dialog）。
//
// 工具会自动关闭对话框（见 handleDialogOpening），所以这里给的是「发生过什么」
// 的审计信息，而不是「当前有一个待处理的对话框」。
func inspectDialog(e *PageEntry) (any, error) {
	dialogs := e.DialogSnapshot()
	return map[string]any{
		"count":   len(dialogs),
		"dialogs": dialogs,
	}, nil
}
