package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/crypto/bcrypt"
	"golang.org/x/term"
)

type config struct {
	listen, origin, passwordHash, dataDir   string
	sshAddress, sshUser, keyFile, hostsFile string
	hostLabel, netInterface                 string
	secureCookies                           bool
}

func envDefault(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func loadConfig() (config, error) {
	c := config{
		listen:       envDefault("APP_LISTEN", ":3000"),
		origin:       strings.TrimSuffix(os.Getenv("APP_ORIGIN"), "/"),
		passwordHash: os.Getenv("APP_PASSWORD_HASH"),
		dataDir:      envDefault("APP_DATA_DIR", "/data"),
		sshAddress:   os.Getenv("SSH_ADDRESS"),
		sshUser:      os.Getenv("SSH_USER"),
		keyFile:      envDefault("SSH_KEY_FILE", "/run/ssh/id_ed25519"),
		hostsFile:    envDefault("SSH_KNOWN_HOSTS", "/run/ssh/known_hosts"),
		hostLabel:    os.Getenv("HOST_LABEL"),
		netInterface: os.Getenv("NETWORK_INTERFACE"),
	}
	origin, err := url.Parse(c.origin)
	if err != nil || origin.Hostname() == "" || origin.User != nil || origin.Path != "" ||
		origin.RawQuery != "" || origin.ForceQuery || origin.Fragment != "" ||
		c.origin != origin.Scheme+"://"+origin.Host {
		return c, errors.New("APP_ORIGIN must be the exact dashboard origin, such as https://home.example.com")
	}
	c.secureCookies = origin.Scheme == "https"
	if !c.secureCookies && !(origin.Scheme == "http" && (origin.Hostname() == "localhost" || origin.Hostname() == "127.0.0.1" || origin.Hostname() == "::1")) {
		return c, errors.New("APP_ORIGIN must use HTTPS or a local loopback address")
	}
	if _, err := bcrypt.Cost([]byte(c.passwordHash)); err != nil {
		return c, errors.New("APP_PASSWORD_HASH must be a bcrypt password hash")
	}
	host, port, err := net.SplitHostPort(c.sshAddress)
	if err != nil || host == "" || port == "" || c.sshUser == "" {
		return c, errors.New("set SSH_ADDRESS as host:port and set SSH_USER")
	}
	if c.hostLabel == "" {
		c.hostLabel = host
	}
	return c, nil
}

func hashPassword() error {
	var password []byte
	if term.IsTerminal(int(os.Stdin.Fd())) {
		fmt.Fprint(os.Stderr, "Password: ")
		line, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return err
		}
		password = line
	} else {
		// Read one line so setup can supply the password through stdin.
		reader := bufio.NewReader(os.Stdin)
		line, err := reader.ReadString('\n')
		if err != nil && len(line) == 0 {
			return errors.New("provide a password on stdin")
		}
		password = []byte(strings.TrimSuffix(line, "\n"))
	}
	if len(password) < 12 {
		return errors.New("use a password of at least 12 bytes")
	}
	hash, err := bcrypt.GenerateFromPassword(password, 12)
	if err != nil {
		return err
	}
	fmt.Println(string(hash))
	return nil
}

func serve() error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	host, err := newSSHHost(cfg)
	if err != nil {
		return err
	}
	store, err := openStore(filepath.Clean(cfg.dataDir))
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	a := newApp(ctx, cfg, host, store)
	go a.metrics.poll(ctx, host, cfg.netInterface)
	go a.metrics.pollStorage(ctx, host)
	go store.checkpoint(ctx)
	server := &http.Server{
		Addr: cfg.listen, Handler: a.routes(),
		ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 60 * time.Second,
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	serverStopped := make(chan error, 1)
	go func() { serverStopped <- server.ListenAndServe() }()
	log.Printf("Dashboard listening on %s for %s", cfg.listen, cfg.origin)
	select {
	case err := <-serverStopped:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdown)
	}
	a.waitRuns()
	store.flush()
	return nil
}

func main() {
	log.SetFlags(log.LstdFlags | log.LUTC)
	var err error
	if len(os.Args) > 1 && os.Args[1] == "hash-password" {
		err = hashPassword()
	} else {
		err = serve()
	}
	if err != nil {
		log.Fatal(err)
	}
}
