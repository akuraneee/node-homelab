package config

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

var ID = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$")
var teamDomain = regexp.MustCompile("^[a-z0-9][a-z0-9-]*[.]cloudflareaccess[.]com$")

type Auth struct {
	Mode             string   `yaml:"mode"`
	User             string   `yaml:"user"`
	PasswordHashFile string   `yaml:"password_hash_file"`
	Team             string   `yaml:"team"`
	Audience         string   `yaml:"audience"`
	Administrators   []string `yaml:"administrators"`
}

type Target struct {
	Name           string `yaml:"name"`
	Address        string `yaml:"address"`
	User           string `yaml:"user"`
	KeyFile        string `yaml:"key_file"`
	KnownHostsFile string `yaml:"known_hosts_file"`
}

type Command struct {
	Target     string            `yaml:"target"`
	Executable string            `yaml:"executable"`
	Args       []string          `yaml:"args"`
	Directory  string            `yaml:"directory"`
	Timeout    int               `yaml:"timeout_seconds"`
	Lock       string            `yaml:"lock"`
	Env        map[string]string `yaml:"environment"`
}

type Config struct {
	Listen            string             `yaml:"listen"`
	Origin            string             `yaml:"origin"`
	Database          string             `yaml:"database"`
	Auth              Auth               `yaml:"auth"`
	HostSocket        string             `yaml:"host_socket"`
	DockerSocket      string             `yaml:"docker_bridge_socket"`
	DockerWrites      bool               `yaml:"docker_writes"`
	ActionsEnabled    bool               `yaml:"actions_enabled"`
	RunnerSocket      string             `yaml:"runner_socket"`
	LockDir           string             `yaml:"lock_directory"`
	ScriptDirectory   string             `yaml:"script_directory"`
	TerminalEnabled   bool               `yaml:"terminal_enabled"`
	TerminalHosts     map[string]Target  `yaml:"terminal_hosts"`
	ActionHosts       map[string]Target  `yaml:"action_hosts"`
	Commands          map[string]Command `yaml:"commands"`
	Retention         int                `yaml:"retention_days"`
	SmartFile         string             `yaml:"smart_snapshot"`
	Mounts            []string           `yaml:"mounts"`
	NetworkInterfaces []string           `yaml:"network_interfaces"`
}

func Load(path string) (Config, error) {
	c := Config{
		Listen: "127.0.0.1:8080", Origin: "http://127.0.0.1:8080",
		Database: "/data/node.db", Retention: 30, LockDir: "/var/lib/node-runner/locks",
		Auth:       Auth{Mode: "local", User: "admin", PasswordHashFile: "/run/secrets/node_password"},
		HostSocket: "/run/node-host/collector.sock", DockerSocket: "/run/node-docker/bridge.sock",
		RunnerSocket: "/run/node-runner/runner.sock",
	}
	if path != "" {
		f, err := os.Open(path)
		if err != nil {
			return c, err
		}
		defer f.Close()
		decoder := yaml.NewDecoder(f)
		decoder.KnownFields(true)
		if err := decoder.Decode(&c); err != nil {
			return c, err
		}
		if err := decoder.Decode(new(any)); err != io.EOF {
			return c, errors.New("configuration requires a single YAML document")
		}
	}
	if value := os.Getenv("NODE_ORIGIN"); value != "" {
		c.Origin = value
	}
	if value := os.Getenv("NODE_LISTEN"); value != "" {
		c.Listen = value
	}
	if value := os.Getenv("NODE_DB"); value != "" {
		c.Database = value
	}
	return c, nil
}

func (c Config) Validate() error {
	origin, err := url.Parse(c.Origin)
	if err != nil || origin.Host == "" || origin.User != nil || origin.Path != "" || origin.RawQuery != "" || origin.Fragment != "" {
		return errors.New("origin must be an exact origin without a path")
	}
	switch origin.Scheme {
	case "https":
	case "http":
		ip := net.ParseIP(origin.Hostname())
		if origin.Hostname() != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return errors.New("HTTP origin is allowed only on loopback")
		}
	default:
		return errors.New("origin scheme must be HTTPS or loopback HTTP")
	}
	switch c.Auth.Mode {
	case "local":
		if c.Auth.User == "" || c.Auth.PasswordHashFile == "" {
			return errors.New("local authentication requires a user and password hash file")
		}
	case "cloudflare":
		if origin.Scheme != "https" || !teamDomain.MatchString(c.Auth.Team) || c.Auth.Audience == "" || len(c.Auth.Administrators) == 0 {
			return errors.New("Cloudflare authentication requires HTTPS, team domain, audience, and administrators")
		}
	default:
		return errors.New("unknown authentication mode")
	}
	if c.Retention < 1 || c.Retention > 365 {
		return errors.New("retention_days must be 1–365")
	}
	if err := c.ValidateCommands(); err != nil {
		return err
	}
	for _, targets := range []map[string]Target{c.TerminalHosts, c.ActionHosts} {
		for id, target := range targets {
			host, port, err := net.SplitHostPort(target.Address)
			number, portErr := strconv.Atoi(port)
			if !ID.MatchString(id) || err != nil || host == "" || portErr != nil || number < 1 || number > 65535 ||
				!ID.MatchString(target.User) || strings.EqualFold(target.User, "root") || target.User == "0" ||
				!filepath.IsAbs(target.KeyFile) || !filepath.IsAbs(target.KnownHostsFile) {
				return fmt.Errorf("SSH target %q requires a host:port, non-root user, key and known_hosts paths", id)
			}
		}
	}
	if c.TerminalEnabled && len(c.TerminalHosts) == 0 {
		return errors.New("terminal enabled without any SSH targets")
	}
	for id, cmd := range c.Commands {
		if cmd.Target != "local" {
			if _, ok := c.ActionHosts[cmd.Target]; !ok {
				return fmt.Errorf("command %q uses an unknown action host", id)
			}
		}
	}
	return nil
}

func (c Config) ValidateCommands() error {
	if !filepath.IsAbs(c.LockDir) {
		return errors.New("lock_directory must be absolute")
	}
	if c.ScriptDirectory != "" && (!filepath.IsAbs(c.ScriptDirectory) ||
		filepath.Clean(c.ScriptDirectory) != c.ScriptDirectory || c.ScriptDirectory == "/") {
		return errors.New("script_directory must be a clean absolute path to a dedicated directory")
	}
	for id, cmd := range c.Commands {
		if !ID.MatchString(id) || !ID.MatchString(cmd.Lock) || !filepath.IsAbs(cmd.Executable) ||
			!filepath.IsAbs(cmd.Directory) || cmd.Timeout < 1 || cmd.Timeout > 86400 || len(cmd.Args) > 128 {
			return fmt.Errorf("invalid command definition %q", id)
		}
		for key, value := range cmd.Env {
			if strings.ContainsAny(key, "=\x00") || key == "" || strings.ContainsRune(value, 0) {
				return fmt.Errorf("invalid environment for command %q", id)
			}
		}
	}
	return nil
}
