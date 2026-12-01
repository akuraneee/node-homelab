package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"time"

	"github.com/skeema/knownhosts"
	"golang.org/x/crypto/ssh"
)

type sshHost struct {
	address string
	config  *ssh.ClientConfig
}

func newSSHHost(c config) (*sshHost, error) {
	key, err := os.ReadFile(c.keyFile)
	if err != nil {
		return nil, fmt.Errorf("read SSH key: %w", err)
	}
	signer, err := ssh.ParsePrivateKey(key)
	if err != nil {
		return nil, fmt.Errorf("load SSH key: %w", err)
	}
	hosts, err := knownhosts.NewDB(c.hostsFile)
	if err != nil {
		return nil, fmt.Errorf("load SSH known_hosts: %w", err)
	}
	return &sshHost{c.sshAddress, &ssh.ClientConfig{
		User: c.sshUser, Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback: hosts.HostKeyCallback(), HostKeyAlgorithms: hosts.HostKeyAlgorithms(c.sshAddress),
	}}, nil
}

func (h *sshHost) connect(ctx context.Context) (*ssh.Client, func(), error) {
	handshake, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	dialer := net.Dialer{KeepAlive: 30 * time.Second}
	raw, err := dialer.DialContext(handshake, "tcp", h.address)
	if err != nil {
		return nil, nil, err
	}
	stopHandshake := context.AfterFunc(handshake, func() { _ = raw.Close() })
	conn, channels, requests, err := ssh.NewClientConn(raw, h.address, h.config)
	stopHandshake()
	if err != nil {
		_ = raw.Close()
		return nil, nil, err
	}
	client := ssh.NewClient(conn, channels, requests)
	lifetime, stop := context.WithCancel(ctx)
	stopOnCancel := context.AfterFunc(lifetime, func() { _ = raw.Close() })
	go func() {
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-lifetime.Done():
				return
			case <-ticker.C:
				// Closing the connection also releases a blocked SSH session wait.
				timeout := time.AfterFunc(5*time.Second, func() { _ = raw.Close() })
				_, _, err := client.SendRequest("keepalive@openssh.com", true, nil)
				timeout.Stop()
				if err != nil {
					_ = raw.Close()
					return
				}
			}
		}
	}()
	return client, func() {
		stop()
		stopOnCancel()
		_ = client.Close()
	}, nil
}

func (h *sshHost) readCommand(ctx context.Context, command string, limit int64) ([]byte, error) {
	client, closeClient, err := h.connect(ctx)
	if err != nil {
		return nil, err
	}
	defer closeClient()
	session, err := client.NewSession()
	if err != nil {
		return nil, err
	}
	defer session.Close()
	stdout, err := session.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := session.Start(command); err != nil {
		return nil, err
	}
	raw, err := io.ReadAll(io.LimitReader(stdout, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > limit {
		return nil, errors.New("metrics response exceeded its limit")
	}
	if err := session.Wait(); err != nil {
		return nil, err
	}
	return raw, nil
}

func quoteShell(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

const uploadCommand = `umask 077
file=$(mktemp /tmp/homeserver.XXXXXXXXXX) || exit 125
trap 'rm -f -- "$file"' EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM
cat > "$file" || exit 125
bash -- "$file" </dev/null`

func (a *app) executeRun(action action, id string) {
	client, closeClient, err := a.host.connect(a.ctx)
	if err != nil {
		a.store.finish(id, "start_error", nil, "Could not connect to the host.")
		logHostError("script connection", err)
		return
	}
	defer closeClient()
	session, err := client.NewSession()
	if err != nil {
		a.store.finish(id, "start_error", nil, "Could not open an SSH session.")
		logHostError("script session", err)
		return
	}
	defer session.Close()

	command := "bash -- " + quoteShell(action.Path) + " </dev/null"
	if action.Source == "content" {
		command = "sh -c " + quoteShell(uploadCommand)
		session.Stdin = bytes.NewReader(action.Contents)
	}
	session.Stdout = runWriter{a.store, id, "stdout"}
	session.Stderr = runWriter{a.store, id, "stderr"}
	if err := session.Start(command); err != nil {
		if strings.HasPrefix(err.Error(), "ssh: command ") && strings.HasSuffix(err.Error(), " failed") {
			a.store.finish(id, "start_error", nil, "The host rejected the command.")
		} else {
			// A loss during the exec request is ambiguous too.
			a.store.finish(id, "unknown", nil, "The host did not report an exit status.")
		}
		logHostError("script start", err)
		return
	}
	if err := session.Wait(); err != nil {
		var exit *ssh.ExitError
		if errors.As(err, &exit) {
			code := exit.ExitStatus()
			a.store.finish(id, "failed", &code, "")
			return
		}
		a.store.finish(id, "unknown", nil, "The host did not report an exit status.")
		return
	}
	code := 0
	a.store.finish(id, "succeeded", &code, "")
}
