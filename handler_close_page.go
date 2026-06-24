package main

import (
	"errors"
	"net/http"
)

type closeReq struct {
	PageID string `json:"page_id"`
}

// ClosePageHandler implements POST /CloseChromePage.
func ClosePageHandler(s *HTTPServer) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req closeReq
		if !decodeJSON(w, r, &req) {
			return
		}
		if req.PageID == "" {
			WriteErr(w, CodeInvalidParam, "page_id is required")
			return
		}
		annotate(r, req.PageID, "close")

		if err := s.pm.Close(req.PageID); err != nil {
			if errors.Is(err, ErrPageNotFound) {
				WriteErr(w, CodePageNotFound, err.Error())
				return
			}
			WriteErr(w, CodeInternal, err.Error())
			return
		}
		WriteOK(w, map[string]any{"closed": true})
	}
}
