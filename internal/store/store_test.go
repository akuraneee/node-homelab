package store

import (
	"path/filepath"
	"testing"
)

func TestBackupRestoreRevokesSessions(t *testing.T) {
	dir := t.TempDir()
	original, backup, restored := filepath.Join(dir, "db"), filepath.Join(dir, "backup"), filepath.Join(dir, "restored")
	db, err := Open(original)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("INSERT INTO sessions VALUES('token','csrf',9999999999)"); err != nil {
		t.Fatal(err)
	}
	if err := db.Audit("admin", "test", "", "success"); err != nil {
		t.Fatal(err)
	}
	if err := db.Backup(backup); err != nil {
		t.Fatal(err)
	}
	if err := db.Backup(backup); err == nil {
		t.Fatal("backup overwrote existing file")
	}
	if err := Restore(backup, restored); err != nil {
		t.Fatal(err)
	}
	recovered, err := Open(restored)
	if err != nil {
		t.Fatal(err)
	}
	defer recovered.Close()
	var count int
	if err := recovered.QueryRow("SELECT count(*) FROM sessions").Scan(&count); err != nil || count != 0 {
		t.Fatalf("active sessions after restore: %d %v", count, err)
	}
	if rows, err := recovered.AuditHistory(); err != nil || len(rows) != 1 || rows[0].Actor != "admin" {
		t.Fatalf("unexpected audit: %v %v", rows, err)
	}
}
