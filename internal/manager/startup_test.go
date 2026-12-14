package manager

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenFailsWithoutReplacingUnavailableState(t *testing.T) {
	t.Setenv("CTI_SETUP_TOKEN", strings.Repeat("z", 36))
	key := make([]byte, 32)
	t.Run("data directory is a file", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "occupied")
		writeFixture(t, path)
		requireOpenFailure(t, path, key)
	})
	t.Run("database is a directory", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, "manager.db"), 0700); err != nil {
			t.Fatal(err)
		}
		requireOpenFailure(t, dir, key)
	})
	t.Run("database is not SQLite", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "manager.db")
		writeFixture(t, path)
		requireOpenFailure(t, dir, key)
		got, err := os.ReadFile(path)
		if err != nil || string(got) != "not a database" {
			t.Fatalf("original data changed: %q, %v", got, err)
		}
	})
	t.Run("invalid initial setup token", func(t *testing.T) {
		t.Setenv("CTI_SETUP_TOKEN_FILE", "")
		t.Setenv("CTI_SETUP_TOKEN", "too-short")
		requireOpenFailure(t, t.TempDir(), key)
	})
	t.Run("encrypted state is malformed", func(t *testing.T) {
		dir := t.TempDir()
		s, err := Open(dir, key)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.put("state", "invalid manager document"); err != nil {
			s.Close()
			t.Fatal(err)
		}
		if err := s.Restore(); err == nil {
			s.Close()
			t.Fatal("restored a malformed manager document")
		}
		s.Close()
		requireOpenFailure(t, dir, key)
	})
}

func writeFixture(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("not a database"), 0600); err != nil {
		t.Fatal(err)
	}
}

func requireOpenFailure(t *testing.T, path string, key []byte) {
	t.Helper()
	s, err := Open(path, key)
	if s != nil {
		s.Close()
	}
	if err == nil || s != nil {
		t.Fatalf("expected startup to fail without a live server, got %v", err)
	}
}

func TestRestoreCanceledBeforeReconciliation(t *testing.T) {
	t.Setenv("CTI_SETUP_TOKEN", strings.Repeat("z", 36))
	s, err := Open(t.TempDir(), make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	w := &historicalWorker{}
	s.Runtime.worker = w
	if err := s.save(&system{
		Current: Config{Connectors: []Connector{{ID: "node", Kind: "advanced", Enabled: true}}},
	}); err != nil {
		t.Fatal(err)
	}
	s.cancel()
	if err := s.Restore(); err != nil {
		t.Fatal(err)
	}
	s.background.Wait()
	if len(w.actions) != 0 {
		t.Fatalf("dispatched connector changes during shutdown: %v", w.actions)
	}
}

func TestRestoreLeavesUnenrolledConnectorPending(t *testing.T) {
	t.Setenv("CTI_SETUP_TOKEN", strings.Repeat("z", 36))
	s, err := Open(t.TempDir(), make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	st := system{
		Current: Config{Connectors: []Connector{{ID: "node", Kind: "tailscale", Enabled: true}}},
		Last:    &job{Done: map[string]bool{"node": true}},
		History: []Operation{{ID: "operation", Status: "interrupted"}},
	}
	if err := s.save(&st); err != nil {
		t.Fatal(err)
	}
	if err := s.Restore(); err != nil {
		t.Fatal(err)
	}
	s.background.Wait()
	if err := s.get("state", &st); err != nil {
		t.Fatal(err)
	}
	if s.Runtime.Status("node") != "failed" || st.Last.Done["node"] || st.History[0].Status != "interrupted" {
		t.Fatal("restore marked an unenrolled connector complete")
	}
}
