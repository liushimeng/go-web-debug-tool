package main

import (
	"errors"
	"net/http"
	"time"
)

type lookReq struct {
	PageID string         `json:"page_id"`
	Info   string         `json:"info"`
	Params map[string]any `json:"params"`
}

type lookResp struct {
	Info string `json:"info"`
	Data any    `json:"data"`
}

// LookPageHandler implements POST /LookChromePageInfo.
func LookPageHandler(s *HTTPServer) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req lookReq
		if !decodeJSON(w, r, &req) {
			return
		}
		if req.PageID == "" {
			WriteErr(w, CodeInvalidParam, "page_id is required")
			return
		}
		if req.Info == "" {
			WriteErr(w, CodeInvalidParam, "info is required")
			return
		}
		annotate(r, req.PageID, req.Info)

		entry, err := s.pm.Get(req.PageID)
		if err != nil {
			WriteErr(w, CodePageNotFound, err.Error())
			return
		}
		// 对齐 ControlPageHandler：对已断连或已关闭的页面提前拒绝，避免无效 CDP 调用。
		if entry.pageState() == PageStateDisconnected {
			WriteErr(w, CodeCDPDisconnected, "page is disconnected")
			return
		}
		if entry.pageState() == PageStateClosed {
			WriteErr(w, CodeCDPDisconnected, "page is closed")
			return
		}
		// 入口处刷新 LastUsedAt：见 ControlPageHandler 注释。
		entry.mu.Lock()
		entry.LastUsedAt = time.Now()
		entry.mu.Unlock()

		data, err := DispatchInspect(entry, req.Info, req.Params)
		if err != nil {
			switch {
			case errors.Is(err, ErrInvalidParam):
				WriteErr(w, CodeInvalidParam, err.Error())
			case errors.Is(err, ErrCDPDisconnected):
				entry.setPageState(PageStateDisconnected)
				WriteErr(w, CodeCDPDisconnected, err.Error())
			default:
				WriteErr(w, CodeActionFailed, err.Error())
			}
			return
		}

		WriteOK(w, lookResp{Info: req.Info, Data: data})
	}
}
