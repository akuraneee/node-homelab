package store

import (
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite"
)

type DB struct{ *sql.DB }

func Open(path string) (*DB, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	u := url.URL{Scheme: "file", Path: path}
	q := u.Query()
	for _, pragma := range []string{"busy_timeout(5000)", "journal_mode(WAL)", "foreign_keys(ON)", "synchronous(NORMAL)"} {
		q.Add("_pragma", pragma)
	}
	u.RawQuery = q.Encode()
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`
		CREATE TABLE IF NOT EXISTS sessions (token TEXT PRIMARY KEY, csrf TEXT NOT NULL, expires INTEGER NOT NULL);
		CREATE TABLE IF NOT EXISTS metrics (ts INTEGER PRIMARY KEY, sample TEXT NOT NULL);
		CREATE TABLE IF NOT EXISTS audit (id INTEGER PRIMARY KEY, ts INTEGER NOT NULL, actor TEXT NOT NULL, action TEXT NOT NULL, target TEXT NOT NULL, result TEXT NOT NULL);
		CREATE TABLE IF NOT EXISTS shortcuts (
			id INTEGER PRIMARY KEY, command TEXT NOT NULL, name TEXT NOT NULL, description TEXT NOT NULL,
			icon TEXT NOT NULL, category TEXT NOT NULL, pinned INTEGER NOT NULL, confirm INTEGER NOT NULL, position INTEGER NOT NULL
		);
		CREATE TABLE IF NOT EXISTS runs (
			id TEXT PRIMARY KEY, shortcut INTEGER NOT NULL, command TEXT NOT NULL, actor TEXT NOT NULL,
			started INTEGER NOT NULL, ended INTEGER, status TEXT NOT NULL, exit_code INTEGER, detail TEXT NOT NULL DEFAULT ''
		);
		CREATE INDEX IF NOT EXISTS runs_recent ON runs(started DESC);
		CREATE INDEX IF NOT EXISTS runs_shortcut ON runs(shortcut, started DESC);
		CREATE INDEX IF NOT EXISTS sessions_expiry ON sessions(expires);
	`)
	if err != nil {
		db.Close()
		return nil, err
	}
	return &DB{db}, nil
}

func (d *DB) Audit(actor, action, target, result string) error {
	_, err := d.Exec("INSERT INTO audit(ts,actor,action,target,result) VALUES(unixepoch(),?,?,?,?)", actor, action, target, result)
	return err
}

type AuditEvent struct {
	Time   int64  `json:"time"`
	Actor  string `json:"actor"`
	Action string `json:"action"`
	Target string `json:"target"`
	Result string `json:"result"`
}

func (d *DB) AuditHistory() ([]AuditEvent, error) {
	rows, err := d.Query("SELECT ts,actor,action,target,result FROM audit ORDER BY id DESC LIMIT 200")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []AuditEvent{}
	for rows.Next() {
		var event AuditEvent
		if err := rows.Scan(&event.Time, &event.Actor, &event.Action, &event.Target, &event.Result); err != nil {
			return nil, err
		}
		items = append(items, event)
	}
	return items, rows.Err()
}

func (d *DB) Backup(path string) error {
	// Reserve the output with restrictive permissions. SQLite accepts an empty file.
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if _, err := d.Exec("VACUUM INTO ?", path); err != nil {
		_ = os.Remove(path)
		return err
	}
	return syncFile(path)
}

func syncFile(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

func (d *DB) RevokeSessions() error {
	_, err := d.Exec("DELETE FROM sessions")
	return err
}

func Restore(source, destination string) error {
	if filepath.Clean(source) == filepath.Clean(destination) {
		return errors.New("source and destination must differ")
	}
	if info, err := os.Stat(source); err != nil {
		return err
	} else if !info.Mode().IsRegular() {
		return errors.New("backup must be a regular file")
	}
	absolute, err := filepath.Abs(source)
	if err != nil {
		return err
	}
	u := url.URL{Scheme: "file", Path: absolute, RawQuery: "mode=ro"}
	raw, err := sql.Open("sqlite", u.String())
	if err != nil {
		return err
	}
	defer raw.Close()
	var integrity string
	if err := raw.QueryRow("PRAGMA quick_check").Scan(&integrity); err != nil {
		return err
	}
	if integrity != "ok" {
		return fmt.Errorf("invalid database: %s", integrity)
	}
	for _, table := range []string{"sessions", "metrics", "audit", "shortcuts", "runs"} {
		var name string
		if err := raw.QueryRow("SELECT name FROM sqlite_master WHERE type='table' AND name=?", table).Scan(&name); err != nil {
			return errors.New("backup is missing NODE tables")
		}
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(destination + suffix); !os.IsNotExist(err) {
			return errors.New("stop NODE and checkpoint SQLite before restoring")
		}
	}
	tmp, err := os.CreateTemp(filepath.Dir(destination), ".node-restore-*")
	if err != nil {
		return err
	}
	path := tmp.Name()
	defer os.Remove(path)
	defer os.Remove(path + "-wal")
	defer os.Remove(path + "-shm")
	if err := tmp.Close(); err != nil {
		return err
	}
	if _, err := raw.Exec("VACUUM INTO ?", path); err != nil {
		return err
	}
	staged, err := Open(path)
	if err != nil {
		return err
	}
	revokeErr := staged.RevokeSessions()
	closeErr := staged.Close()
	if err := errors.Join(revokeErr, closeErr); err != nil {
		return err
	}
	if err := syncFile(path); err != nil {
		return err
	}
	if err := os.Rename(path, destination); err != nil {
		return err
	}
	return syncFile(filepath.Dir(destination))
}
