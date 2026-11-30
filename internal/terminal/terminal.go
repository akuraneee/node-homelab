package terminal

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/crypto/ssh"
	"node.local/node/internal/auth"
	"node.local/node/internal/config"
	"node.local/node/internal/sshutil"
	"node.local/node/internal/store"
)

type Host struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	User string `json:"user"`
}
type ticket struct {
	session, target string
	expiry          time.Time
}
type Service struct {
	host    map[string]config.Target
	origin  string
	db      *store.DB
	mu      sync.Mutex
	tickets map[string]ticket
	active  map[string]int
}

func New(c config.Config, d *store.DB) *Service {
	return &Service{host: c.TerminalHosts, origin: c.Origin, db: d, tickets: map[string]ticket{}, active: map[string]int{}}
}
func (s *Service) Hosts() []Host {
	out := make([]Host, 0, len(s.host))
	for id, target := range s.host {
		name := target.Name
		if name == "" {
			name = id
		}
		out = append(out, Host{id, name, target.User})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}
func (s *Service) Ticket(id auth.Identity, target string) (string, error) {
	if _, ok := s.host[target]; !ok {
		return "", errors.New("Unknown terminal host")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for key, value := range s.tickets {
		if now.After(value.expiry) {
			delete(s.tickets, key)
		}
	}
	if len(s.tickets) >= 128 {
		return "", errors.New("Terminal ticket limit reached")
	}
	if s.active[id.User] >= 4 {
		return "", errors.New("Four terminal sessions are already open")
	}
	random := make([]byte, 24)
	if _, err := rand.Read(random); err != nil {
		return "", err
	}
	token := base64.RawURLEncoding.EncodeToString(random)
	s.tickets[token] = ticket{id.Session, target, now.Add(25 * time.Second)}
	return token, nil
}
func (s *Service) consume(id auth.Identity, key string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tickets[key]
	if !ok || t.session != id.Session || time.Now().After(t.expiry) {
		return "", errors.New("Invalid or expired terminal ticket")
	}
	delete(s.tickets, key)
	total := 0
	for _, n := range s.active {
		total += n
	}
	if s.active[id.User] >= 4 || total >= 16 {
		return "", errors.New("Terminal session limit reached")
	}
	s.active[id.User]++
	return t.target, nil
}

type state struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}
type control struct {
	Type string `json:"type"`
	Rows int    `json:"rows"`
	Cols int    `json:"cols"`
}
type wsWriter struct {
	conn *websocket.Conn
	ctx  context.Context
}

func (w wsWriter) Write(p []byte) (int, error) {
	whole := len(p)
	for len(p) > 0 {
		n := min(len(p), 16384)
		ctx, cancel := context.WithTimeout(w.ctx, 8*time.Second)
		err := w.conn.Write(ctx, websocket.MessageBinary, p[:n])
		cancel()
		if err != nil {
			return 0, err
		}
		p = p[n:]
	}
	return whole, nil
}

func (s *Service) Connect(w http.ResponseWriter, r *http.Request, id auth.Identity) {
	if len(r.Header.Values("Origin")) != 1 || r.Header.Get("Origin") != s.origin {
		http.Error(w, "Invalid terminal origin", 403)
		return
	}
	// Keep the one-use ticket in the subprotocol header so it never appears in request URLs.
	protocols := r.Header.Values("Sec-WebSocket-Protocol")
	if len(protocols) != 1 {
		http.Error(w, "Terminal ticket required", 403)
		return
	}
	const prefix = "node.ssh."
	key, ok := cutPrefix(protocols[0], prefix)
	if !ok || len(key) != 32 {
		http.Error(w, "Terminal ticket required", 403)
		return
	}
	target, err := s.consume(id, key)
	if err != nil {
		http.Error(w, err.Error(), 403)
		return
	}
	defer func() {
		s.mu.Lock()
		s.active[id.User]--
		if s.active[id.User] == 0 {
			delete(s.active, id.User)
		}
		s.mu.Unlock()
	}()
	if err := s.db.Audit(id.User, "terminal.connect", target, "requested"); err != nil {
		http.Error(w, "Audit storage unavailable", 503)
		return
	}
	// The exact origin, including scheme, was checked above.
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{protocols[0]}, InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer conn.CloseNow()
	conn.SetReadLimit(32768)
	limit := min(time.Until(id.Expires), 2*time.Hour)
	ctx, cancel := context.WithTimeout(r.Context(), limit)
	defer cancel()
	send := func(kind, message string) {
		data, _ := json.Marshal(state{kind, message})
		writeCtx, stop := context.WithTimeout(context.Background(), 2*time.Second)
		defer stop()
		_ = conn.Write(writeCtx, websocket.MessageText, data)
	}
	outcome := "connection failed"
	defer func() {
		if err := s.db.Audit(id.User, "terminal.disconnect", target, outcome); err != nil {
			slog.Error("audit terminal outcome", "error", err)
		}
	}()
	client, err := sshutil.Dial(ctx, s.host[target])
	if err != nil {
		send("error", "SSH connection failed. Check credentials, reachability and host key.")
		return
	}
	defer client.Close()
	stop := context.AfterFunc(ctx, func() { client.Close() })
	defer stop()
	setupDeadline := time.AfterFunc(8*time.Second, func() { client.Close() })
	defer setupDeadline.Stop()
	session, err := client.NewSession()
	if err != nil {
		send("error", "Could not open an SSH session")
		return
	}
	defer session.Close()
	stdin, err := session.StdinPipe()
	if err != nil {
		send("error", "Could not open terminal input")
		return
	}
	defer stdin.Close()
	if err := session.RequestPty("xterm-256color", 24, 80, ssh.TerminalModes{ssh.ECHO: 1, ssh.TTY_OP_ISPEED: 38400, ssh.TTY_OP_OSPEED: 38400}); err != nil {
		send("error", "SSH server refused terminal allocation")
		return
	}
	writer := wsWriter{conn, ctx}
	session.Stdout, session.Stderr = writer, writer
	if err := session.Shell(); err != nil {
		send("error", "SSH server refused an interactive shell")
		return
	}
	setupDeadline.Stop()
	outcome = "closed"
	send("ready", "Connected")
	var activity atomic.Int64
	activity.Store(time.Now().Unix())
	disconnected := make(chan struct{})
	go func() {
		defer close(disconnected)
		for {
			kind, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			switch kind {
			case websocket.MessageBinary:
				if len(data) > 0 {
					activity.Store(time.Now().Unix())
					if _, err := stdin.Write(data); err != nil {
						return
					}
				}
			case websocket.MessageText:
				var msg control
				if json.Unmarshal(data, &msg) != nil {
					continue
				}
				if msg.Type == "resize" && msg.Rows >= 2 && msg.Rows <= 500 && msg.Cols >= 2 && msg.Cols <= 500 {
					if err := session.WindowChange(msg.Rows, msg.Cols); err != nil {
						return
					}
				}
			}
		}
	}()
	wait := make(chan error, 1)
	go func() { wait <- session.Wait() }()
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			outcome = "expired"
			send("closed", "Session expired")
			return
		case <-disconnected:
			return
		case err := <-wait:
			if err != nil && !errors.Is(err, io.EOF) {
				send("closed", "Remote shell exited")
			} else {
				send("closed", "Session ended")
			}
			return
		case <-tick.C:
			if time.Since(time.Unix(activity.Load(), 0)) >= 15*time.Minute {
				outcome = "idle timeout"
				send("closed", "Session closed after 15 minutes without input")
				return
			}
		}
	}
}

func cutPrefix(s, prefix string) (string, bool) {
	if len(s) >= len(prefix) && s[:len(prefix)] == prefix {
		return s[len(prefix):], true
	}
	return "", false
}
