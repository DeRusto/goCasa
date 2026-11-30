package app_test

import (
	"context"
	"html"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DeRusto/goCasa/internal/apptest"
)

func TestExpiredUnlockInterruptsImmichConnect(t *testing.T) {
	t.Parallel()
	h := apptest.New(t)
	setup(t, h)
	f := newImmich(t)
	form := url.Values{"url": {f.URL}, "key": {immichKey}}
	h.Clock.Advance(5 * time.Minute)

	body := postFrom(t, h, "/settings", "/settings/immich", form)
	if !strings.Contains(body, lockPage) {
		t.Fatal("expired Immich connect did not require the Admin's PIN")
	}
	if !strings.Contains(body, "Immich was not connected") || strings.Contains(body, immichKey) {
		t.Error("PIN screen did not safely explain that the Immich save was interrupted")
	}
	returnTo := regexp.MustCompile(`name="next" value="([^"]+)"`).FindStringSubmatch(body)
	if len(returnTo) != 2 {
		t.Fatal("PIN screen did not include a return destination")
	}
	pinForm := url.Values{"member_id": {"1"}, "next": {html.UnescapeString(returnTo[1])}, "pin": {"0000"}}
	code, body := h.Post(t, "/lock", pinForm)
	if code != http.StatusUnauthorized {
		t.Fatalf("wrong PIN = %d, want 401", code)
	}
	if !strings.Contains(body, "Immich was not connected") {
		t.Error("wrong PIN screen did not keep the retry notice")
	}
	if _, body := h.Get(t, "/settings"); !strings.Contains(body, lockPage) {
		t.Fatal("wrong PIN let the device reach Settings")
	}
	pinForm.Set("pin", "1234")
	if _, body := h.Post(t, "/lock", pinForm); !strings.Contains(body, "<h1>Settings</h1>") || !strings.Contains(body, "Immich was not connected") {
		t.Fatal("correct PIN did not reopen Settings with the retry notice")
	}
	if _, body := h.Get(t, "/settings"); !strings.Contains(body, "<h1>Settings</h1>") {
		t.Fatal("Settings reload asked for the PIN again")
	}
	if got := immichRows(t, h); got != 0 || f.connectChecks() != 0 {
		t.Fatalf("unlock replayed the interrupted write: %d Immich connections in %d attempts", got, f.connectChecks())
	}
	if _, body := h.Post(t, "/settings/immich", form); !strings.Contains(body, "Connected to ") {
		t.Fatal("retry did not connect Immich")
	}
	if got := immichRows(t, h); got != 1 || f.connectChecks() != 1 {
		t.Fatalf("retry made %d Immich connections in %d attempts", got, f.connectChecks())
	}
	if _, body := h.Get(t, "/settings"); !strings.Contains(body, "Connected to ") {
		t.Fatal("configured installation did not retain its settings on reload")
	}
}

func immichRows(t *testing.T, h *apptest.Harness) int {
	t.Helper()
	var n int
	if err := h.App.DB.QueryRow("SELECT count(*) FROM integrations WHERE type = 'immich'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestValidPINReportsWhenUnlockCookieCannotBeSent(t *testing.T) {
	t.Parallel()
	h := apptest.New(t, func(o *apptest.Setup) { o.Config.BaseURL.Scheme = "https" })
	https := httptest.NewTLSServer(h.App.Handler())
	t.Cleanup(https.Close)
	secure := *h
	secure.Server = https
	secure.Client = https.Client()
	secure.Client.Jar = h.Client.Jar
	setup(t, &secure)
	f := newImmich(t)
	secure.Post(t, "/settings/immich", url.Values{"url": {f.URL}, "key": {immichKey}})

	// The configured public URL is HTTPS, but the browser now uses plain HTTP
	// from the LAN and cannot send a Secure session cookie. Use a host name
	// outside the cookie jar's localhost exception, with loopback transport.
	direct := h.Device()
	local, err := url.Parse(h.Server.URL)
	if err != nil {
		t.Fatal(err)
	}
	transport := &http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, local.Host)
	}}
	t.Cleanup(transport.CloseIdleConnections)
	direct.Client.Transport = transport
	direct.Server = &httptest.Server{URL: "http://gocasa.test"}
	code, body := unlock(t, direct, 1, "1234")
	if code != http.StatusForbidden || strings.Contains(body, lockPage) || !strings.Contains(body, "https://gocasa.test/lock") {
		t.Fatalf("correct PIN with an unavailable unlock cookie returned %d, repeated PIN prompt: %t", code, strings.Contains(body, lockPage))
	}
	secure.Post(t, "/lock/now", nil)
	if _, body := unlock(t, &secure, 1, "1234"); !strings.Contains(body, "Connected to ") {
		t.Fatal("original PIN did not reopen the configured installation over HTTPS")
	}
}
