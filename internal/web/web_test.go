package web

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"node.local/node/internal/actions"
	"node.local/node/internal/auth"
	"node.local/node/internal/config"
	"node.local/node/internal/host"
	"node.local/node/internal/store"
)

func TestAdminAuthenticationAndCapabilityBoundaries(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dir := t.TempDir()
	c, err := config.Load("")
	if err != nil {
		t.Fatal(err)
	}
	c.HostSocket = ""
	c.DockerSocket = ""
	c.Auth.PasswordHashFile = filepath.Join(dir, "hash")
	hash, err := auth.NewHash("test-administrator-secret")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(c.Auth.PasswordHashFile, []byte(hash), 0600); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	security, err := auth.Open(c, db)
	if err != nil {
		t.Fatal(err)
	}
	actionsSvc, err := actions.Open(ctx, c, db)
	if err != nil {
		t.Fatal(err)
	}
	handler := New(c, db, security, host.NewMonitor(c, db), actionsSvc, fstest.MapFS{"index.html": {Data: []byte("static login shell")}}).Handler()
	request := func(method, path, origin, csrf string, cookie *http.Cookie, body io.Reader) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, body)
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		if csrf != "" {
			r.Header.Set("X-CSRF-Token", csrf)
		}
		if body != nil {
			r.Header.Set("Content-Type", "application/json")
		}
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	for _, route := range []string{"metrics", "metrics/live", "metrics/history?range=1h", "containers", "actions/shortcuts", "actions/runs", "terminal/hosts", "terminal/connect", "audit", "settings"} {
		w := request("GET", "/api/v1/"+route, "", "", nil, nil)
		if w.Code != 401 || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("unauthenticated request reached %s: %d", route, w.Code)
		}
	}
	body := `{"user":"admin","password":"test-administrator-secret"}`
	if w := request("POST", "/api/v1/auth/login", "https://other.example", "", nil, strings.NewReader(body)); w.Code == 200 {
		t.Fatal("foreign-origin sign-in succeeded")
	}
	w := request("POST", "/api/v1/auth/login", c.Origin, "", nil, strings.NewReader(body))
	if w.Code != 200 {
		t.Fatalf("valid login failed: %d %s", w.Code, w.Body.String())
	}
	var id auth.Identity
	if err := json.NewDecoder(w.Body).Decode(&id); err != nil {
		t.Fatal(err)
	}
	cookie := w.Result().Cookies()[0]
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode {
		t.Fatal("insecure session cookie flags")
	}
	if w := request("GET", "/api/v1/metrics", "", "", cookie, nil); w.Code != 200 {
		t.Fatalf("authorized metrics: %d", w.Code)
	}
	changed := c
	changed.Auth.User = "new-admin"
	reconfigured, err := auth.Open(changed, db)
	if err != nil {
		t.Fatal(err)
	}
	replay := httptest.NewRequest("GET", "/api/v1/metrics", nil)
	replay.AddCookie(cookie)
	if _, err := reconfigured.Identify(replay); err == nil {
		t.Fatal("session survived a change to the configured administrator credential")
	}

	for _, route := range []string{"actions/shortcuts", "terminal/hosts"} {
		if w := request("GET", "/api/v1/"+route, "", "", cookie, nil); w.Code != 403 {
			t.Fatalf("disabled capability reachable: %s %d", route, w.Code)
		}
	}
	for _, credentials := range []struct{ origin, csrf string }{{c.Origin, ""}, {"https://other.example", id.CSRF}} {
		if w := request("POST", "/api/v1/auth/logout", credentials.origin, credentials.csrf, cookie, nil); w.Code != 403 {
			t.Fatalf("unsafe logout accepted: %d", w.Code)
		}
	}
	if w := request("POST", "/api/v1/auth/logout", c.Origin, id.CSRF, cookie, nil); w.Code != 200 {
		t.Fatalf("valid logout: %d", w.Code)
	}
	if w := request("GET", "/api/v1/metrics", "", "", cookie, nil); w.Code != 401 {
		t.Fatal("revoked session still usable")
	}
}
