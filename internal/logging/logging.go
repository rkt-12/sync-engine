// Package logging configures the process-wide structured logger (log/slog)
// and provides the HTTP access-log middleware.
//
// Code elsewhere logs through slog's default logger with key/value
// attributes (document_id, client_id, seq, ...), and main installs the
// configured logger once with slog.SetDefault. Keeping the configuration
// here means every line the server writes has the same shape, whether it
// comes from the room, the REST API or the HTTP layer.
package logging

import (
	"bufio"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"
)

// New builds a logger writing to w. level is one of debug, info, warn,
// error (case-insensitive); format is "json" or "text".
func New(w io.Writer, level, format string) (*slog.Logger, error) {
	var lvl slog.Level
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "", "info":
		lvl = slog.LevelInfo
	case "debug":
		lvl = slog.LevelDebug
	case "warn", "warning":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	default:
		return nil, fmt.Errorf("logging: unknown level %q (want debug, info, warn or error)", level)
	}

	opts := &slog.HandlerOptions{Level: lvl}
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "", "text":
		return slog.New(slog.NewTextHandler(w, opts)), nil
	case "json":
		return slog.New(slog.NewJSONHandler(w, opts)), nil
	default:
		return nil, fmt.Errorf("logging: unknown format %q (want text or json)", format)
	}
}

// statusRecorder remembers the status code a handler wrote. It must keep
// http.Hijacker working: a WebSocket upgrade hijacks the connection, and a
// wrapper that hides that breaks every WebSocket on the server.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h, ok := r.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, fmt.Errorf("logging: underlying ResponseWriter does not support hijacking")
	}
	r.status = http.StatusSwitchingProtocols
	return h.Hijack()
}

func (r *statusRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Observer is told about every finished request; route is the matched mux
// pattern ("" if none matched). The metrics package provides one.
type Observer func(method, route string, status int, d time.Duration)

// AccessLog logs one line per HTTP request: method, path, status, duration,
// and passes the same facts to observe (which may be nil). Routine probes
// (/healthz, /metrics) log at debug level so they do not drown real
// traffic. A WebSocket's duration is the length of the whole connection.
func AccessLog(next http.Handler, observe Observer) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		r, route := withRouteSlot(r)
		next.ServeHTTP(rec, r)
		elapsed := time.Since(start)

		// *route is the pattern a logging.Mux matched; "" if none did.
		if observe != nil {
			observe(r.Method, *route, rec.status, elapsed)
		}

		level := slog.LevelInfo
		if r.URL.Path == "/healthz" || r.URL.Path == "/metrics" {
			level = slog.LevelDebug
		}
		slog.Log(r.Context(), level, "http request",
			"method", r.Method,
			"path", r.URL.Path,
			"status", rec.status,
			"duration_ms", float64(elapsed.Microseconds())/1000,
		)
	})
}
