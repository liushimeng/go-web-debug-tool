package main

import (
	"errors"
	"net/http"
)

type newPageReq struct {
	URL       string `json:"url"`
	Headless  bool   `json:"headless"`
	WaitUntil string `json:"wait_until"`
}

type newPageResp struct {
	PageID   string `json:"page_id"`
	Title    string `json:"title"`
	FinalURL string `json:"final_url"`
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

		id, title, final, err := s.pm.New(req.URL, req.Headless, req.WaitUntil)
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
		WriteOK(w, newPageResp{PageID: id, Title: title, FinalURL: final})
	}
}
