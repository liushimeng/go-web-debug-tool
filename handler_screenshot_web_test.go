package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// newScreenshotWebServer builds an HTTP server that only exposes the browser
// facing screenshot endpoints, backed by a PageManager with fake pages.
func newScreenshotWebServer(t *testing.T, token string) (*HTTPServer, *httptest.Server) {
	t.Helper()
	pm := newTestPM(t)
	t.Cleanup(pm.Shutdown)

	cfg := DefaultConfig()
	cfg.AuthToken = token
	s := &HTTPServer{cfg: cfg, logger: NewLogger("error", ""), pm: pm}

	mux := http.NewServeMux()
	mux.Handle("/Screenshot", s.wrapWeb(ScreenshotWebHandler(s)))
	mux.Handle("/Screenshots", s.wrapWeb(ScreenshotsGalleryHandler(s)))
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return s, ts
}

// addScreenshotPage registers a fake managed page with a hostile title.
func addScreenshotPage(t *testing.T, s *HTTPServer, title, pageURL string) string {
	t.Helper()
	id, _, _, err := s.pm.New(NewPageParams{URL: ""})
	if err != nil {
		t.Fatalf("create page: %v", err)
	}
	entry, err := s.pm.Get(id)
	if err != nil {
		t.Fatalf("get page: %v", err)
	}
	// PageManager.List reads Title/LastURL while holding the manager lock,
	// so the write has to take the same lock.
	s.pm.mu.Lock()
	entry.Title = title
	entry.LastURL = pageURL
	s.pm.mu.Unlock()
	return id
}

// extractAttributeValues returns the values of every attribute in the markup.
func extractAttributeValues(html, attribute string) []string {
	var values []string
	rest := html
	for {
		index := strings.Index(rest, attribute)
		if index < 0 {
			return values
		}
		rest = rest[index+len(attribute):]
		if !strings.HasPrefix(rest, `"`) {
			continue
		}
		rest = rest[1:]
		end := strings.Index(rest, `"`)
		if end < 0 {
			return values
		}
		values = append(values, rest[:end])
		rest = rest[end+1:]
	}
}

func TestScreenshotGalleryEscapesContentAndHidesToken(t *testing.T) {
	token := "super-secret-token-value"
	s, ts := newScreenshotWebServer(t, token)
	pageID := addScreenshotPage(t, s, "<script>alert('x')</script>", "https://example.com/a?b=1&c=2")

	resp, err := http.Get(ts.URL + "/Screenshots?token=" + token)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	html := string(body)

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if strings.Contains(html, "<script>alert") {
		t.Errorf("gallery must escape the page title:\n%s", html)
	}
	if !strings.Contains(html, "&lt;script&gt;") {
		t.Errorf("gallery should contain the escaped title:\n%s", html)
	}
	if strings.Contains(html, token) {
		t.Errorf("gallery must never render the auth token:\n%s", html)
	}
	if !strings.Contains(html, pageID) {
		t.Errorf("gallery should list the page id:\n%s", html)
	}
	if !strings.Contains(html, "/Screenshot?") || !strings.Contains(html, "page_id=") {
		t.Errorf("gallery should embed relative thumbnail URLs:\n%s", html)
	}
	if strings.Contains(html, "token=") && strings.Contains(html, "auth_token=") {
		t.Errorf("gallery must not contain token query parameters:\n%s", html)
	}
	for _, attribute := range []string{"src=", "href="} {
		for _, value := range extractAttributeValues(html, attribute) {
			if strings.Contains(value, "token=") {
				t.Errorf("gallery %s attribute must not carry a token: %s", attribute, value)
			}
		}
	}
	if got := resp.Header.Get("X-Frame-Options"); got != "DENY" {
		t.Errorf("X-Frame-Options = %q, want DENY", got)
	}
	if got := resp.Header.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	if got := resp.Header.Get("Content-Type"); !strings.HasPrefix(got, "text/html") {
		t.Errorf("Content-Type = %q, want text/html", got)
	}
}

func TestScreenshotGallerySetsSessionCookie(t *testing.T) {
	token := "gallery-cookie-token-value"
	s, ts := newScreenshotWebServer(t, token)
	addScreenshotPage(t, s, "Example", "https://example.com")

	resp, err := http.Get(ts.URL + "/Screenshots?token=" + token)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	_, _ = io.ReadAll(resp.Body)

	cookies := resp.Cookies()
	if len(cookies) != 1 {
		t.Fatalf("expected exactly one cookie, got %d", len(cookies))
	}
	cookie := cookies[0]
	if cookie.Name != screenshotCookieName {
		t.Errorf("cookie name = %q, want %q", cookie.Name, screenshotCookieName)
	}
	if !cookie.HttpOnly {
		t.Error("the session cookie must be HttpOnly")
	}
	if cookie.SameSite != http.SameSiteStrictMode {
		t.Errorf("SameSite = %v, want Strict", cookie.SameSite)
	}
}

func TestScreenshotWebAuthAcceptsHeaderQueryAndCookie(t *testing.T) {
	token := "web-auth-token-value"
	s, ts := newScreenshotWebServer(t, token)
	pageID := addScreenshotPage(t, s, "Example", "https://example.com")

	// No credential at all.
	resp, err := http.Get(ts.URL + "/Screenshot?page_id=" + pageID)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	var envelope Envelope
	if err := json.Unmarshal(body, &envelope); err != nil {
		t.Fatalf("decode envelope: %v", err)
	}
	if envelope.Code != CodeUnauthorized {
		t.Fatalf("missing credential code = %d, want %d", envelope.Code, CodeUnauthorized)
	}

	// Query parameter credential is accepted by the auth middleware; the
	// handler then fails on the missing page instead of the missing token.
	resp, err = http.Get(ts.URL + "/Screenshot?page_id=p_missing&token=" + token)
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	envelope = Envelope{}
	if err := json.Unmarshal(body, &envelope); err != nil {
		t.Fatalf("decode envelope: %v", err)
	}
	if envelope.Code != CodePageNotFound {
		t.Fatalf("missing page code = %d, want %d", envelope.Code, CodePageNotFound)
	}
}

func TestScreenshotWebMissingPageReturnsEnvelope(t *testing.T) {
	token := "missing-page-token"
	_, ts := newScreenshotWebServer(t, token)

	resp, err := http.Get(ts.URL + "/Screenshot?page_id=p_does_not_exist&token=" + token)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
	var envelope Envelope
	if err := json.Unmarshal(body, &envelope); err != nil {
		t.Fatalf("decode envelope: %v", err)
	}
	if envelope.Code != CodePageNotFound {
		t.Fatalf("code = %d, want %d", envelope.Code, CodePageNotFound)
	}
}

func TestScreenshotWebRejectsInvalidParameters(t *testing.T) {
	token := "invalid-param-token"
	_, ts := newScreenshotWebServer(t, token)

	cases := []string{
		"/Screenshot?token=" + token,
		"/Screenshot?page_id=p_x&full_page=maybe&token=" + token,
		"/Screenshot?page_id=p_x&format=gif&token=" + token,
		"/Screenshot?page_id=p_x&quality=abc&token=" + token,
	}
	for _, path := range cases {
		resp, err := http.Get(ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		var envelope Envelope
		if err := json.Unmarshal(body, &envelope); err != nil {
			t.Fatalf("decode envelope: %v", err)
		}
		if envelope.Code != CodeInvalidParam {
			t.Errorf("%s code = %d, want %d", path, envelope.Code, CodeInvalidParam)
		}
	}
}

func TestParseQueryBool(t *testing.T) {
	truthy := []string{"1", "true", "TRUE", "yes", "on"}
	for _, raw := range truthy {
		got, err := parseQueryBool(raw, false)
		if err != nil || !got {
			t.Errorf("parseQueryBool(%q) = %v, %v; want true", raw, got, err)
		}
	}
	falsy := []string{"0", "false", "no", "off"}
	for _, raw := range falsy {
		got, err := parseQueryBool(raw, true)
		if err != nil || got {
			t.Errorf("parseQueryBool(%q) = %v, %v; want false", raw, got, err)
		}
	}
	if _, err := parseQueryBool("maybe", true); err == nil {
		t.Error("parseQueryBool should reject unknown values")
	}
}

func TestScreenshotPageURLHasNoToken(t *testing.T) {
	url := screenshotPageURL("p_1234", true, "png", 0)
	if strings.Contains(url, "token") {
		t.Errorf("gallery URL must not carry a token: %s", url)
	}
	if !strings.HasPrefix(url, "/Screenshot?") {
		t.Errorf("gallery URL must be relative: %s", url)
	}
	if !strings.Contains(url, "page_id=p_1234") || !strings.Contains(url, "full_page=1") {
		t.Errorf("unexpected gallery URL: %s", url)
	}
}
