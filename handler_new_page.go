package main

import (
	"errors"
	"net/http"
)

type newPageReq struct {
	URL            string   `json:"url"`
	Headless       bool     `json:"headless"`
	WaitUntil      string   `json:"wait_until"`
	UserAgent      string   `json:"user_agent"`
	BlockResources []string `json:"block_resources"`
	HumanLike      bool     `json:"human_like"`
}

type newPageResp struct {
	PageID   string `json:"page_id"`
	Title    string `json:"title"`
	FinalURL string `json:"final_url"`
	// LoadTimeout 为 true 表示：主文档已提交、页面可用，但页面的 load 事件
	// 在 page_timeout 内没等到（通常是某个第三方资源连接挂起）。此时页面
	// 仍可操作，但 DOM 可能还没完全解析，建议先 WaitReady / 轮询再取内容。
	LoadTimeout bool `json:"load_timeout,omitempty"`
}

// NewPageHandler implements POST /NewChromePage.
func NewPageHandler(s *HTTPServer) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req newPageReq
		if !decodeJSON(w, r, &req) {
			return
		}
		if req.URL == "" {
			WriteErr(w, CodeInvalidParam, "url is required")
			return
		}
		annotate(r, "", "new_page")

		id, title, final, err := s.pm.New(NewPageParams{
			URL:            req.URL,
			Headless:       req.Headless,
			WaitUntil:      req.WaitUntil,
			UserAgent:      req.UserAgent,
			BlockResources: req.BlockResources,
			HumanLike:      req.HumanLike,
		})
		if err != nil {
			if errors.Is(err, ErrMaxPages) {
				WriteErr(w, CodeActionFailed, "max_pages exceeded")
				return
			}
			if errors.Is(err, ErrCDPDisconnected) {
				// We still registered the page id; surface as 2001 but include data.
				WriteErr(w, CodeCDPDisconnected, err.Error())
				return
			}
			WriteErr(w, CodeInternal, err.Error())
			return
		}
		resp := newPageResp{PageID: id, Title: title, FinalURL: final}
		if e, gerr := s.pm.Get(id); gerr == nil {
			resp.LoadTimeout = e.LoadTimeout
		}
		WriteOK(w, resp)
	}
}
