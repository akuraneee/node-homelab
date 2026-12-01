package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"golang.org/x/crypto/ssh"
)

type terminalSocket struct {
	ws *websocket.Conn
	mu sync.Mutex
}

func (t *terminalSocket) send(kind int, payload []byte) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	_ = t.ws.SetWriteDeadline(time.Now().Add(10 * time.Second))
	return t.ws.WriteMessage(kind, payload)
}

func (t *terminalSocket) Write(data []byte) (int, error) {
	if err := t.send(websocket.BinaryMessage, data); err != nil {
		_ = t.ws.Close()
		return 0, err
	}
	return len(data), nil
}

func (t *terminalSocket) state(state, message string) {
	data, _ := json.Marshal(map[string]string{"state": state, "message": message})
	_ = t.send(websocket.TextMessage, data)
}

type terminalSize struct {
	Cols int `json:"cols"`
	Rows int `json:"rows"`
}

func (s terminalSize) valid() bool {
	return s.Cols >= 2 && s.Cols <= 500 && s.Rows >= 2 && s.Rows <= 300
}

func (a *app) terminal(w http.ResponseWriter, r *http.Request, login *loginSession) {
	if r.Header.Get("Origin") != a.cfg.origin {
		apiError(w, http.StatusForbidden, "Terminal connection rejected because its origin did not match.")
		return
	}
	cols, _ := strconv.Atoi(r.URL.Query().Get("cols"))
	rows, _ := strconv.Atoi(r.URL.Query().Get("rows"))
	size := terminalSize{Cols: cols, Rows: rows}
	if !size.valid() {
		apiError(w, http.StatusBadRequest, "Invalid terminal dimensions.")
		return
	}
	upgrader := websocket.Upgrader{
		CheckOrigin:      func(r *http.Request) bool { return r.Header.Get("Origin") == a.cfg.origin },
		HandshakeTimeout: 5 * time.Second,
	}
	ws, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer ws.Close()
	t := &terminalSocket{ws: ws}
	ws.SetReadLimit(64 << 10)
	_ = ws.SetReadDeadline(time.Now().Add(40 * time.Second))
	ws.SetPongHandler(func(string) error {
		return ws.SetReadDeadline(time.Now().Add(40 * time.Second))
	})
	ctx, cancel := context.WithCancel(login.ctx)
	defer cancel()
	stopSocket := context.AfterFunc(ctx, func() { _ = ws.Close() })
	defer stopSocket()

	// Read before dialing so a browser that closes during connection setup
	// cancels the SSH handshake too. Apply input only after the PTY is ready.
	type input struct {
		kind int
		data []byte
	}
	incoming := make(chan input, 32)
	go func() {
		defer cancel()
		for {
			kind, data, err := ws.ReadMessage()
			if err != nil {
				return
			}
			select {
			case incoming <- input{kind, data}:
			case <-ctx.Done():
				return
			}
		}
	}()
	go func() {
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if ws.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second)) != nil {
					cancel()
					return
				}
			}
		}
	}()

	client, closeClient, err := a.host.connect(ctx)
	if err != nil {
		t.state("error", "Could not connect to the host.")
		logHostError("terminal connection", err)
		return
	}
	defer closeClient()
	session, err := client.NewSession()
	if err != nil {
		t.state("error", "Could not open a terminal session.")
		return
	}
	defer session.Close()
	stdin, err := session.StdinPipe()
	if err != nil {
		t.state("error", "Could not open terminal input.")
		return
	}
	// The initial channel setup must finish even when a server accepts the
	// transport but stops responding before the PTY or shell request.
	setupTimeout := time.AfterFunc(8*time.Second, closeClient)
	err = session.RequestPty("xterm-256color", rows, cols, ssh.TerminalModes{
		ssh.ECHO: 1, ssh.TTY_OP_ISPEED: 38400, ssh.TTY_OP_OSPEED: 38400,
	})
	if err != nil {
		setupTimeout.Stop()
		t.state("error", "The host could not allocate a terminal.")
		return
	}
	session.Stdout, session.Stderr = t, t
	err = session.Shell()
	setupTimeout.Stop()
	if err != nil {
		t.state("error", "The host could not start an interactive shell.")
		return
	}
	t.state("connected", "")
	go func() {
		defer cancel()
		for {
			select {
			case <-ctx.Done():
				return
			case i := <-incoming:
				switch i.kind {
				case websocket.BinaryMessage:
					if _, err := stdin.Write(i.data); err != nil {
						return
					}
				case websocket.TextMessage:
					var requested terminalSize
					if json.Unmarshal(i.data, &requested) == nil && requested.valid() {
						if err := session.WindowChange(requested.Rows, requested.Cols); err != nil {
							return
						}
					}
				}
			}
		}
	}()
	if err := session.Wait(); err != nil && ctx.Err() == nil && err != io.EOF {
		t.state("disconnected", "The SSH session has ended.")
		return
	}
	t.state("disconnected", "")
}
