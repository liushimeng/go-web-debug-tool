package main

import (
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// screenshotCookieName is the cookie used to authenticate the thumbnail
// requests of the screenshot gallery.
//
// A browser cannot attach an Authorization header to a plain link or to an
// <img> tag, so the gallery is opened once with ?token=<auth_token> and the
// server then hands the browser a SameSite=Strict, HttpOnly cookie. The token
// itself is never rendered into the page markup.
const screenshotCookieName = "gwdt_screenshot_token"

// screenshotGalleryTemplate renders the human facing gallery page.
// Every dynamic value is escaped by html/template.
var screenshotGalleryTemplate = template.Must(template.New("gallery").Parse(`<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="referrer" content="no-referrer">
<title>GoWebDebugTool · 截图画廊</title>
<style>
:root { color-scheme: light dark; }
body { font-family: -apple-system, "PingFang SC", "Microsoft YaHei", system-ui, sans-serif; margin: 0; padding: 24px; background: #f6f6f7; color: #1c1c1e; }
h1 { font-size: 20px; margin: 0 0 4px; }
p.hint { font-size: 13px; color: #6b6b70; margin: 0 0 20px; }
section.page { background: #fff; border: 1px solid #e2e2e5; border-radius: 10px; padding: 16px; margin-bottom: 18px; box-shadow: 0 1px 2px rgba(0,0,0,.04); }
section.page h2 { font-size: 14px; margin: 0 0 6px; font-family: ui-monospace, SFMono-Regular, Menlo, monospace; }
.meta { font-size: 12px; color: #6b6b70; word-break: break-all; margin-bottom: 10px; }
.links { font-size: 12px; margin-bottom: 10px; }
.links a { color: #0a58ca; margin-right: 12px; }
img.shot { max-width: 100%; border: 1px solid #d8d8dc; border-radius: 6px; background: #fff; }
.empty { color: #6b6b70; font-size: 14px; }
</style>
</head>
<body>
<h1>GoWebDebugTool · 截图画廊</h1>
<p class="hint">共 {{len .Pages}} 个受管页面。缩略图为实时抓取（视口范围）；点击“整页截图”打开全页 PNG/JPEG。</p>
{{if .AuthRequired}}
<p class="hint">首次访问请带上 <code>?token=&lt;auth_token&gt;</code>：服务端会下发一个 SameSite=Strict 会话 Cookie，页面标记里永远不会出现 token。</p>
{{end}}
{{if .Pages}}
{{range .Pages}}
<section class="page">
  <h2>{{.PageID}}</h2>
  <div class="meta">标题：{{.Title}}<br>URL：{{.URL}}<br>状态：{{.State}} · 创建：{{.CreatedAt}}</div>
  <div class="links">
    <a href="{{.ViewportURL}}" target="_blank" rel="noreferrer">视口截图</a>
    <a href="{{.FullURL}}" target="_blank" rel="noreferrer">整页截图</a>
  </div>
  <img class="shot" loading="lazy" alt="{{.PageID}}" src="{{.ThumbURL}}">
</section>
{{end}}
{{else}}
<p class="empty">当前没有受管页面。先调用 POST /NewChromePage 或 /ListChromePages。</p>
{{end}}
</body>
</html>
`))

// ScreenshotWebHandler implements GET /Screenshot.
//
// It returns the raw image bytes so a human can open a screenshot directly in
// a browser. The capture itself is delegated to captureScreenshotRaw, which
// is the same code path used by POST /LookChromePageInfo info=screenshot.
//
// Query parameters:
//
//	page_id   (required) managed page id, e.g. p_8f2a3c91
//	full_page bool, default true (same default as the POST API)
//	format    png | jpeg, default png
//	quality   1-100, only used for jpeg
//	selector  optional element selector (always encoded as PNG)
//	token     optional auth token, because a browser cannot set headers
func ScreenshotWebHandler(s *HTTPServer) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			WriteErr(w, CodeInvalidParam, "method must be GET")
			return
		}
		query := r.URL.Query()
		pageID := strings.TrimSpace(query.Get("page_id"))
		if pageID == "" {
			WriteErr(w, CodeInvalidParam, "page_id is required")
			return
		}
		annotate(r, pageID, "screenshot")

		params := map[string]any{}
		if raw := strings.TrimSpace(query.Get("full_page")); raw != "" {
			full, err := parseQueryBool(raw, true)
			if err != nil {
				WriteErr(w, CodeInvalidParam, err.Error())
				return
			}
			params["full_page"] = full
		} else {
			params["full_page"] = true
		}
		if raw := strings.TrimSpace(query.Get("format")); raw != "" {
			format := strings.ToLower(raw)
			if format != "png" && format != "jpeg" {
				WriteErr(w, CodeInvalidParam, "format must be png or jpeg")
				return
			}
			params["format"] = format
		}
		if raw := strings.TrimSpace(query.Get("quality")); raw != "" {
			quality, err := strconv.Atoi(raw)
			if err != nil {
				WriteErr(w, CodeInvalidParam, "quality must be an integer between 1 and 100")
				return
			}
			params["quality"] = quality
		}
		if raw := strings.TrimSpace(query.Get("selector")); raw != "" {
			params["selector"] = raw
		}

		entry, err := s.pm.Get(pageID)
		if err != nil {
			WriteErr(w, CodePageNotFound, err.Error())
			return
		}
		switch entry.pageState() {
		case PageStateDisconnected:
			WriteErr(w, CodeCDPDisconnected, "page is disconnected")
			return
		case PageStateClosed:
			WriteErr(w, CodeCDPDisconnected, "page is closed")
			return
		}

		capture, err := captureScreenshotRaw(entry, params)
		if err != nil {
			switch {
			case errors.Is(err, ErrInvalidParam):
				WriteErr(w, CodeInvalidParam, err.Error())
			case errors.Is(err, ErrCDPDisconnected):
				WriteErr(w, CodeCDPDisconnected, err.Error())
			default:
				WriteErr(w, CodeActionFailed, err.Error())
			}
			return
		}
		writeImageBytes(w, capture.ContentType(), capture.Bytes)
	}
}

// ScreenshotsGalleryHandler implements GET /Screenshots.
//
// It renders one card per managed page and embeds a live thumbnail for each.
// The thumbnails are fetched from /Screenshot with a relative URL, so the
// browser sends the SameSite=Strict session cookie that the gallery response
// sets. The auth token never appears in the rendered markup.
func ScreenshotsGalleryHandler(s *HTTPServer) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			WriteErr(w, CodeInvalidParam, "method must be GET")
			return
		}
		annotate(r, "", "screenshots")
		s.setScreenshotCookie(w)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodHead {
			return
		}
		data := struct {
			Pages        []galleryPage
			AuthRequired bool
		}{
			Pages:        buildGalleryPages(s.pm.List()),
			AuthRequired: s.cfg != nil && s.cfg.AuthToken != "",
		}
		if err := screenshotGalleryTemplate.Execute(w, data); err != nil {
			s.logger.Errorf("render screenshot gallery: %v", err)
		}
	}
}

// galleryPage is the view model of one gallery card.
type galleryPage struct {
	PageID      string
	Title       string
	URL         string
	State       string
	CreatedAt   string
	ThumbURL    string
	ViewportURL string
	FullURL     string
}

// buildGalleryPages prepares the gallery view model. Every URL is relative
// and carries no token: the browser authenticates the thumbnail requests with
// the SameSite=Strict cookie set by the gallery response.
func buildGalleryPages(pages []PageInfo) []galleryPage {
	out := make([]galleryPage, 0, len(pages))
	for _, page := range pages {
		out = append(out, galleryPage{
			PageID:      page.PageID,
			Title:       page.Title,
			URL:         page.URL,
			State:       page.State,
			CreatedAt:   page.CreatedAt,
			ThumbURL:    screenshotPageURL(page.PageID, false, "jpeg", 60),
			ViewportURL: screenshotPageURL(page.PageID, false, "jpeg", 60),
			FullURL:     screenshotPageURL(page.PageID, true, "png", 0),
		})
	}
	return out
}

// setScreenshotCookie hands the browser a session cookie so the gallery
// thumbnails authenticate without embedding the token in the page markup.
func (s *HTTPServer) setScreenshotCookie(w http.ResponseWriter) {
	if s.cfg == nil || s.cfg.AuthToken == "" {
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     screenshotCookieName,
		Value:    s.cfg.AuthToken,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	})
}

// writeImageBytes writes raw image bytes with the hardened headers used by
// the browser facing endpoints.
func writeImageBytes(w http.ResponseWriter, contentType string, data []byte) {
	header := w.Header()
	header.Set("Content-Type", contentType)
	header.Set("Content-Length", strconv.Itoa(len(data)))
	header.Set("Cache-Control", "no-store")
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("X-Frame-Options", "DENY")
	header.Set("Referrer-Policy", "no-referrer")
	w.WriteHeader(http.StatusOK)
	if len(data) > 0 {
		_, _ = w.Write(data)
	}
}

// parseQueryBool parses the boolean spellings accepted in a URL query.
func parseQueryBool(raw string, def bool) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true, nil
	case "0", "false", "no", "off":
		return false, nil
	}
	return def, fmt.Errorf("%w: %q is not a boolean value", ErrInvalidParam, raw)
}

// webRequestToken extracts the auth token from a browser request.
//
// The header based forms are identical to the regular API; the query
// parameter and the session cookie exist because a browser cannot attach a
// header to a plain link or to an <img> request.
func webRequestToken(r *http.Request) string {
	if header := r.Header.Get("Authorization"); strings.HasPrefix(header, "Bearer ") {
		return strings.TrimPrefix(header, "Bearer ")
	}
	if token := r.Header.Get("X-Auth-Token"); token != "" {
		return token
	}
	if token := r.URL.Query().Get("token"); token != "" {
		return token
	}
	if cookie, err := r.Cookie(screenshotCookieName); err == nil {
		return cookie.Value
	}
	return ""
}

// screenshotPageURL builds a same-origin thumbnail URL for the gallery.
func screenshotPageURL(pageID string, fullPage bool, format string, quality int) string {
	query := url.Values{}
	query.Set("page_id", pageID)
	if fullPage {
		query.Set("full_page", "1")
	} else {
		query.Set("full_page", "0")
	}
	query.Set("format", format)
	if quality > 0 {
		query.Set("quality", strconv.Itoa(quality))
	}
	return "/Screenshot?" + query.Encode()
}
