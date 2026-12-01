package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"
)

//go:embed web
var files embed.FS

var loginPage = template.Must(template.ParseFS(files, "web/login.html"))

const (
	sessionLife = 12 * time.Hour
	cookieName  = "homeserver_session"
)

type loginSession struct {
	ctx  context.Context
	stop context.CancelFunc
	csrf string
}

type app struct {
	ctx     context.Context
	cfg     config
	host    *sshHost
	store   *store
	metrics metrics

	authMu       sync.Mutex
	sessions     map[string]*loginSession
	loginCredits float64
	lastLogin    time.Time

	runMu    sync.Mutex
	draining bool
	runGroup sync.WaitGroup
}

func newApp(ctx context.Context, cfg config, host *sshHost, store *store) *app {
	return &app{
		ctx: ctx, cfg: cfg, host: host, store: store,
		metrics:  metrics{refresh: make(chan struct{}, 1), storageRefresh: make(chan struct{}, 1)},
		sessions: make(map[string]*loginSession), loginCredits: 6, lastLogin: time.Now(),
	}
}

func logHostError(operation string, err error) {
	log.Printf("SSH %s: %v", operation, err)
}

func (a *app) routes() http.Handler {
	mux := http.NewServeMux()
	assets, _ := fs.Sub(files, "web")
	mux.Handle("GET /assets/", http.StripPrefix("/assets/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/")
		if name == "" || strings.HasSuffix(name, "/") || name == "login.html" || name == "app.html" {
			http.NotFound(w, r)
			return
		}
		if !strings.HasPrefix(name, "vendor/") {
			w.Header().Set("Cache-Control", "no-cache")
		}
		http.ServeFileFS(w, r, assets, name)
	})))
	mux.HandleFunc("GET /{$}", a.page)
	mux.HandleFunc("GET /scripts", a.page)
	mux.HandleFunc("GET /scripts/runs/{id}", a.page)
	mux.HandleFunc("GET /terminal", a.page)
	mux.HandleFunc("POST /login", a.login)
	mux.HandleFunc("GET /api/session", a.api(func(w http.ResponseWriter, r *http.Request, s *loginSession) {
		sendJSON(w, http.StatusOK, map[string]string{"csrf": s.csrf, "host": a.cfg.hostLabel, "user": a.cfg.sshUser})
	}))
	mux.HandleFunc("POST /api/logout", a.api(a.logout))
	mux.HandleFunc("GET /api/metrics", a.api(func(w http.ResponseWriter, r *http.Request, s *loginSession) {
		sendJSON(w, http.StatusOK, a.metrics.view())
	}))
	mux.HandleFunc("POST /api/metrics/refresh", a.api(func(w http.ResponseWriter, r *http.Request, s *loginSession) {
		for _, refresh := range []chan struct{}{a.metrics.refresh, a.metrics.storageRefresh} {
			select {
			case refresh <- struct{}{}:
			default:
			}
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	mux.HandleFunc("GET /api/actions", a.api(func(w http.ResponseWriter, r *http.Request, s *loginSession) {
		sendJSON(w, http.StatusOK, a.store.listActions())
	}))
	mux.HandleFunc("POST /api/actions", a.api(a.saveAction))
	mux.HandleFunc("GET /api/actions/{id}", a.api(func(w http.ResponseWriter, r *http.Request, s *loginSession) {
		item, err := a.store.getAction(r.PathValue("id"))
		if err != nil {
			storeError(w, err)
			return
		}
		sendJSON(w, http.StatusOK, item)
	}))
	mux.HandleFunc("PUT /api/actions/{id}", a.api(a.saveAction))
	mux.HandleFunc("DELETE /api/actions/{id}", a.api(func(w http.ResponseWriter, r *http.Request, s *loginSession) {
		if _, err := a.store.changeAction(r.PathValue("id"), nil); err != nil {
			storeError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.HandleFunc("POST /api/actions/{id}/run", a.api(a.startRun))
	mux.HandleFunc("GET /api/runs", a.api(func(w http.ResponseWriter, r *http.Request, s *loginSession) {
		sendJSON(w, http.StatusOK, a.store.listRuns())
	}))
	mux.HandleFunc("GET /api/runs/{id}", a.api(func(w http.ResponseWriter, r *http.Request, s *loginSession) {
		info, err := a.store.getRun(r.PathValue("id"))
		if err != nil {
			storeError(w, err)
			return
		}
		sendJSON(w, http.StatusOK, info)
	}))
	mux.HandleFunc("GET /api/runs/{id}/events", a.api(a.runEvents))
	mux.HandleFunc("GET /api/terminal", a.api(a.terminal))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		// A same-origin login form must retain its Origin header in Chromium.
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; connect-src 'self' "+a.websocketOrigin()+"; style-src 'self' 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'; object-src 'none'")
		if !strings.HasPrefix(r.URL.Path, "/assets/") {
			w.Header().Set("Cache-Control", "no-store")
		}
		mux.ServeHTTP(w, r)
	})
}

func (a *app) websocketOrigin() string {
	if a.cfg.secureCookies {
		return "wss:" + strings.TrimPrefix(a.cfg.origin, "https:")
	}
	return "ws:" + strings.TrimPrefix(a.cfg.origin, "http:")
}

func (a *app) session(r *http.Request) *loginSession {
	cookie, err := r.Cookie(cookieName)
	if err != nil {
		return nil
	}
	a.authMu.Lock()
	defer a.authMu.Unlock()
	s := a.sessions[cookie.Value]
	if s == nil || s.ctx.Err() != nil {
		return nil
	}
	return s
}

func (a *app) cookie(value string, maxAge int) *http.Cookie {
	return &http.Cookie{
		Name: cookieName, Value: value, Path: "/", MaxAge: maxAge,
		HttpOnly: true, Secure: a.cfg.secureCookies, SameSite: http.SameSiteStrictMode,
	}
}

func (a *app) page(w http.ResponseWriter, r *http.Request) {
	if a.session(r) == nil {
		a.renderLogin(w, http.StatusOK, "", r.URL.Path)
		return
	}
	body, _ := files.ReadFile("web/app.html")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(body)
}

func (a *app) renderLogin(w http.ResponseWriter, status int, message, next string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = loginPage.Execute(w, struct{ Error, Next, Host string }{message, next, a.cfg.hostLabel})
}

func safeNext(next string) string {
	switch {
	case next == "/scripts", next == "/terminal":
		return next
	case strings.HasPrefix(next, "/scripts/runs/"):
		id := strings.TrimPrefix(next, "/scripts/runs/")
		if len(id) == 32 && strings.IndexFunc(id, func(r rune) bool {
			return !strings.ContainsRune("0123456789abcdef", r)
		}) == -1 {
			return next
		}
	}
	return "/"
}

func (a *app) allowLogin() bool {
	a.authMu.Lock()
	defer a.authMu.Unlock()
	now := time.Now()
	a.loginCredits = min(6, a.loginCredits+now.Sub(a.lastLogin).Seconds()/5)
	a.lastLogin = now
	if a.loginCredits < 1 {
		return false
	}
	a.loginCredits--
	return true
}

func (a *app) login(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Origin") != a.cfg.origin {
		a.renderLogin(w, http.StatusForbidden, "Open the dashboard at its configured address to sign in.", "/")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if err := r.ParseForm(); err != nil {
		a.renderLogin(w, http.StatusBadRequest, "Could not read the sign-in form.", "/")
		return
	}
	next := safeNext(r.PostForm.Get("next"))
	if !a.allowLogin() {
		w.Header().Set("Retry-After", "5")
		a.renderLogin(w, http.StatusTooManyRequests, "Too many sign-in attempts. Try again in a few seconds.", next)
		return
	}
	password := r.PostForm.Get("password")
	if len(password) > 72 || bcrypt.CompareHashAndPassword([]byte(a.cfg.passwordHash), []byte(password)) != nil {
		a.renderLogin(w, http.StatusUnauthorized, "Incorrect password.", next)
		return
	}
	if previous := a.session(r); previous != nil {
		previous.stop()
	}
	token := randomID(32)
	ctx, stop := context.WithTimeout(a.ctx, sessionLife)
	s := &loginSession{ctx: ctx, stop: stop, csrf: randomID(32)}
	a.authMu.Lock()
	a.sessions[token] = s
	a.authMu.Unlock()
	context.AfterFunc(ctx, func() {
		a.authMu.Lock()
		delete(a.sessions, token)
		a.authMu.Unlock()
	})
	http.SetCookie(w, a.cookie(token, int(sessionLife.Seconds())))
	http.Redirect(w, r, next, http.StatusSeeOther)
}

type authenticatedHandler func(http.ResponseWriter, *http.Request, *loginSession)

func (a *app) api(handler authenticatedHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s := a.session(r)
		if s == nil {
			apiError(w, http.StatusUnauthorized, "Sign in to continue.")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead &&
			(r.Header.Get("Origin") != a.cfg.origin || r.Header.Get("X-CSRF-Token") != s.csrf) {
			apiError(w, http.StatusForbidden, "Request verification failed. Reload the page and try again.")
			return
		}
		handler(w, r, s)
	}
}

func (a *app) logout(w http.ResponseWriter, r *http.Request, s *loginSession) {
	s.stop()
	http.SetCookie(w, a.cookie("", -1))
	w.WriteHeader(http.StatusNoContent)
}

func sendJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func apiError(w http.ResponseWriter, status int, message string) {
	sendJSON(w, status, map[string]string{"error": message})
}

func storeError(w http.ResponseWriter, err error) {
	if errors.Is(err, errNotFound) {
		apiError(w, http.StatusNotFound, "This item could not be found.")
		return
	}
	log.Printf("Data store: %v", err)
	apiError(w, http.StatusInternalServerError, "Could not save dashboard data.")
}

func (a *app) saveAction(w http.ResponseWriter, r *http.Request, s *loginSession) {
	var item action
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, int64(maxScriptBytes*2)))
	if err := decoder.Decode(&item); err != nil || decoder.Decode(new(any)) != io.EOF {
		apiError(w, http.StatusBadRequest, "Could not read the action. Script files must be 512 KiB or smaller.")
		return
	}
	item.Name = strings.TrimSpace(item.Name)
	item.Description = strings.TrimSpace(item.Description)
	var validation string
	switch {
	case item.Name == "" || utf8.RuneCountInString(item.Name) > 80:
		validation = "Enter an action name of 1 to 80 characters."
	case utf8.RuneCountInString(item.Description) > 300:
		validation = "Use 300 characters or fewer for the description."
	case item.Source == "path":
		if !strings.HasPrefix(item.Path, "/") || !strings.HasSuffix(item.Path, ".sh") ||
			strings.ContainsAny(item.Path, "\x00\r\n") || len(item.Path) > 4096 {
			validation = "Enter an absolute path to a .sh file on the host."
		}
		item.Contents = nil
	case item.Source == "content":
		if len(item.Contents) == 0 || len(item.Contents) > maxScriptBytes {
			validation = "Enter script contents of 1 byte to 512 KiB."
		}
		item.Path = ""
	default:
		validation = "Choose a script source."
	}
	if validation != "" {
		apiError(w, http.StatusBadRequest, validation)
		return
	}
	item, err := a.store.changeAction(r.PathValue("id"), &item)
	if err != nil {
		storeError(w, err)
		return
	}
	sendJSON(w, http.StatusOK, item)
}

func (a *app) startRun(w http.ResponseWriter, r *http.Request, s *loginSession) {
	a.runMu.Lock()
	if a.draining || a.ctx.Err() != nil {
		a.runMu.Unlock()
		apiError(w, http.StatusServiceUnavailable, "The dashboard is shutting down.")
		return
	}
	info, item, err := a.store.start(r.PathValue("id"))
	if item != nil {
		a.runGroup.Add(1)
		go func() {
			defer a.runGroup.Done()
			a.executeRun(*item, info.ID)
		}()
	}
	a.runMu.Unlock()
	if err != nil {
		storeError(w, err)
		return
	}
	status := http.StatusOK
	if item != nil {
		status = http.StatusAccepted
	}
	sendJSON(w, status, info)
}

func (a *app) waitRuns() {
	a.runMu.Lock()
	a.draining = true
	a.runMu.Unlock()
	a.runGroup.Wait()
}

func (a *app) runEvents(w http.ResponseWriter, r *http.Request, s *loginSession) {
	id := r.PathValue("id")
	stdout, stderr := int64(0), int64(0)
	if before, after, ok := strings.Cut(r.Header.Get("Last-Event-ID"), ":"); ok {
		stdout, _ = strconv.ParseInt(before, 10, 64)
		stderr, _ = strconv.ParseInt(after, 10, 64)
	}
	update, changed, err := a.store.runDelta(id, stdout, stderr)
	if err != nil {
		storeError(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache, no-store, no-transform")
	w.Header().Set("X-Accel-Buffering", "no")
	controller := http.NewResponseController(w)
	heartbeat := time.NewTicker(12 * time.Second)
	defer heartbeat.Stop()
	for {
		data, err := json.Marshal(update)
		if err != nil {
			return
		}
		stdout = update.Stdout.Offset + int64(len(update.Stdout.Data))
		stderr = update.Stderr.Offset + int64(len(update.Stderr.Data))
		_ = controller.SetWriteDeadline(time.Now().Add(10 * time.Second))
		_, err = fmt.Fprintf(w, "id: %d:%d\ndata: %s\n\n", stdout, stderr, data)
		if err != nil || controller.Flush() != nil || update.Status != "running" {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-s.ctx.Done():
			return
		case <-heartbeat.C:
		case <-changed:
		}
		update, changed, err = a.store.runDelta(id, stdout, stderr)
		if err != nil {
			return
		}
	}
}
