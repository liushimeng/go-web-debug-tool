package main

import "net/http"

type listResp struct {
	Pages []PageInfo `json:"pages"`
}

// ListPagesHandler implements POST /ListChromePages.
func ListPagesHandler(s *HTTPServer) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Body is allowed to be empty `{}` or missing.
		if r.ContentLength > 0 {
			var dummy map[string]any
			if !decodeJSON(w, r, &dummy) {
				return
			}
		}
		annotate(r, "", "list")
		// Reconcile with the browser before listing so target=_blank popups
		// and externally-opened tabs show up in the result.
		if anchor := s.pm.AnyActiveEntry(); anchor != nil {
			_ = s.pm.SyncWithBrowser(anchor)
			// Best-effort: refresh each entry's title/url snapshot.
			for _, info := range s.pm.List() {
				if e, err := s.pm.Get(info.PageID); err == nil {
					s.pm.RefreshMeta(e)
				}
			}
		}
		WriteOK(w, listResp{Pages: s.pm.List()})
	}
}
