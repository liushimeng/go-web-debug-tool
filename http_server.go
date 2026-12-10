package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"
)

// Envelope is the unified response wrapper.
type Envelope struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

// WriteOK marshals a code=0 envelope.
func WriteOK(w http.ResponseWriter, data any) {
	writeEnvelope(w, http.StatusOK, Envelope{Code: CodeOK, Message: "ok", Data: data})
}

// WriteErr marshals an error envelope using the given code+message.
// HTTP status is always 200 — callers read the envelope code.
func WriteErr(w http.ResponseWriter, code int, msg string) {
	writeEnvelope(w, http.StatusOK, Envelope{Code: code, Message: msg})
}

func writeEnvelope(w http.ResponseWriter, status int, e Envelope) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(e)
}

// HTTPServer ties config + page_manager to a net/http mux.
type HTTPServer struct {
	cfg    *Config
	logger *Logger
	pm     *PageManager
	srv    *http.Server
}

// NewHTTPServer wires up handlers and middleware.
func NewHTTPServer(cfg *Config, logger *Logger, pm *PageManager) *HTTPServer {
	s := &HTTPServer{cfg: cfg, logger: logger, pm: pm}
	if cfg.RecordingDir != "" {
		recorders.dir = cfg.RecordingDir
	}
	mux := http.NewServeMux()
	mux.Handle("/NewChromePage", s.wrap(NewPageHandler(s)))
	mux.Handle("/ControlChromePage", s.wrap(ControlPageHandler(s)))
	mux.Handle("/LookChromePageInfo", s.wrap(LookPageHandler(s)))
	mux.Handle("/CloseChromePage", s.wrap(ClosePageHandler(s)))
	mux.Handle("/ListChromePages", s.wrap(ListPagesHandler(s)))
	mux.Handle("/BatchEval", s.wrap(BatchEvalHandler(s)))
	// Browser facing screenshot endpoints. They are deliberately kept out of
	// the CORS aware wrapper: a plain <img> or a browser address bar must not
	// be able to pull screenshots cross origin.
	mux.Handle("/Screenshot", s.wrapWeb(ScreenshotWebHandler(s)))
	mux.Handle("/Screenshots", s.wrapWeb(ScreenshotsGalleryHandler(s)))

	addr := net.JoinHostPort(cfg.ListenHost, fmt.Sprintf("%d", cfg.ListenPort))
	s.srv = &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	return s
}

// Start blocks; returns when the underlying server exits.
func (s *HTTPServer) Start() error {
	s.logger.Infof("listening on http://%s", s.srv.Addr)
	err := s.srv.ListenAndServe()
	if err != nil && err != http.ErrServerClosed {
		return err
	}
	return nil
}

// Shutdown initiates a graceful HTTP shutdown.
func (s *HTTPServer) Shutdown(ctx context.Context) error {
	return s.srv.Shutdown(ctx)
}

// wrap composes CORS → auth → request-log → recover around a handler.
func (s *HTTPServer) wrap(h http.HandlerFunc) http.Handler {
	return s.corsMiddleware(s.authMiddleware(s.logMiddleware(recoverMiddleware(h))))
}

// wrapWeb composes web-auth → request-log → recover around a handler.
//
// The browser facing GET endpoints skip the CORS middleware on purpose: they
// return image bytes and an HTML gallery that must only be reachable from the
// loopback origin, never from a third party page.
func (s *HTTPServer) wrapWeb(h http.HandlerFunc) http.Handler {
	return s.webAuthMiddleware(s.logMiddleware(recoverMiddleware(h)))
}

// webAuthMiddleware authenticates the browser facing endpoints.
//
// The regular header based tokens keep working; a query parameter and a
// SameSite=Strict session cookie are accepted as well because a browser
// cannot attach an Authorization header to a plain link or to an <img>
// request.
func (s *HTTPServer) webAuthMiddleware(next http.Handler) http.Handler {
	token := s.cfg.AuthToken
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if token == "" {
			next.ServeHTTP(w, r)
			return
		}
		if webRequestToken(r) != token {
			WriteErr(w, CodeUnauthorized, "unauthorized")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// recoverMiddleware catches panics and writes a 500 envelope.
func recoverMiddleware(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				WriteErr(w, CodeInternal, fmt.Sprintf("internal panic: %v", rec))
			}
		}()
		next.ServeHTTP(w, r)
	}
}

// ---- middleware -----------------------------------------------------------

func (s *HTTPServer) corsMiddleware(next http.Handler) http.Handler {
	allowed := s.cfg.AllowOrigins
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		ao := pickOrigin(allowed, origin)
		if ao != "" {
			w.Header().Set("Access-Control-Allow-Origin", ao)
			w.Header().Set("Vary", "Origin")
		}
		w.Header().Set("Access-Control-Allow-Methods", "POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-Auth-Token")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func pickOrigin(allowed []string, origin string) string {
	for _, a := range allowed {
		if a == "*" {
			if origin != "" {
				return origin
			}
			return "*"
		}
		if a == origin {
			return origin
		}
	}
	return ""
}

func (s *HTTPServer) authMiddleware(next http.Handler) http.Handler {
	token := s.cfg.AuthToken
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if token == "" {
			next.ServeHTTP(w, r)
			return
		}
		got := ""
		if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
			got = strings.TrimPrefix(h, "Bearer ")
		} else if x := r.Header.Get("X-Auth-Token"); x != "" {
			got = x
		}
		if got != token {
			WriteErr(w, CodeUnauthorized, "unauthorized")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// statusRecorder lets the log middleware see the envelope code that was set
// via WriteOK / WriteErr.
type statusRecorder struct {
	http.ResponseWriter
	captured []byte
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	// Only capture the first chunk (envelope JSON in one shot).
	if r.captured == nil {
		cp := make([]byte, len(b))
		copy(cp, b)
		r.captured = cp
	}
	return r.ResponseWriter.Write(b)
}

func (s *HTTPServer) logMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()

		// 接收请求：先记录一条"进入"日志（此时 handler 还未解析 body，
		// page_id/action 留空），帮助诊断挂起请求。
		s.logger.Infof("=> %s %s page_id=%q action=%q", r.Method, r.URL.Path, "", "")

		rec := &statusRecorder{ResponseWriter: w}
		next.ServeHTTP(rec, r)

		// 完成日志：此时 handler 已通过 annotate(r, pageID, action) 把字段写进
		// header（见 handler_*_pg.go 各入口），可以读到真实 page_id/action。
		latency := time.Since(start).Milliseconds()
		code := 0
		if rec.captured != nil {
			var env Envelope
			if err := json.Unmarshal(rec.captured, &env); err == nil {
				code = env.Code
			}
		}
		s.logger.Infof("<= %s %s page_id=%q action=%q latency_ms=%d code=%d",
			r.Method, r.URL.Path, r.Header.Get("X-Page-Id"), r.Header.Get("X-Action-Or-Info"), latency, code)
	})
}

// ---- helpers --------------------------------------------------------------

// decodeJSON reads r.Body as JSON into out; on failure writes a 1000 envelope
// and returns false.
func decodeJSON(w http.ResponseWriter, r *http.Request, out any) bool {
	if r.Method != http.MethodPost {
		WriteErr(w, CodeInvalidParam, "method must be POST")
		return false
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		WriteErr(w, CodeInvalidJSON, "invalid JSON body: "+err.Error())
		return false
	}
	return true
}

// stash page_id / action / info into request headers so logMiddleware can
// surface them. Handlers call this once they have parsed the body.
func annotate(r *http.Request, pageID, actionOrInfo string) {
	if pageID != "" {
		r.Header.Set("X-Page-Id", pageID)
	}
	if actionOrInfo != "" {
		r.Header.Set("X-Action-Or-Info", actionOrInfo)
	}
}
