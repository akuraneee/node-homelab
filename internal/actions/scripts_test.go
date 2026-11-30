package actions

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"node.local/node/internal/config"
	"node.local/node/internal/ipc"
	"node.local/node/internal/store"
)

func TestScriptCommandRejectsPathsAndNonScriptNames(t *testing.T) {
	for _, id := range []string{"import.sh", "script:../import.sh", "script:/bin/sh", "script:sub/import.sh", "script:import.sh;id", "script:.sh"} {
		if _, ok := scriptCommand(id); ok {
			t.Errorf("accepted %q", id)
		}
	}
	if c, ok := scriptCommand("script:import.sh"); !ok || c.Target != "local" || c.Lock != "script-import" {
		t.Fatalf("unexpected command: %+v", c)
	}
}

func TestDiscoveryRejectsRunnerOwnedFilesAndSymlinks(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "import.sh")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0555); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path, filepath.Join(dir, "linked.sh")); err != nil {
		t.Fatal(err)
	}
	if safeScriptDirectory(dir) {
		t.Fatal("runner-owned directory was allowed")
	}
	for _, id := range []string{"script:import.sh", "script:linked.sh"} {
		if _, ok := resolveScript(dir, id); ok {
			t.Errorf("accepted %q", id)
		}
	}
}

func TestActionServiceKeepsRegisteredCommandsWithUnconfiguredDiscovery(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Config{
		RunnerSocket: filepath.Join(dir, "runner.sock"),
		Commands:     map[string]config.Command{"import": {Target: "local", Timeout: 30}},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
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
	if actual := service.Commands(ctx); !slices.Equal(actual, []CommandInfo{{"import", "local", 30}}) {
		t.Fatalf("unexpected catalog: %+v", actual)
	}
	if _, err := service.Save(Shortcut{Command: "script:import.sh", Name: "Import"}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("unlisted script was accepted: %v", err)
	}
}

func TestActionServiceSavesAndRunsDiscoveredScript(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Config{RunnerSocket: filepath.Join(dir, "runner.sock")}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	listener, err := ipc.Listen(cfg.RunnerSocket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	const script = "script:import.sh"
	runner := cfg
	// Use a disposable runner transport with a catalog entry. The filesystem
	// permission tests separately cover what the native runner may discover.
	runner.Commands = map[string]config.Command{
		script: {Target: "local", Executable: "/bin/echo", Args: []string{"imported"}, Directory: dir, Timeout: 3, Lock: "script-import"},
	}
	runner.LockDir = dir
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			func() {
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(time.Second))
				var request startMessage
				if err := json.NewDecoder(conn).Decode(&request); err != nil {
					return
				}
				if request.ListScripts {
					_ = json.NewEncoder(conn).Encode(scriptCatalog{Scripts: []string{script}})
					return
				}
				if c, ok := runner.Commands[request.Command]; ok {
					encoder := json.NewEncoder(conn)
					_ = encoder.Encode(execute(ctx, runner.LockDir, c, func(event Event) error { return encoder.Encode(event) }))
				}
			}()
		}
	}()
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
	if actual := service.Commands(ctx); !slices.Equal(actual, []CommandInfo{{script, "local", scriptTimeout}}) {
		t.Fatalf("unexpected catalog: %+v", actual)
	}
	item, err := service.Save(Shortcut{Command: script, Name: "Import"})
	if err != nil {
		t.Fatal(err)
	}
	run, err := service.Start(item.ID, "admin", false)
	if err != nil {
		t.Fatal(err)
	}
	service.Wait()
	events, done, err := service.Events(run.ID, 0)
	if err != nil || !done || len(events) != 2 || events[0].Text != "imported\n" || events[1].Status != "succeeded" {
		t.Fatalf("unexpected events: %+v, done: %v, error: %v", events, done, err)
	}
}
