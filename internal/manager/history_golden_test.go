package manager

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"errors"
	cf "github.com/hhftechnology/cloudflare-tailscale-integration/internal/cloudflare"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// This fixture deliberately writes the original SQLite/state wire format
// rather than using the current store's setup and serialization.
func TestHistoricalSystemUpgradeAndInterruptedRestore(t *testing.T) {
	t.Setenv("CTI_SETUP_TOKEN", strings.Repeat("a", 32))
	dir := t.TempDir()
	key := make([]byte, 32)
	db, err := sql.Open("sqlite", filepath.Join(dir, "manager.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("CREATE TABLE manager_state(name TEXT PRIMARY KEY,value BLOB NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	historicalKey := hmac.New(sha256.New, key)
	historicalKey.Write([]byte("cti/v1/documents"))
	block, err := aes.NewCipher(historicalKey.Sum(nil))
	if err != nil {
		t.Fatal(err)
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		t.Fatal(err)
	}
	historical := `{
		"Current":{"version":4,"connectors":[
			{"id":"live","kind":"advanced","name":"Live","hostname":"live","enabled":true},
			{"id":"paused","kind":"advanced","name":"Paused","hostname":"paused","enabled":true}
		],"services":[],"routes":[]},
		"Owner":"historical-admin",
		"History":[{"id":"op","status":"running","results":[{"id":"gone","status":"pending"}]}],
		"Last":{"Previous":{"connectors":[
			{"id":"gone","kind":"advanced","name":"Gone","hostname":"gone","enabled":true},
			{"id":"completed","kind":"advanced","name":"Completed","hostname":"completed","enabled":true}
		]},"Done":{"completed":true}},
		"Paused":{"paused":true}
	}`
	if _, err := db.Exec("INSERT INTO manager_state VALUES(?,?)", "state",
		aead.Seal(nil, nil, []byte(historical), []byte("state"))); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	withServer := func(run func(*Server)) {
		t.Helper()
		s, err := Open(dir, key)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		run(s)
	}
	check := func(s *Server, removed bool) {
		t.Helper()
		var v int
		if err := s.db.QueryRow("PRAGMA user_version").Scan(&v); err != nil || v != 1 {
			t.Fatalf("expected SQLite version 1, got %d: %v", v, err)
		}
		var st system
		if err := s.get("state", &st); err != nil {
			t.Fatal(err)
		}
		if st.Owner != "historical-admin" || st.Current.Version != 4 || !st.Paused["paused"] ||
			st.History[0].Status != "interrupted" || !st.Last.Done["completed"] ||
			st.Last.Done["gone"] != removed || (st.History[0].Results[0].Status == "success") != removed {
			t.Fatalf("historical state was lost or marked complete prematurely: %+v", st)
		}
	}
	withServer(func(s *Server) {
		check(s, false)
		reconcileHistorical(t, s, true, "remove:gone", "start:live", "stop:paused")
		check(s, false)
	})
	withServer(func(s *Server) {
		check(s, false)
		reconcileHistorical(t, s, false, "remove:gone", "start:live", "stop:paused")
		check(s, true)
	})
	withServer(func(s *Server) {
		check(s, true)
		reconcileHistorical(t, s, false, "start:live", "stop:paused")
	})
}

func reconcileHistorical(t *testing.T, s *Server, failRemoval bool, want ...string) {
	t.Helper()
	fake := &historicalWorker{failRemoval: failRemoval}
	s.Runtime.worker = fake
	if err := s.Restore(); err != nil {
		t.Fatal(err)
	}
	s.background.Wait()
	slices.Sort(fake.actions)
	slices.Sort(want)
	if !slices.Equal(fake.actions, want) {
		t.Fatalf("reconciliation actions = %q, want %q", fake.actions, want)
	}
}

type historicalWorker struct {
	mu          sync.Mutex
	actions     []string
	failRemoval bool
}

func (w *historicalWorker) Set(_ context.Context, c Connector, cfg Config, _ bool) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	action := "start"
	switch {
	case cfg.connector(c.ID).ID == "":
		action = "remove"
	case !c.Enabled:
		action = "stop"
	}
	w.actions = append(w.actions, action+":"+c.ID)
	if action == "remove" && w.failRemoval {
		return errors.New("fixture removal interrupted")
	}
	return nil
}

func (w *historicalWorker) Status(string) string { return "active" }

func TestHistoricalSystemMissingJournalMaps(t *testing.T) {
	t.Setenv("CTI_SETUP_TOKEN", strings.Repeat("a", 32))
	dir := t.TempDir()
	key := make([]byte, 32)
	s, err := Open(dir, key)
	if err != nil {
		t.Fatal(err)
	}
	old := system{
		Current:  empty(),
		Adoption: map[string]cf.Snapshot{"legacy": {}},
		History:  []Operation{{ID: "op", Status: "running"}},
		Last:     &job{Previous: empty()},
	}
	old.Last.Previous.Connectors = []Connector{
		{ID: "gone", Kind: "advanced", Name: "Gone", Hostname: "gone", Enabled: true},
	}
	if err := s.save(&old); err != nil {
		s.Close()
		t.Fatal(err)
	}
	s.Close()
	s, err = Open(dir, key)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	reconcileHistorical(t, s, false, "remove:gone")
	var restored system
	if err := s.get("state", &restored); err != nil {
		t.Fatal(err)
	}
	if restored.Paused == nil || restored.LegacyDraft || restored.History[0].Status != "interrupted" || !restored.Last.Done["gone"] {
		t.Fatal("failed to normalize a historical in-flight operation")
	}
	if _, ok := restored.Adoption["legacy"]; !ok {
		t.Fatal("in-flight adoption was discarded on boot")
	}
}
