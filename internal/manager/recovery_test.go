package manager

import (
	"context"
	"errors"
	"github.com/hhftechnology/cloudflare-tailscale-integration/internal/auth"
	cf "github.com/hhftechnology/cloudflare-tailscale-integration/internal/cloudflare"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type stubWorker struct {
	actions []string
	fail    bool
}

func (w *stubWorker) Set(_ context.Context, x Connector, c Config, _ bool) error {
	action := "start"
	if !x.Enabled {
		action = "stop"
	}
	if c.connector(x.ID).ID == "" {
		action = "remove"
	}
	w.actions = append(w.actions, action+":"+x.ID)
	if w.fail {
		return errors.New("offline")
	}
	return nil
}
func (w *stubWorker) Status(string) string { return "active" }

func TestRestoreWorkerAndPreventLostRetry(t *testing.T) {
	t.Setenv("CTI_SETUP_TOKEN", strings.Repeat("a", 32))
	s, e := Open(t.TempDir(), make([]byte, 32))
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	fake := &stubWorker{fail: true}
	s.Runtime.worker = fake
	prior := empty()
	prior.Connectors = []Connector{{ID: "old", Kind: "advanced", Name: "Removed", Hostname: "removed", Enabled: true}}
	current := empty()
	current.Connectors = []Connector{{ID: "new", Name: "Disabled", Kind: "advanced", Hostname: "new"}}
	saved := system{Current: current, Paused: map[string]bool{}, History: []Operation{{ID: "op", Status: "interrupted"}}, Last: &job{Previous: prior, Review: review{}, Done: map[string]bool{}}}
	if e = s.save(&saved); e != nil {
		t.Fatal(e)
	}
	if e = s.Restore(); e != nil {
		t.Fatal(e)
	}
	s.background.Wait()
	if strings.Join(fake.actions, ",") != "remove:old,stop:new" {
		t.Errorf("incomplete worker recovery: %v", fake.actions)
	}
	if e = s.get("state", &saved); e != nil {
		t.Fatal(e)
	}
	user := &auth.User{ID: "admin", Role: "admin"}
	draft := current
	saved.Draft = &draft
	if _, err := s.preview(context.Background(), &saved, user); err == nil {
		t.Fatal("replaced unresolved removal")
	}
	fake.fail = false
	req := httptest.NewRequest("POST", "/", nil)
	req.SetPathValue("id", "op")
	if _, err := s.dispatch(req, user, "retry"); err != nil {
		t.Fatal(err)
	}
	s.background.Wait()
	if err := s.get("state", &saved); err != nil || saved.History[0].Status != "success" {
		t.Fatalf("retry not saved %v", err)
	}
}
func TestPendingTunnel(t *testing.T) {
	t.Setenv("CTI_SETUP_TOKEN", strings.Repeat("a", 32))
	c := empty()
	c.Connectors = []Connector{{ID: "c", Name: "Cloud", Kind: "cloudflare", Mode: "managed", AccountID: "a", TunnelID: "t", ZoneID: "z", APIToken: "a"}}
	st := system{Current: c, Draft: &c, History: []Operation{{Status: "partial"}}, Last: &job{Done: map[string]bool{}, Review: review{Remote: map[string]cf.Snapshot{"c": {}}}}}
	s, e := Open(t.TempDir(), make([]byte, 32))
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	if _, err := s.preview(context.Background(), &st, &auth.User{Role: "admin"}); err == nil {
		t.Fatal("orphaned Cloudflare DNS changes")
	}
}
func TestFailedRunToken(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "cloudflared"), []byte("#!/bin/sh\nexit 2\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("CTI_RUN_DIR", dir)
	r := NewRuntime(dir)
	defer r.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	x := Connector{ID: "c", Kind: "cloudflare", Token: "bad", Enabled: true}
	if err := r.Set(ctx, x, empty(), false); err == nil {
		t.Fatal("unready connector accepted")
	}
	if _, ok := r.nodes[x.ID]; ok {
		t.Fatal("failed process retained")
	}
}
