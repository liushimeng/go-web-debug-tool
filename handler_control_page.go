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
	Result         any    `json:"result"`
	SpawnedPageID  string `json:"spawned_page_id,omitempty"`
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
		if entry.State == PageStateDisconnected {
			WriteErr(w, CodeCDPDisconnected, "page is disconnected")
			return
		}

		// Snapshot page ids before the action so we can detect spawned tabs.
		before := s.pm.IDs()

		// 使用带超时的 context 执行 action，避免无限挂起
		actionCtx, actionCancel := context.WithTimeout(entry.Ctx, time.Duration(s.cfg.PageTimeoutSeconds)*time.Second)
		defer actionCancel()

		result, err := DispatchActionWithCtx(actionCtx, entry, req.Action, req.Params)
		if err != nil {
			switch {
			case errors.Is(err, ErrInvalidParam):
				WriteErr(w, CodeInvalidParam, err.Error())
			case errors.Is(err, ErrCDPDisconnected):
				entry.State = PageStateDisconnected
				WriteErr(w, CodeCDPDisconnected, err.Error())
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
