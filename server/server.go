// Package server exposes the REST/SSE API for the web UI, the node protocol
// used by remote workers, and serves the embedded frontend.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"runtime/debug"
	"strings"
	"time"

	"github.com/novapixel1010/kyberforge/internal/dashpush"
	"github.com/novapixel1010/kyberforge/runner"
	"github.com/novapixel1010/kyberforge/runner/plugin"
	"github.com/novapixel1010/kyberforge/runner/plugins"
	"github.com/novapixel1010/kyberforge/store"
)

// Config holds server settings.
type Config struct {
	Addr      string
	DataDir   string
	CacheDir  string
	PublicURL string // optional URL nodes use to reach this server
	Image     string // container image shown in onboarding snippets
}

// Server wires the API to the store and runner.
type Server struct {
	Cfg      Config
	Store    *store.Store
	Sched    *runner.Scheduler
	Scanner  *runner.Scanner
	Registry *plugin.Registry
	Plugins  *plugins.Manager
	Builder  *BuildRunner
	DashPush *dashpush.Pusher
	staged   staged // extra outputs uploaded by network-mode nodes, awaiting their result call
	Log      *slog.Logger
	Hub      *Hub
	WebFS    fs.FS // may be nil when the frontend wasn't built
	Started  time.Time
}

// Handler builds the HTTP handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	s.routesUI(mux)
	s.routesNode(mux)
	s.routesRepos(mux)
	s.routesBuild(mux)
	s.routesIntegrations(mux)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, map[string]string{"status": "ok"}) })
	mux.Handle("/", s.frontend())
	return s.recoverer(s.logRequests(mux))
}

// ListenAndServe runs the HTTP server until ctx is cancelled.
func (s *Server) ListenAndServe(ctx context.Context) error {
	srv := &http.Server{Addr: s.Cfg.Addr, Handler: s.Handler(), ReadHeaderTimeout: 15 * time.Second,
		BaseContext: func(net.Listener) context.Context { return ctx }}
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	s.Log.Info("http server listening", "addr", s.Cfg.Addr)
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return srv.Shutdown(shutdownCtx)
	}
}

type statusWriter struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (w *statusWriter) WriteHeader(code int) { w.status = code; w.ResponseWriter.WriteHeader(code) }
func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = 200
	}
	n, err := w.ResponseWriter.Write(b)
	w.bytes += int64(n)
	return n, err
}
func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (s *Server) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w}
		next.ServeHTTP(sw, r)
		if !strings.HasPrefix(r.URL.Path, "/api/") {
			return
		}
		level := slog.LevelDebug
		if sw.status >= 500 {
			level = slog.LevelError
		} else if sw.status >= 400 && sw.status != 401 && sw.status != 409 {
			level = slog.LevelWarn
		}
		s.Log.Log(r.Context(), level, "http request", "method", r.Method, "path", r.URL.Path, "status", sw.status,
			"bytes", sw.bytes, "took", time.Since(start).Round(time.Millisecond), "remote", clientIP(r))
	})
}

func (s *Server) recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				if v == http.ErrAbortHandler {
					panic(v)
				}
				s.Log.Error("panic in handler", "path", r.URL.Path, "panic", v, "stack", string(debug.Stack()))
				writeError(w, 500, "internal server error")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func clientIP(r *http.Request) string {
	if xf := r.Header.Get("X-Forwarded-For"); xf != "" {
		ip, _, _ := strings.Cut(xf, ",")
		return strings.TrimSpace(ip)
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// APIError is the body of every non-2xx JSON response. "error" duplicates
// "message" for clients written against the original {"error": "..."} shape.
type APIError struct {
	Code    string `json:"code"`    // stable machine-readable code, e.g. "not_found"
	Message string `json:"message"` // human-readable reason
	Error   string `json:"error"`   // same as message (backward compatible)
	Status  int    `json:"status"`  // HTTP status code
}

// errorCodes maps HTTP statuses to default error codes.
var errorCodes = map[int]string{
	400: "bad_request", 401: "unauthorized", 403: "forbidden", 404: "not_found", 405: "method_not_allowed",
	409: "conflict", 413: "payload_too_large", 422: "unprocessable", 500: "internal", 502: "bad_gateway", 503: "unavailable",
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeErrorCode(w, status, "", msg)
}

// writeErrorCode writes an error with a specific code (defaults by status).
func writeErrorCode(w http.ResponseWriter, status int, code, msg string) {
	if code == "" {
		code = errorCodes[status]
		if code == "" {
			code = "error"
		}
	}
	writeJSON(w, status, APIError{Code: code, Message: msg, Error: msg, Status: status})
}

// writeStoreError maps store errors to HTTP status codes.
func (s *Server) writeStoreError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeError(w, 404, "not found")
	case errors.Is(err, store.ErrLeaseLost):
		writeErrorCode(w, 409, "lease_lost", err.Error())
	default:
		s.Log.Error("request failed", "err", err)
		writeError(w, 500, err.Error())
	}
}

func readJSON(r *http.Request, v any) error {
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 4<<20))
	if err := dec.Decode(v); err != nil {
		return errors.New("invalid JSON body: " + err.Error())
	}
	return nil
}
