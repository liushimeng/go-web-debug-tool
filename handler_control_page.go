package main

import (
	"context"
	"errors"
	"net/http"
	"time"
)

type controlReq struct {
	PageID string         `json:"page_id"`
	Action string         `json:"action"`
	Params map[string]any `json:"params"`
}

type controlResp struct {
	Result        any    `json:"result"`
	SpawnedPageID string `json:"spawned_page_id,omitempty"`
}

// ControlPageHandler implements POST /ControlChromePage.
func ControlPageHandler(s *HTTPServer) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req controlReq
		if !decodeJSON(w, r, &req) {
			return
		}
		if req.PageID == "" {
			WriteErr(w, CodeInvalidParam, "page_id is required")
			return
		}
		if req.Action == "" {
			WriteErr(w, CodeInvalidParam, "action is required")
			return
		}
		annotate(r, req.PageID, req.Action)

		entry, err := s.pm.Get(req.PageID)
		if err != nil {
			WriteErr(w, CodePageNotFound, err.Error())
			return
		}
		if entry.pageState() == PageStateDisconnected {
			WriteErr(w, CodeCDPDisconnected, "page is disconnected")
			return
		}
		// 入口处刷新 LastUsedAt：防止 janitor 把"刚刚被客户端调用"的 page
		// 当成闲置。Lock 后修改避免与 janitor 并发扫描时的 read race。
		entry.mu.Lock()
		entry.LastUsedAt = time.Now()
		entry.mu.Unlock()

		// Snapshot page ids before the action so we can detect spawned tabs.
		before := s.pm.IDs()

		// 使用带超时的 context 执行 action，避免无限挂起。
		// 硬超时 = 配置的 page_timeout_seconds；额外加 PageTimeoutSeconds*2 的
		// 兜底 timer：万一 chromedp.Run 内部没有响应 ctx cancel（极少见，
		// 但 eval_js / wait 等大循环 action 可能因 JS 阻塞导致），我们强制
		// cancel entry.Ctx 让 chromedp 整个 page session 退出。下一次同 page
		// 调用会得到 ErrCDPDisconnected，由前端决定是否重建 page。
		// record（脚本化录制）是长任务：预算按步骤里的等待时长累加，
		// 封顶 max_duration_ms + 编码余量，不能被普通 action 的 60s 掐断。
		actionTimeout := time.Duration(s.cfg.PageTimeoutSeconds) * time.Second
		hardKillAfter := 2 * actionTimeout
		if req.Action == "record" {
			actionTimeout = recordActionBudget(req.Params, actionTimeout)
			hardKillAfter = actionTimeout + 30*time.Second
		}
		actionCtx, actionCancel := context.WithTimeout(entry.Ctx, actionTimeout)
		defer actionCancel()

		hardKill := time.AfterFunc(hardKillAfter, func() {
			if entry.Cancel != nil {
				entry.Cancel()
			}
		})
		defer hardKill.Stop()

		result, err := DispatchActionWithCtx(actionCtx, entry, req.Action, req.Params)
		if err != nil {
			switch {
			case errors.Is(err, ErrInvalidParam):
				WriteErr(w, CodeInvalidParam, err.Error())
			case errors.Is(err, ErrCDPDisconnected):
				entry.setPageState(PageStateDisconnected)
				WriteErr(w, CodeCDPDisconnected, err.Error())
			case errors.Is(err, ErrRecordingFailed):
				WriteErr(w, CodeRecordingFailed, err.Error())
			case errors.Is(err, ErrActionFailed):
				WriteErr(w, CodeActionFailed, err.Error())
			default:
				WriteErr(w, CodeActionFailed, err.Error())
			}
			return
		}

		// Detect spawned tabs: ask the browser for the current target set and
		// adopt anything we don't yet track. Covers target=_blank, window.open,
		// middle-click, popups — none of which produce a chromedp.NewContext.
		_ = s.pm.SyncWithBrowser(entry)

		// Diff page list to surface a spawned tab.
		spawned := ""
		after := s.pm.IDs()
		for id := range after {
			if _, was := before[id]; !was {
				spawned = id
				break
			}
		}

		// close_tab 成功后主动清理 entry，避免等待 CDP 事件异步触发。
		// handlePageClosed 是幂等的，即使 targetDestroyed 事件稍后也触发清理也无副作用。
		if req.Action == "close_tab" {
			_ = s.pm.Close(req.PageID)
			WriteOK(w, controlResp{Result: result})
			return
		}

		// Keep this entry's title/url fresh after navigation-style actions.
		switch req.Action {
		case "navigate", "back", "forward", "reload", "click", "new_tab":
			s.pm.RefreshMeta(entry)
		}

		WriteOK(w, controlResp{Result: result, SpawnedPageID: spawned})
	}
}
