package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
	"node.local/node/internal/actions"
	"node.local/node/internal/auth"
	"node.local/node/internal/config"
	"node.local/node/internal/docker"
	"node.local/node/internal/host"
	"node.local/node/internal/ipc"
	"node.local/node/internal/store"
	"node.local/node/internal/web"
	"node.local/node/ui"
)

func envOr(key, value string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return value
}
func handleHTTP(ctx context.Context, l net.Listener, h http.Handler) error {
	server := http.Server{Handler: h, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, IdleTimeout: 45 * time.Second, MaxHeaderBytes: 32 << 10, BaseContext: func(net.Listener) context.Context { return ctx }}
	stop := context.AfterFunc(ctx, func() { _ = server.Close() })
	defer stop()
	if err := server.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
func databaseLock(name string) (func(), error) {
	fd, err := unix.Open(name+".lock", unix.O_CREAT|unix.O_RDWR|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		unix.Close(fd)
		return nil, errors.New("database is locked by another NODE process")
	}
	return func() { _ = unix.Close(fd) }, nil
}
func execute(ctx context.Context, mode string, args []string) error {
	flags := flag.NewFlagSet(mode, flag.ContinueOnError)
	file := flags.String("config", os.Getenv("NODE_CONFIG"), "path to NODE YAML")
	switch mode {
	case "hash-password":
		if err := flags.Parse(args); err != nil {
			return err
		}
		if flags.NArg() != 0 {
			return errors.New("provide the password on standard input")
		}
		buffer := bufio.NewReader(io.LimitReader(os.Stdin, 1027))
		password, err := buffer.ReadString('\n')
		if err != nil && err != io.EOF {
			return err
		}
		hash, err := auth.NewHash(strings.TrimSuffix(strings.TrimSuffix(password, "\n"), "\r"))
		if err == nil {
			fmt.Println(hash)
		}
		return err
	case "health":
		url := flags.String("url", "http://127.0.0.1:8080/healthz", "loopback health URL")
		socket := flags.String("socket", "", "Docker bridge socket")
		if err := flags.Parse(args); err != nil {
			return err
		}
		client := &http.Client{Timeout: 3 * time.Second}
		if *socket != "" {
			client = ipc.Client(*socket, 3*time.Second)
			*url = "http://node/healthz"
		}
		req, err := http.NewRequestWithContext(ctx, "GET", *url, nil)
		if err != nil {
			return err
		}
		res, err := client.Do(req)
		if err != nil {
			return err
		}
		defer res.Body.Close()
		if res.StatusCode != 200 {
			return fmt.Errorf("unhealthy HTTP status %d", res.StatusCode)
		}
		return nil
	case "docker-bridge":
		socket := flags.String("socket", "/run/node-docker/bridge.sock", "bridge listen socket")
		engine := flags.String("engine", "/var/run/docker.sock", "Docker Engine socket")
		if err := flags.Parse(args); err != nil {
			return err
		}
		listener, err := ipc.Listen(*socket)
		if err != nil {
			return err
		}
		defer listener.Close()
		return handleHTTP(ctx, listener, docker.NewBridge(*engine).Handler())
	case "smart-snapshot":
		output := flags.String("output", "/var/lib/node-host/smart.json", "snapshot destination")
		if err := flags.Parse(args); err != nil {
			return err
		}
		if os.Geteuid() == 0 {
			_ = os.Setenv("PATH", "/usr/sbin:/usr/bin:/sbin:/bin")
		}
		return host.WriteSMART(ctx, *output, flags.Args())
	case "backup", "restore":
		path := flags.String("file", "", "backup file path")
		replace := flags.Bool("replace", false, "replace an existing offline database")
		if err := flags.Parse(args); err != nil {
			return err
		}
		if *path == "" {
			return errors.New("specify -file")
		}
		c, err := config.Load(*file)
		if err != nil {
			return err
		}
		if mode == "restore" {
			release, err := databaseLock(c.Database)
			if err != nil {
				return err
			}
			defer release()
			if _, err := os.Lstat(c.Database); err == nil && !*replace {
				return errors.New("database exists, use -replace after stopping NODE")
			}
			return store.Restore(*path, c.Database)
		}
		if _, err := os.Stat(c.Database); err != nil {
			return err
		}
		db, err := store.Open(c.Database)
		if err != nil {
			return err
		}
		defer db.Close()
		return db.Backup(*path)
	case "collector", "runner", "runner-stdio":
		if err := flags.Parse(args); err != nil {
			return err
		}
		c, err := config.Load(*file)
		if err != nil {
			return err
		}
		if mode == "collector" {
			listener, err := ipc.Listen(c.HostSocket)
			if err != nil {
				return err
			}
			defer listener.Close()
			return handleHTTP(ctx, listener, host.NewCollector(c).Handler())
		}
		if os.Geteuid() == 0 {
			return errors.New("the actions runner requires a dedicated non-root account")
		}
		if err := c.ValidateCommands(); err != nil {
			return err
		}
		_ = unix.Umask(0007)
		if mode == "runner-stdio" {
			if os.Getenv("SSH_ORIGINAL_COMMAND") != actions.RemoteCommand {
				return errors.New("unsupported SSH runner command")
			}
			actions.Serve(ctx, c, os.Stdin, os.Stdout)
			return nil
		}
		listener, err := ipc.Listen(c.RunnerSocket)
		if err != nil {
			return err
		}
		defer listener.Close()
		return actions.Listen(ctx, c, listener)
	case "serve":
		if err := flags.Parse(args); err != nil {
			return err
		}
		c, err := config.Load(*file)
		if err != nil {
			return err
		}
		if err := c.Validate(); err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(c.Database), 0700); err != nil {
			return err
		}
		release, err := databaseLock(c.Database)
		if err != nil {
			return err
		}
		defer release()
		db, err := store.Open(c.Database)
		if err != nil {
			return err
		}
		defer db.Close()
		authService, err := auth.Open(c, db)
		if err != nil {
			return err
		}
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		actionService, err := actions.Open(ctx, c, db)
		if err != nil {
			return err
		}
		monitor := host.NewMonitor(c, db)
		app := web.New(c, db, authService, monitor, actionService, ui.Assets())
		listener, err := net.Listen("tcp", c.Listen)
		if err != nil {
			return err
		}
		defer listener.Close()
		go monitor.Run(ctx)
		go app.Run(ctx)
		go cleanup(ctx, db, c.Retention)
		slog.Info("NODE started", "listen", listener.Addr(), "origin", c.Origin, "auth", c.Auth.Mode)
		err = handleHTTP(ctx, listener, app.Handler())
		cancel()
		actionService.Wait()
		return err
	default:
		return errors.New("use serve, collector, docker-bridge, runner, runner-stdio, smart-snapshot, hash-password, backup, restore or health")
	}
}
func cleanup(ctx context.Context, db *store.DB, retentionDays int) {
	tick := time.NewTicker(time.Hour)
	defer tick.Stop()
	for {
		if _, err := db.ExecContext(ctx, "DELETE FROM sessions WHERE expires<=unixepoch()"); err != nil && ctx.Err() == nil {
			slog.Warn("session cleanup", "error", err)
		}
		if _, err := db.ExecContext(ctx, "DELETE FROM metrics WHERE ts<?", time.Now().AddDate(0, 0, -retentionDays).Unix()); err != nil && ctx.Err() == nil {
			slog.Warn("metrics cleanup", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
func main() {
	_ = unix.Umask(0077)
	// Shared runtime directories should be provisioned by the service manager.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	mode := envOr("NODE_MODE", "serve")
	args := os.Args[1:]
	if len(args) > 0 {
		mode = args[0]
		args = args[1:]
	}
	if err := execute(ctx, mode, args); err != nil {
		slog.Error("NODE", "error", err)
		os.Exit(1)
	}
}
