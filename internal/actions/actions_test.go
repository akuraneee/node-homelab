package actions

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"node.local/node/internal/config"
	"node.local/node/internal/ipc"
	"node.local/node/internal/store"
)

func TestRunnerUsesSharedLockAndCancels(t *testing.T) {
	dir := t.TempDir()
	command := config.Command{Target: "local", Executable: "/bin/sh", Args: []string{"-c", "printf 'started\\n'; sleep 30; printf 'unexpected\\n'"}, Directory: dir, Lock: "shared", Timeout: 8}
	lock, err := os.OpenFile(filepath.Join(dir, "shared.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	if e := execute(context.Background(), dir, command, func(Event) error { return nil }); e.Status != "busy" {
		t.Fatalf("shared lock bypassed: %+v", e)
	}
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	before := time.Now()
	event := execute(ctx, dir, command, func(v Event) error {
		if strings.Contains(v.Text, "started") {
			cancel()
		}
		return nil
	})
	if event.Status != "cancelled" || time.Since(before) > 3*time.Second {
		t.Fatalf("unexpected cancellation: %+v", event)
	}
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		t.Fatalf("task lock leaked: %v", err)
	}
}

func TestActionServiceRunsFixedArgv(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Config{RunnerSocket: filepath.Join(dir, "runner.sock"), LockDir: dir, Commands: map[string]config.Command{
		"print": {Target: "local", Executable: "/bin/echo", Args: []string{"hello", "$(literal)"}, Directory: dir, Lock: "print", Timeout: 3},
	}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	listener, err := ipc.Listen(cfg.RunnerSocket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() { _ = Listen(ctx, cfg, listener) }()
	db, err := store.Open(filepath.Join(dir, "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	service, err := Open(ctx, cfg, db)
	if err != nil {
		t.Fatal(err)
	}
	defer service.Wait()
	item, err := service.Save(Shortcut{Command: "print", Name: "Print", Confirm: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Start(item.ID, "admin", false); !errors.Is(err, ErrConfirmation) {
		t.Fatalf("confirmation bypassed: %v", err)
	}
	run, err := service.Start(item.ID, "admin", true)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		events, done, err := service.Events(run.ID, 0)
		if err != nil {
			t.Fatal(err)
		}
		if done {
			if len(events) < 2 || events[0].Text != "hello $(literal)\n" || events[len(events)-1].Status != "succeeded" {
				t.Fatalf("unexpected events: %+v", events)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("run did not complete")
}

func TestUnregisteredCommandRejected(t *testing.T) {
	reader, writer := io.Pipe()
	defer reader.Close()
	defer writer.Close()
	go func() { _, _ = io.WriteString(writer, "{\"command\":\"unknown\"}\n") }()
	var result strings.Builder
	Serve(context.Background(), config.Config{}, reader, &result)
	if !strings.Contains(result.String(), "not registered") {
		t.Fatalf("unexpected runner response: %s", result.String())
	}
}
