package terminal

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
	"node.local/node/internal/auth"
	"node.local/node/internal/config"
	"node.local/node/internal/store"
)

func signingKey(t *testing.T) (ed25519.PrivateKey, ssh.Signer) {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return key, signer
}

func TestTerminalSSHPTYAndHostVerification(t *testing.T) {
	dir := t.TempDir()
	key, clientKey := signingKey(t)
	_, hostKey := signingKey(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	sshServer := &ssh.ServerConfig{PublicKeyCallback: func(meta ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
		if meta.User() != "node-user" || string(key.Marshal()) != string(clientKey.PublicKey().Marshal()) {
			return nil, fmt.Errorf("unauthorized")
		}
		return nil, nil
	}}
	sshServer.AddHostKey(hostKey)
	pty := make(chan string, 1)
	resize := make(chan [2]uint32, 1)
	go func() {
		for {
			raw, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer raw.Close()
				conn, channels, requests, err := ssh.NewServerConn(raw, sshServer)
				if err != nil {
					return
				}
				defer conn.Close()
				go ssh.DiscardRequests(requests)
				for incoming := range channels {
					if incoming.ChannelType() != "session" {
						_ = incoming.Reject(ssh.UnknownChannelType, "session only")
						continue
					}
					ch, reqs, err := incoming.Accept()
					if err != nil {
						return
					}
					defer ch.Close()
					for req := range reqs {
						switch req.Type {
						case "pty-req":
							var p struct {
								Term                      string
								Cols, Rows, Width, Height uint32
								Modes                     string
							}
							if ssh.Unmarshal(req.Payload, &p) == nil {
								pty <- p.Term
							}
							_ = req.Reply(true, nil)
						case "shell":
							_ = req.Reply(true, nil)
							_, _ = ch.Write([]byte("\x1b[32mfixture prompt\x1b[0m"))
							go func() {
								var b [1]byte
								if _, err := ch.Read(b[:]); err == nil && b[0] == 3 {
									_, _ = ch.Write([]byte("received Ctrl+C"))
								}
							}()
						case "window-change":
							var size struct{ Cols, Rows, Width, Height uint32 }
							if ssh.Unmarshal(req.Payload, &size) == nil {
								resize <- [2]uint32{size.Cols, size.Rows}
							}
						default:
							_ = req.Reply(false, nil)
						}
					}
				}
			}()
		}
	}()
	keyFile := filepath.Join(dir, "id")
	pemKey, err := ssh.MarshalPrivateKey(key, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(pemKey), 0600); err != nil {
		t.Fatal(err)
	}
	known := filepath.Join(dir, "known")
	pin := func(signer ssh.Signer) {
		t.Helper()
		if err := os.WriteFile(known, []byte(knownhosts.Line([]string{listener.Addr().String()}, signer.PublicKey())+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	pin(hostKey)
	db, err := store.Open(filepath.Join(dir, "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cfg := config.Config{Origin: "https://node.example", TerminalHosts: map[string]config.Target{
		"fixture": {Address: listener.Addr().String(), User: "node-user", KeyFile: keyFile, KnownHostsFile: known},
	}}
	term := New(cfg, db)
	id := auth.Identity{User: "admin", Session: "session", Expires: time.Now().Add(time.Minute)}
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { term.Connect(w, r, id) }))
	defer httpServer.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	connect := func(origin, token string) (*websocket.Conn, *http.Response, error) {
		return websocket.Dial(ctx, "ws"+strings.TrimPrefix(httpServer.URL, "http"), &websocket.DialOptions{HTTPHeader: http.Header{"Origin": []string{origin}}, Subprotocols: []string{"node.ssh." + token}})
	}
	token, err := term.Ticket(id, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	if _, res, err := connect("https://other.example", token); err == nil || res.StatusCode != 403 {
		t.Fatalf("foreign origin was accepted: %v", err)
	}
	ws, _, err := connect(cfg.Origin, token)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	if _, res, err := connect(cfg.Origin, token); err == nil || res.StatusCode != 403 {
		t.Fatalf("ticket replay was accepted: %v", err)
	}
	select {
	case p := <-pty:
		if p != "xterm-256color" {
			t.Fatalf("incorrect PTY: %s", p)
		}
	case <-ctx.Done():
		t.Fatal("missing PTY request")
	}
	if err := ws.Write(ctx, websocket.MessageText, []byte(`{"type":"resize","cols":104,"rows":41}`)); err != nil {
		t.Fatal(err)
	}
	if err := ws.Write(ctx, websocket.MessageBinary, []byte{3}); err != nil {
		t.Fatal(err)
	}
	select {
	case size := <-resize:
		if size != [2]uint32{104, 41} {
			t.Fatalf("wrong resize: %v", size)
		}
	case <-ctx.Done():
		t.Fatal("missing resize")
	}
	var output strings.Builder
	for !strings.Contains(output.String(), "received Ctrl+C") {
		kind, data, err := ws.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if kind == websocket.MessageBinary {
			output.Write(data)
		}
	}
	if !strings.Contains(output.String(), "\x1b[32mfixture prompt") {
		t.Fatalf("ANSI output missing: %q", output.String())
	}
	ws.CloseNow()
	_, wrong := signingKey(t)
	pin(wrong)
	token, err = term.Ticket(id, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	rejected, _, err := connect(cfg.Origin, token)
	if err != nil {
		t.Fatal(err)
	}
	defer rejected.CloseNow()
	kind, body, err := rejected.Read(ctx)
	if err != nil || kind != websocket.MessageText || !strings.Contains(string(body), "host key") {
		t.Fatalf("unexpected host verification result: %s %v", body, err)
	}
}
