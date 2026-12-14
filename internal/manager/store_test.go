package manager

import (
	"database/sql"
	_ "modernc.org/sqlite"
	"path/filepath"
	"strings"
	"testing"
)

func TestConfidentialStore(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	s, err := newStore(db, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	if err = s.put("x", sample()); err != nil {
		t.Fatal(err)
	}
	var v string
	if err = db.QueryRow("select value from manager_state where name='x'").Scan(&v); err != nil || strings.Contains(v, "private") {
		t.Fatal("secret in store", err)
	}
	var c Config
	if err = s.get("x", &c); err != nil || c.Connectors[0].AuthKey != "private" {
		t.Fatal(err)
	}
	if _, err = newStore(db, []byte(strings.Repeat("z", 32))); err == nil {
		t.Fatal("accepted wrong key")
	}
	if _, err = db.Exec("update manager_state set name='y' where name='x'"); err != nil {
		t.Fatal(err)
	}
	if s.get("y", &c) == nil {
		t.Fatal("replayed under different key")
	}
}

func TestStoreVersionAndClosedDatabase(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	if _, err := newStore(db, nil); err == nil || !strings.Contains(err.Error(), "32 byte key") {
		t.Fatalf("invalid key: %v", err)
	}
	if _, err := db.Exec("PRAGMA user_version = 2"); err != nil {
		t.Fatal(err)
	}
	key := make([]byte, 32)
	if _, err := newStore(db, key); err == nil || !strings.Contains(err.Error(), "newer database version") {
		t.Fatalf("future version: %v", err)
	}
	if _, err := db.Exec("PRAGMA user_version = 0"); err != nil {
		t.Fatal(err)
	}
	s, err := newStore(db, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.put("invalid", make(chan int)); err == nil {
		t.Fatal("stored unmarshalable value")
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := newStore(db, key); err == nil {
		t.Fatal("opened a closed store")
	}
	if err := s.put("state", "new"); err == nil {
		t.Fatal("saved to a closed store")
	}
}

func TestStoreRejectsReadOnlyUninitializedDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE unrelated(x INT)"); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	readOnly, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer readOnly.Close()
	if _, err := newStore(readOnly, make([]byte, 32)); err == nil {
		t.Fatal("initialized the schema on a read-only database")
	}
	var tables int
	if err := readOnly.QueryRow("SELECT count(*) FROM sqlite_master WHERE name='manager_state'").Scan(&tables); err != nil || tables != 0 {
		t.Fatalf("migration partially wrote the schema: count=%d, %v", tables, err)
	}
}
