package app_test

import (
	"bytes"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DeRusto/goCasa/internal/apptest"
)

func logTo(out *bytes.Buffer, level slog.Level) apptest.Option {
	return func(o *apptest.Setup) {
		o.Logger = slog.New(slog.NewJSONHandler(out, &slog.HandlerOptions{Level: level}))
	}
}

func TestAccessLog(t *testing.T) {
	for _, level := range []slog.Level{slog.LevelDebug, slog.LevelInfo} {
		t.Run(level.String(), func(t *testing.T) {
			var out bytes.Buffer
			h := apptest.New(t, logTo(&out, level))
			for _, path := range []string{"/healthz", "/static/app.css", "/events/stream"} {
				out.Reset()
				// An unsafe cross-site request finishes even for the SSE route.
				r := httptest.NewRequest(http.MethodPost, path, nil)
				r.Header.Set("Sec-Fetch-Site", "cross-site")
				h.App.Handler().ServeHTTP(httptest.NewRecorder(), r)
				if got := strings.Contains(out.String(), "http request"); got != (level == slog.LevelDebug) {
					t.Errorf("%s at %s: %s", path, level, &out)
				}
			}
			out.Reset()
			h.App.Handler().ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/healthz?token=query-secret", nil))
			if strings.Contains(out.String(), "query-secret") || (level == slog.LevelDebug &&
				!strings.Contains(out.String(), `"path":"/healthz","status":200,"bytes":3`)) {
				t.Fatalf("healthy request: %s", &out)
			}
			h.App.DB.Close()
			if level == slog.LevelInfo {
				out.Reset()
				h.App.Handler().ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/healthz", nil))
				if strings.Contains(out.String(), "http request") {
					t.Fatalf("health probe generated an access log at info: %s", &out)
				}
			}
			out.Reset()
			h.App.Handler().ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/settings", nil))
			if !strings.Contains(out.String(), `"level":"WARN","msg":"http request"`) ||
				!strings.Contains(out.String(), `"status":500`) {
				t.Fatalf("failed request: %s", &out)
			}
		})
	}
}

func TestOperationalLogsRedactCredentials(t *testing.T) {
	const wrongPIN = "830179"
	var out bytes.Buffer
	g := newGoogle(t)
	h := googleHousehold(t, g, logTo(&out, slog.LevelDebug))
	post(t, h, "/integrations/google/connect", nil)
	g.mu.Lock()
	g.echoRefreshError = true
	g.mu.Unlock()

	var fail atomic.Bool
	immich := newImmich(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !fail.Load() {
			immich.serve(w, r)
			return
		}
		conn, rw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		fmt.Fprintf(rw, "HTTP/1.1 503 %s\r\nContent-Length: 0\r\nConnection: close\r\n\r\n", r.Header.Get("x-api-key"))
		rw.Flush()
	}))
	defer upstream.Close()
	post(t, h, "/settings/immich", url.Values{"url": {upstream.URL}, "key": {immichKey}})
	fail.Store(true)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/pin", strings.NewReader(`{"memberId":1,"pin":"`+wrongPIN+`"}`))
	res := httptest.NewRecorder()
	h.App.Handler().ServeHTTP(res, req)
	if !strings.Contains(res.Body.String(), `"result":"no"`) {
		t.Fatalf("PIN check did not fail: %s", res.Body.String())
	}
	h.Clock.Advance(time.Hour) // Immich re-lists hourly.
	h.RunDue()
	logs := out.String()
	for _, secret := range []string{wrongPIN, immichKey, "refresh-sub-alice-1"} {
		if strings.Contains(logs, secret) {
			t.Error("logs contain a credential")
		}
	}
	for _, message := range []string{
		`"msg":"wrong Admin PIN"`,
		`"msg":"integration sync failed","component":"immich"`,
		`"msg":"integration sync failed","component":"google"`,
		`"error":"upstream HTTP status 503"`,
		`"error":"upstream HTTP status 400"`,
	} {
		if !strings.Contains(logs, message) {
			t.Errorf("missing expected log field %s", message)
		}
	}
}
