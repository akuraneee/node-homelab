package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestStrictConfigurationAndOrigin(t *testing.T) {
	c, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	c.Origin = "http://192.168.1.20:8080"
	if err := c.Validate(); err == nil {
		t.Fatal("plain HTTP LAN origin accepted")
	}
	c.Origin = "https://node.example.net"
	c.TerminalEnabled = true
	c.TerminalHosts = map[string]Target{"target": {Address: "192.168.1.20:22", User: "root", KeyFile: "/run/secrets/id", KnownHostsFile: "/run/secrets/known"}}
	if err := c.Validate(); err == nil {
		t.Fatal("root terminal account accepted")
	}
	path := filepath.Join(t.TempDir(), "config.yaml")
	for _, body := range []string{"typo: true\n", "retention_days: 30\n---\nretention_days: 30\n"} {
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(path); err == nil {
			t.Fatalf("invalid YAML accepted: %q", body)
		}
	}
}
