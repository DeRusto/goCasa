package app

import (
	"log/slog"
	"net/http"
	"strings"
	"time"
)

type responseLog struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (w *responseLog) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *responseLog) WriteHeader(status int) {
	if w.status == 0 && (status >= 200 || status == http.StatusSwitchingProtocols) {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *responseLog) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(p)
	w.bytes += int64(n)
	return n, err
}

func (w *responseLog) FlushError() error {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (a *App) accessLog(next http.Handler) http.Handler {
	log := a.Log.With("component", "http")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		path := r.URL.EscapedPath()
		quiet := r.URL.Path == "/healthz" || r.URL.Path == "/events/stream" || strings.HasPrefix(r.URL.Path, "/static/")
		if quiet && !log.Enabled(ctx, slog.LevelDebug) {
			next.ServeHTTP(w, r)
			return
		}
		started := time.Now()
		res := &responseLog{ResponseWriter: w}
		next.ServeHTTP(res, r)
		status := res.status
		if status == 0 {
			status = http.StatusOK
		}
		level := slog.LevelDebug
		if status >= 500 {
			level = slog.LevelWarn
		}
		log.Log(ctx, level, "http request", "method", r.Method, "path", path,
			"status", status, "bytes", res.bytes, "duration_ms", time.Since(started).Milliseconds())
	})
}
