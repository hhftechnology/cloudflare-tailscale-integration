package manager

import (
	"database/sql"
	_ "modernc.org/sqlite"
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
