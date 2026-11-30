package actions

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
	"node.local/node/internal/config"
)

// The colon keeps discovered scripts separate from YAML command IDs.
const scriptPrefix = "script:"
const scriptTimeout = 1800
const maxScriptEntries = 1024

func scriptCommand(id string) (config.Command, bool) {
	name, ok := strings.CutPrefix(id, scriptPrefix)
	stem, shellScript := strings.CutSuffix(name, ".sh")
	if !ok || !shellScript || len(stem) > 57 || !config.ID.MatchString(stem) {
		return config.Command{}, false
	}
	return config.Command{Target: "local", Timeout: scriptTimeout, Lock: "script-" + stem}, true
}

func protectedFromRunner(path string, info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Uid == uint32(os.Geteuid()) {
		return false
	}
	err := unix.Access(path, unix.W_OK)
	return errors.Is(err, unix.EACCES) || errors.Is(err, unix.EROFS)
}

func safeScriptDirectory(dir string) bool {
	if dir == "" {
		return false
	}
	for path := dir; ; path = filepath.Dir(path) {
		info, err := os.Lstat(path)
		if err != nil || !info.IsDir() || !protectedFromRunner(path, info) {
			return false
		}
		if path == "/" {
			return true
		}
	}
}

func resolveScript(dir, id string) (config.Command, bool) {
	c, ok := scriptCommand(id)
	if !ok {
		return config.Command{}, false
	}
	path := filepath.Join(dir, strings.TrimPrefix(id, scriptPrefix))
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&(os.ModeSetuid|os.ModeSetgid) != 0 ||
		!protectedFromRunner(path, info) ||
		unix.Access(path, unix.R_OK|unix.X_OK) != nil {
		return config.Command{}, false
	}
	file, err := os.Open(path)
	if err != nil {
		return config.Command{}, false
	}
	var header [2]byte
	_, err = io.ReadFull(file, header[:])
	_ = file.Close()
	if err != nil || header != [2]byte{'#', '!'} {
		return config.Command{}, false
	}
	c.Executable, c.Directory = path, dir
	return c, true
}

type scriptCatalog struct {
	Scripts []string `json:"scripts"`
}

func listScripts(dir string) scriptCatalog {
	result := scriptCatalog{Scripts: []string{}}
	if !safeScriptDirectory(dir) {
		return result
	}
	f, err := os.Open(dir)
	if err != nil {
		return result
	}
	defer f.Close()
	entries, err := f.ReadDir(maxScriptEntries + 1)
	if (err != nil && err != io.EOF) || len(entries) > maxScriptEntries {
		return result
	}
	for _, entry := range entries {
		id := scriptPrefix + entry.Name()
		if _, ok := resolveScript(dir, id); ok {
			result.Scripts = append(result.Scripts, id)
		}
	}
	return result
}

func (s *Service) localScripts(ctx context.Context) []string {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", s.config.RunnerSocket)
	if err != nil {
		return nil
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	_ = conn.SetDeadline(deadline)
	if err := json.NewEncoder(conn).Encode(startMessage{ListScripts: true}); err != nil {
		return nil
	}
	var catalog scriptCatalog
	if err := json.NewDecoder(io.LimitReader(conn, 128<<10)).Decode(&catalog); err != nil {
		return nil
	}
	return catalog.Scripts
}

func (s *Service) command(id string) (config.Command, bool) {
	if c, ok := s.config.Commands[id]; ok {
		return c, true
	}
	c, ok := scriptCommand(id)
	if ok {
		for _, available := range s.localScripts(s.ctx) {
			if available == id {
				return c, true
			}
		}
	}
	return config.Command{}, false
}
