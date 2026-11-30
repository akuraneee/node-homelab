package web

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"node.local/node/internal/actions"
	"node.local/node/internal/auth"
	"node.local/node/internal/config"
	"node.local/node/internal/docker"
	"node.local/node/internal/host"
	"node.local/node/internal/store"
	"node.local/node/internal/terminal"
)

type attempt struct {
	at    time.Time
	count int
}
type limiter struct {
	mu    sync.Mutex
	items map[string]attempt
}

func (l *limiter) allow(key string, maximum int, window time.Duration) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if len(l.items) > 2048 {
		for id, v := range l.items {
			if now.Sub(v.at) > time.Minute {
				delete(l.items, id)
			}
		}
		if len(l.items) > 2048 {
			return false
		}
	}
	a := l.items[key]
	if now.Sub(a.at) >= window {
		a = attempt{at: now}
	}
	if a.count >= maximum {
		return false
	}
	a.count++
	l.items[key] = a
	return true
}

type Server struct {
	c        config.Config
	db       *store.DB
	auth     *auth.Service
	monitor  *host.Monitor
	docker   *docker.Client
	actions  *actions.Service
	terminal *terminal.Service
	assets   fs.FS
	rate     limiter
	streams  chan struct{}
	countsMu sync.RWMutex
	counts   *containerCounts
}
type containerCounts struct {
	Running int `json:"running"`
	Stopped int `json:"stopped"`
}

func New(c config.Config, db *store.DB, a *auth.Service, m *host.Monitor, actions *actions.Service, assets fs.FS) *Server {
	s := &Server{c: c, db: db, auth: a, monitor: m, actions: actions, terminal: terminal.New(c, db), assets: assets, rate: limiter{items: map[string]attempt{}}, streams: make(chan struct{}, 32)}
	if c.DockerSocket != "" {
		s.docker = docker.NewClient(c.DockerSocket)
	}
	return s
}
func (s *Server) Run(ctx context.Context) {
	if s.docker == nil {
		return
	}
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	for {
		op, cancel := context.WithTimeout(ctx, 5*time.Second)
		containers, err := s.docker.List(op)
		cancel()
		var counts *containerCounts
		if err == nil {
			counts = &containerCounts{}
			for _, v := range containers {
				switch v.State {
				case "running":
					counts.Running++
				case "created", "exited", "dead":
					counts.Stopped++
				}
			}
		}
		s.countsMu.Lock()
		s.counts = counts
		s.countsMu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
func output(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
func fail(w http.ResponseWriter, status int, message string) {
	output(w, status, map[string]string{"error": message})
}
func decode(w http.ResponseWriter, r *http.Request, out any) bool {
	if r.Header.Get("Content-Type") != "application/json" {
		fail(w, 415, "Expected application/json")
		return false
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 65536))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(out); err != nil {
		fail(w, 400, "Invalid request body")
		return false
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		fail(w, 400, "Unexpected data after request body")
		return false
	}
	return true
}
func remote(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

type operation func(http.ResponseWriter, *http.Request, auth.Identity)

func (s *Server) sameOrigin(r *http.Request) bool {
	return len(r.Header.Values("Origin")) == 1 && r.Header.Get("Origin") == s.c.Origin
}
func (s *Server) protected(f operation, write bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := s.auth.Identify(r)
		if err != nil {
			fail(w, 401, "Authentication required")
			return
		}
		if write {
			if !s.sameOrigin(r) || !auth.ValidCSRF(id, r.Header.Get("X-CSRF-Token")) {
				fail(w, 403, "Origin or CSRF validation failed")
				return
			}
			if !s.rate.allow("write:"+id.User, 45, time.Minute) {
				fail(w, 429, "Administrative request rate exceeded")
				return
			}
		}
		f(w, r, id)
	}
}
func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	if s.c.Auth.Mode != "local" {
		fail(w, 404, "Local sign-in is disabled")
		return
	}
	if !s.sameOrigin(r) {
		fail(w, 403, "Invalid sign-in origin")
		return
	}
	if !s.rate.allow("login:"+remote(r), 8, time.Minute) || !s.rate.allow("login:global", 24, time.Minute) {
		fail(w, 429, "Too many sign-in attempts. Try again in a minute.")
		return
	}
	var req struct {
		User     string `json:"user"`
		Password string `json:"password"`
	}
	if !decode(w, r, &req) {
		return
	}
	token, id, err := s.auth.Login(r.Context(), req.User, req.Password)
	if err != nil {
		_ = s.db.Audit("anonymous", "auth.login", "", "denied")
		if errors.Is(err, auth.ErrUnauthorized) {
			fail(w, 401, "Invalid username or password")
		} else {
			fail(w, 503, "Sign-in is temporarily unavailable")
		}
		return
	}
	if err := s.db.Audit(id.User, "auth.login", "", "success"); err != nil {
		_ = s.auth.Logout(r.Context(), id)
		fail(w, 503, "Audit storage unavailable")
		return
	}
	http.SetCookie(w, s.auth.Cookie(token, int(auth.SessionDuration.Seconds())))
	output(w, 200, id)
}
func (s *Server) logout(w http.ResponseWriter, r *http.Request, id auth.Identity) {
	if s.c.Auth.Mode != "local" {
		fail(w, 404, "Use Cloudflare Access to sign out")
		return
	}
	if err := s.auth.Logout(r.Context(), id); err != nil {
		fail(w, 503, "Failed to end session")
		return
	}
	_ = s.db.Audit(id.User, "auth.logout", "", "success")
	http.SetCookie(w, s.auth.Cookie("", -1))
	output(w, 200, map[string]bool{"ok": true})
}
func (s *Server) audit(w http.ResponseWriter, id auth.Identity, action, target string) bool {
	if err := s.db.Audit(id.User, action, target, "requested"); err != nil {
		slog.Error("write administrative audit", "error", err)
		fail(w, 503, "Audit storage unavailable")
		return false
	}
	return true
}
func (s *Server) record(id auth.Identity, action, target string, err error) {
	status := "success"
	if err != nil {
		status = "failed"
	}
	if err := s.db.Audit(id.User, action, target, status); err != nil {
		slog.Error("write audit result", "error", err)
	}
}
func (s *Server) metrics() any {
	snapshot, available := s.monitor.Current()
	s.countsMu.RLock()
	counts := s.counts
	s.countsMu.RUnlock()
	return struct {
		Host       *host.Snapshot   `json:"host"`
		Available  bool             `json:"available"`
		Containers *containerCounts `json:"containers"`
	}{snapshot, available, counts}
}
func (s *Server) streamContext(parent context.Context, id auth.Identity) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithDeadline(parent, id.Expires)
	go func() {
		tick := time.NewTicker(5 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if !s.auth.Active(ctx, id) {
					cancel()
					return
				}
			}
		}
	}()
	return ctx, cancel
}
func (s *Server) acquire(w http.ResponseWriter) bool {
	select {
	case s.streams <- struct{}{}:
		return true
	default:
		fail(w, 429, "Live connection limit reached")
		return false
	}
}

type stream struct {
	w  http.ResponseWriter
	rc *http.ResponseController
}

func newStream(w http.ResponseWriter) *stream {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	rc := http.NewResponseController(w)
	st := &stream{w, rc}
	_ = st.comment()
	return st
}
func (s *stream) comment() error { return s.write(": keepalive\n\n") }
func (s *stream) write(message string) error {
	_ = s.rc.SetWriteDeadline(time.Now().Add(10 * time.Second))
	_, err := io.WriteString(s.w, message)
	if err != nil {
		return err
	}
	err = s.rc.Flush()
	_ = s.rc.SetWriteDeadline(time.Time{})
	return err
}
func (s *stream) send(event string, id int64, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	start := "event: " + event + "\n"
	if id > 0 {
		start += "id: " + strconv.FormatInt(id, 10) + "\n"
	}
	return s.write(start + "data: " + string(data) + "\n\n")
}
func (s *Server) metricsStream(w http.ResponseWriter, r *http.Request, id auth.Identity) {
	if !s.acquire(w) {
		return
	}
	defer func() { <-s.streams }()
	ctx, cancel := s.streamContext(r.Context(), id)
	defer cancel()
	st := newStream(w)
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		if st.send("metrics", 0, s.metrics()) != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
func (s *Server) dockerRoute(f func(http.ResponseWriter, *http.Request, auth.Identity, string)) operation {
	return func(w http.ResponseWriter, r *http.Request, id auth.Identity) {
		if s.docker == nil {
			fail(w, 503, "Docker integration is disabled")
			return
		}
		container := r.PathValue("id")
		if container != "" {
			if err := docker.ValidateID(container); err != nil {
				fail(w, 400, err.Error())
				return
			}
		}
		f(w, r, id, container)
	}
}
func dockerReply(w http.ResponseWriter, v any, err error) {
	if err != nil {
		fail(w, docker.Status(err), err.Error())
		return
	}
	output(w, 200, v)
}
func (s *Server) dockerChange(w http.ResponseWriter, r *http.Request, id auth.Identity, container string) {
	if !s.c.DockerWrites {
		fail(w, 403, "Docker lifecycle controls are disabled")
		return
	}
	op := r.PathValue("op")
	if op != "start" && op != "stop" && op != "restart" {
		fail(w, 404, "Unknown lifecycle operation")
		return
	}
	var req struct {
		Confirmed bool `json:"confirmed"`
	}
	if !decode(w, r, &req) {
		return
	}
	if op != "start" && !req.Confirmed {
		fail(w, 409, "Operation requires confirmation")
		return
	}
	action := "docker." + op
	if !s.audit(w, id, action, container) {
		return
	}
	err := s.docker.Change(r.Context(), container, op)
	s.record(id, action, container, err)
	dockerReply(w, map[string]bool{"ok": true}, err)
}
func (s *Server) dockerLogs(w http.ResponseWriter, r *http.Request, id auth.Identity, container string) {
	if !s.acquire(w) {
		return
	}
	defer func() { <-s.streams }()
	ctx, cancel := s.streamContext(r.Context(), id)
	defer cancel()
	if !s.audit(w, id, "docker.logs", container) {
		return
	}
	scan, body, err := s.docker.Logs(ctx, container)
	s.record(id, "docker.logs", container, err)
	if err != nil {
		dockerReply(w, nil, err)
		return
	}
	defer body.Close()
	st := newStream(w)
	lines := make(chan []byte)
	go func() {
		defer close(lines)
		for scan.Scan() {
			line := append([]byte(nil), scan.Bytes()...)
			select {
			case lines <- line:
			case <-ctx.Done():
				return
			}
		}
	}()
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if st.comment() != nil {
				return
			}
		case ln, ok := <-lines:
			if !ok {
				_ = st.send("complete", 0, map[string]string{"status": "Log stream ended"})
				return
			}
			var value docker.Entry
			if json.Unmarshal(ln, &value) == nil {
				if st.send("log", 0, value) != nil {
					return
				}
			}
		}
	}
}
func (s *Server) actionRoute(f operation) operation {
	return func(w http.ResponseWriter, r *http.Request, id auth.Identity) {
		if !s.c.ActionsEnabled {
			fail(w, 403, "Custom actions are disabled")
			return
		}
		f(w, r, id)
	}
}
func (s *Server) terminalRoute(f operation) operation {
	return func(w http.ResponseWriter, r *http.Request, id auth.Identity) {
		if !s.c.TerminalEnabled {
			fail(w, 403, "SSH terminal is disabled")
			return
		}
		f(w, r, id)
	}
}
func actionReply(w http.ResponseWriter, status int, v any, err error) {
	if err == nil {
		output(w, status, v)
		return
	}
	switch {
	case errors.Is(err, sql.ErrNoRows):
		fail(w, 404, "Shortcut or run not found")
	case errors.Is(err, actions.ErrUnavailable):
		fail(w, 503, err.Error())
	case errors.Is(err, actions.ErrBusy) || errors.Is(err, actions.ErrConfirmation):
		fail(w, 409, err.Error())
	default:
		fail(w, 400, "Action request could not be completed")
	}
}
func (s *Server) saveShortcut(w http.ResponseWriter, r *http.Request, id auth.Identity) {
	var body actions.Shortcut
	if !decode(w, r, &body) {
		return
	}
	key := r.PathValue("id")
	status := 201
	if key != "" {
		value, err := strconv.ParseInt(key, 10, 64)
		if err != nil || value <= 0 {
			fail(w, 400, "Invalid shortcut ID")
			return
		}
		body.ID = value
		status = 200
	} else {
		body.ID = 0
	}
	if !s.audit(w, id, "shortcut.save", key) {
		return
	}
	value, err := s.actions.Save(body)
	s.record(id, "shortcut.save", strconv.FormatInt(value.ID, 10), err)
	actionReply(w, status, value, err)
}
func (s *Server) actionStart(w http.ResponseWriter, r *http.Request, id auth.Identity) {
	key := r.PathValue("id")
	number, err := strconv.ParseInt(key, 10, 64)
	if err != nil || number <= 0 {
		fail(w, 400, "Invalid shortcut ID")
		return
	}
	var body struct {
		Confirmed bool `json:"confirmed"`
	}
	if !decode(w, r, &body) {
		return
	}
	if !s.audit(w, id, "action.start", key) {
		return
	}
	run, err := s.actions.Start(number, id.User, body.Confirmed)
	s.record(id, "action.start", run.ID, err)
	actionReply(w, 202, run, err)
}
func (s *Server) actionStream(w http.ResponseWriter, r *http.Request, id auth.Identity) {
	if !s.acquire(w) {
		return
	}
	defer func() { <-s.streams }()
	ctx, cancel := s.streamContext(r.Context(), id)
	defer cancel()
	run := r.PathValue("run")
	after, _ := strconv.ParseInt(r.Header.Get("Last-Event-ID"), 10, 64)
	if after < 0 || after > 1<<60 {
		after = 0
	}
	events, done, err := s.actions.Events(run, after)
	if err != nil {
		actionReply(w, 200, nil, err)
		return
	}
	st := newStream(w)
	tick := time.NewTicker(350 * time.Millisecond)
	defer tick.Stop()
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	for {
		for _, e := range events {
			if st.send(e.Type, e.Seq, e) != nil {
				return
			}
			after = e.Seq
		}
		if done {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-heartbeat.C:
			if st.comment() != nil {
				return
			}
		case <-tick.C:
			events, done, err = s.actions.Events(run, after)
			if err != nil {
				return
			}
		}
	}
}
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	get := func(route string, fn operation) { mux.HandleFunc("GET /api/v1/"+route, s.protected(fn, false)) }
	post := func(route string, fn operation) { mux.HandleFunc("POST /api/v1/"+route, s.protected(fn, true)) }
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), time.Second)
		defer cancel()
		if err := s.db.PingContext(ctx); err != nil {
			fail(w, 503, "unhealthy")
			return
		}
		output(w, 200, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /api/v1/auth/mode", func(w http.ResponseWriter, r *http.Request) { output(w, 200, map[string]string{"mode": s.c.Auth.Mode}) })
	mux.HandleFunc("POST /api/v1/auth/login", s.login)
	get("auth/session", func(w http.ResponseWriter, r *http.Request, id auth.Identity) { output(w, 200, id) })
	post("auth/logout", s.logout)
	get("settings", func(w http.ResponseWriter, r *http.Request, id auth.Identity) {
		_, available := s.monitor.Current()
		s.countsMu.RLock()
		dockerOnline := s.counts != nil
		s.countsMu.RUnlock()
		output(w, 200, map[string]any{"auth": s.c.Auth.Mode, "docker": dockerOnline, "dockerWrites": s.c.DockerWrites, "actions": s.c.ActionsEnabled, "terminal": s.c.TerminalEnabled, "host": available, "retention": s.c.Retention})
	})
	get("audit", func(w http.ResponseWriter, r *http.Request, id auth.Identity) {
		v, err := s.db.AuditHistory()
		if err != nil {
			fail(w, 503, "Audit history unavailable")
			return
		}
		output(w, 200, v)
	})
	get("metrics", func(w http.ResponseWriter, r *http.Request, id auth.Identity) { output(w, 200, s.metrics()) })
	get("metrics/live", s.metricsStream)
	get("metrics/history", func(w http.ResponseWriter, r *http.Request, id auth.Identity) {
		window := r.URL.Query().Get("range")
		if window != "1h" && window != "24h" && window != "7d" && window != "30d" {
			fail(w, 400, "Unsupported time range")
			return
		}
		v, err := s.monitor.History(r.Context(), window)
		if err != nil {
			fail(w, 503, "Metrics history unavailable")
			return
		}
		output(w, 200, v)
	})
	get("containers", s.dockerRoute(func(w http.ResponseWriter, r *http.Request, id auth.Identity, _ string) {
		v, e := s.docker.List(r.Context())
		dockerReply(w, v, e)
	}))
	get("containers/{id}", s.dockerRoute(func(w http.ResponseWriter, r *http.Request, id auth.Identity, key string) {
		v, e := s.docker.Inspect(r.Context(), key)
		dockerReply(w, v, e)
	}))
	get("containers/{id}/stats", s.dockerRoute(func(w http.ResponseWriter, r *http.Request, id auth.Identity, key string) {
		v, e := s.docker.Stats(r.Context(), key)
		dockerReply(w, v, e)
	}))
	get("containers/{id}/logs", s.dockerRoute(s.dockerLogs))
	post("containers/{id}/{op}", s.dockerRoute(s.dockerChange))
	get("actions/commands", s.actionRoute(func(w http.ResponseWriter, r *http.Request, id auth.Identity) {
		output(w, 200, s.actions.Commands(r.Context()))
	}))
	get("actions/shortcuts", s.actionRoute(func(w http.ResponseWriter, r *http.Request, id auth.Identity) {
		v, e := s.actions.Shortcuts()
		actionReply(w, 200, v, e)
	}))
	post("actions/shortcuts", s.actionRoute(s.saveShortcut))
	mux.HandleFunc("PUT /api/v1/actions/shortcuts/{id}", s.protected(s.actionRoute(s.saveShortcut), true))
	post("actions/reorder", s.actionRoute(func(w http.ResponseWriter, r *http.Request, id auth.Identity) {
		var input struct {
			IDs []int64 `json:"ids"`
		}
		if !decode(w, r, &input) {
			return
		}
		if !s.audit(w, id, "shortcut.reorder", "") {
			return
		}
		err := s.actions.Reorder(input.IDs)
		s.record(id, "shortcut.reorder", "", err)
		actionReply(w, 200, map[string]bool{"ok": true}, err)
	}))
	post("actions/shortcuts/{id}/run", s.actionRoute(s.actionStart))
	get("actions/runs", s.actionRoute(func(w http.ResponseWriter, r *http.Request, id auth.Identity) {
		filter, _ := strconv.ParseInt(r.URL.Query().Get("shortcut"), 10, 64)
		v, e := s.actions.History(filter)
		actionReply(w, 200, v, e)
	}))
	post("actions/runs/{run}/cancel", s.actionRoute(func(w http.ResponseWriter, r *http.Request, id auth.Identity) {
		key := r.PathValue("run")
		if !s.audit(w, id, "action.cancel", key) {
			return
		}
		err := s.actions.Cancel(key)
		s.record(id, "action.cancel", key, err)
		actionReply(w, 200, map[string]bool{"ok": true}, err)
	}))
	get("actions/runs/{run}/logs", s.actionRoute(s.actionStream))
	get("terminal/hosts", s.terminalRoute(func(w http.ResponseWriter, r *http.Request, id auth.Identity) { output(w, 200, s.terminal.Hosts()) }))
	post("terminal/ticket", s.terminalRoute(func(w http.ResponseWriter, r *http.Request, id auth.Identity) {
		var body struct {
			Target string `json:"target"`
		}
		if !decode(w, r, &body) {
			return
		}
		if !s.rate.allow("ssh:"+id.User, 12, time.Minute) {
			fail(w, 429, "Terminal connection rate exceeded")
			return
		}
		value, err := s.terminal.Ticket(id, body.Target)
		if err != nil {
			fail(w, 409, err.Error())
			return
		}
		output(w, 201, map[string]string{"ticket": value})
	}))
	get("terminal/connect", s.terminalRoute(func(w http.ResponseWriter, r *http.Request, id auth.Identity) {
		ctx, cancel := s.streamContext(r.Context(), id)
		defer cancel()
		s.terminal.Connect(w, r.WithContext(ctx), id)
	}))
	mux.HandleFunc("GET /api/", func(w http.ResponseWriter, r *http.Request) { fail(w, 404, "Unknown API endpoint") })
	files := http.FileServerFS(s.assets)
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/", "/overview", "/containers", "/storage", "/actions", "/terminal", "/settings":
			content, err := fs.ReadFile(s.assets, "index.html")
			if err != nil {
				fail(w, 503, "Frontend assets unavailable")
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write(content)
		default:
			if strings.HasPrefix(r.URL.Path, "/assets/") && path.Ext(r.URL.Path) != "" {
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			}
			files.ServeHTTP(w, r)
		}
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		wsOrigin := "ws" + strings.TrimPrefix(s.c.Origin, "http")
		h.Set("Content-Security-Policy", fmt.Sprintf("default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; connect-src 'self' %s; img-src 'self' data:; font-src 'self'; worker-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'; object-src 'none'", wsOrigin))
		if strings.HasPrefix(s.c.Origin, "https:") {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		mux.ServeHTTP(w, r)
	})
}
