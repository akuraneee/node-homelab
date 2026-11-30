package actions

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
	"node.local/node/internal/config"
)

const RemoteCommand = "node-runner-v1"

type Event struct {
	Seq    int64  `json:"seq,omitempty"`
	Type   string `json:"type"`
	Text   string `json:"text,omitempty"`
	Status string `json:"status,omitempty"`
	Exit   *int   `json:"exitCode,omitempty"`
}
type boundedWriter struct{ conn net.Conn }

func (w boundedWriter) Write(data []byte) (int, error) {
	if err := w.conn.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return 0, err
	}
	return w.conn.Write(data)
}

type startMessage struct {
	Command     string `json:"command,omitempty"`
	ListScripts bool   `json:"listScripts,omitempty"`
}
type eventWriter struct {
	stream string
	emit   func(Event) error
}

func (w eventWriter) Write(data []byte) (int, error) {
	size := len(data)
	for len(data) > 0 {
		n := min(len(data), 8192)
		if err := w.emit(Event{Type: w.stream, Text: string(data[:n])}); err != nil {
			return 0, err
		}
		data = data[n:]
	}
	return size, nil
}
func result(status, detail string, exit *int) Event {
	return Event{Type: "complete", Status: status, Text: detail, Exit: exit}
}

func execute(ctx context.Context, dir string, c config.Command, emit func(Event) error) Event {
	lock, err := unix.Open(filepath.Join(dir, c.Lock+".lock"), unix.O_CREAT|unix.O_RDWR|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0660)
	if err != nil {
		return result("failed", "Could not open configured task lock", nil)
	}
	defer unix.Close(lock)
	var info unix.Stat_t
	if unix.Fstat(lock, &info) != nil || info.Mode&unix.S_IFMT != unix.S_IFREG {
		return result("failed", "Task lock is not a regular file", nil)
	}
	if err := unix.Flock(lock, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		if errors.Is(err, unix.EWOULDBLOCK) {
			return result("busy", "Task lock is held by another execution", nil)
		}
		return result("failed", "Could not acquire task lock", nil)
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(c.Timeout)*time.Second)
	defer cancel()
	if ctx.Err() != nil {
		return result("cancelled", "Cancelled before execution", nil)
	}
	cmd := exec.Command(c.Executable, c.Args...)
	cmd.Dir = c.Directory
	env := map[string]string{"PATH": "/usr/local/bin:/usr/bin:/bin", "LANG": "C.UTF-8"}
	for key, v := range c.Env {
		env[key] = v
	}
	keys := make([]string, 0, len(env))
	for key := range env {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		cmd.Env = append(cmd.Env, key+"="+env[key])
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	// Keep the flock held by the executable if the dispatcher exits unexpectedly.
	dup, err := unix.Dup(lock)
	if err != nil {
		return result("failed", "Could not pass the task lock", nil)
	}
	lockFile := os.NewFile(uintptr(dup), "task-lock")
	defer lockFile.Close()
	cmd.ExtraFiles = []*os.File{lockFile}
	cmd.Stdout = eventWriter{"stdout", emit}
	cmd.Stderr = eventWriter{"stderr", emit}
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Start(); err != nil {
		return result("failed", "Could not start registered executable", nil)
	}
	_ = lockFile.Close()
	wait := make(chan error, 1)
	go func() { wait <- cmd.Wait() }()
	var status, detail string
	select {
	case err := <-wait:
		if err == nil {
			status = "succeeded"
		} else {
			status, detail = "failed", "Executable returned an error"
		}
		if errors.Is(err, exec.ErrWaitDelay) {
			_ = unix.Kill(-cmd.Process.Pid, unix.SIGKILL)
			detail = "A child kept the output stream open"
		}
	case <-ctx.Done():
		status, detail = "cancelled", "Execution cancelled"
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			status, detail = "timed_out", "Execution timed out"
		}
		_ = unix.Kill(-cmd.Process.Pid, unix.SIGTERM)
		timer := time.NewTimer(800 * time.Millisecond)
		<-timer.C
		_ = unix.Kill(-cmd.Process.Pid, unix.SIGKILL)
		<-wait
	}
	var code *int
	if cmd.ProcessState != nil && cmd.ProcessState.ExitCode() >= 0 {
		v := cmd.ProcessState.ExitCode()
		code = &v
	}
	return result(status, detail, code)
}
func Serve(ctx context.Context, c config.Config, in io.Reader, out io.Writer) {
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 256), 4096)
	encoder := json.NewEncoder(out)
	var mu sync.Mutex
	emit := func(e Event) error { mu.Lock(); defer mu.Unlock(); return encoder.Encode(e) }
	var request startMessage
	conn, overSocket := in.(net.Conn)
	if overSocket {
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	}
	hasRequest := scanner.Scan()
	if overSocket {
		_ = conn.SetReadDeadline(time.Time{})
	}
	if !hasRequest || json.Unmarshal(scanner.Bytes(), &request) != nil {
		_ = emit(result("failed", "Invalid runner request", nil))
		return
	}
	if overSocket && request.ListScripts && request.Command == "" {
		_ = encoder.Encode(listScripts(c.ScriptDirectory))
		return
	}
	command, ok := c.Commands[request.Command]
	if !ok && overSocket {
		if _, isScript := scriptCommand(request.Command); isScript && safeScriptDirectory(c.ScriptDirectory) {
			command, ok = resolveScript(c.ScriptDirectory, request.Command)
		}
	}
	if !ok || command.Target != "local" {
		_ = emit(result("failed", "Command is not registered on this host", nil))
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		for scanner.Scan() {
			if strings.TrimSpace(scanner.Text()) == "cancel" {
				cancel()
				return
			}
		}
		cancel()
	}()
	_ = emit(execute(ctx, c.LockDir, command, func(e Event) error {
		err := emit(e)
		if err != nil {
			cancel()
		}
		return err
	}))
}

func Listen(ctx context.Context, c config.Config, l net.Listener) error {
	limit := make(chan struct{}, 8)
	stop := context.AfterFunc(ctx, func() { l.Close() })
	defer stop()
	for {
		conn, err := l.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		select {
		case limit <- struct{}{}:
			go func(conn net.Conn) {
				defer func() { <-limit; conn.Close() }()
				Serve(ctx, c, conn, boundedWriter{conn})
			}(conn)
		default:
			_ = conn.SetWriteDeadline(time.Now().Add(time.Second))
			_ = json.NewEncoder(conn).Encode(result("busy", "Host runner is at capacity", nil))
			conn.Close()
		}
	}
}
