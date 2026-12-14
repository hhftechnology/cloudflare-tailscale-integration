package manager

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hhftechnology/cloudflare-tailscale-integration/internal/auth"
)

func TestLegacyDraftImport(t *testing.T) {
	legacyEnv(t, map[string]string{
		"ENABLE_TAILSCALE": "true", "TAILSCALE_AUTH_KEY": "synthetic-key", "TARGET_PORTS": "8100,8101",
		"ENABLE_CLOUDFLARE": "true", "CLOUDFLARE_TUNNEL_TOKEN": "synthetic-token",
	})
	for _, name := range []string{"CTI_AGENT_SOCKET", "CTI_OIDC_ISSUER", "CTI_TRUSTED_PROXIES", "CTI_SETUP_TOKEN_FILE"} {
		t.Setenv(name, "")
	}
	t.Setenv("CTI_SETUP_TOKEN", strings.Repeat("x", 36))
	dir := t.TempDir()
	open := func() *Server {
		s, err := Open(dir, make([]byte, 32))
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := open()
	defer func() { s.Close() }()
	req := httptest.NewRequest("POST", "/api/v1/legacy", nil)
	user := &auth.User{ID: "test", Role: "operator"}
	if _, err := s.dispatch(req, user, "legacy"); err != denied {
		t.Fatal("operator may not import")
	}
	user.Role = "admin"
	call := func(action string) string {
		t.Helper()
		res, err := s.dispatch(req, user, action)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(res)
		if err != nil || strings.Contains(string(raw), "synthetic-") {
			t.Fatal("invalid or unredacted API response")
		}
		return string(raw)
	}
	if !strings.Contains(call("state"), `"migrationRequired":true`) {
		t.Fatal("legacy settings must require migration on first launch")
	}
	for _, action := range []string{"draft", "apply", "preview", "adopt"} {
		if _, err := s.dispatch(req, user, action); err == nil || !strings.Contains(err.Error(), "Migration required") {
			t.Fatalf("%s could bypass migration: %v", action, err)
		}
	}
	call("legacy")
	var imported system
	if err := s.get("state", &imported); err != nil || imported.Draft == nil {
		t.Fatal("missing legacy draft")
	}
	req.SetPathValue("id", imported.Draft.ID)
	call("discard")
	if !strings.Contains(call("state"), "migrationRequired") {
		t.Fatal("discard bypassed mandatory migration")
	}
	call("legacy")
	var value []byte
	if err := s.db.QueryRow("SELECT value FROM manager_state WHERE name='state'").Scan(&value); err != nil || strings.Contains(string(value), "synthetic-") {
		t.Fatal("missing or unencrypted draft")
	}
	s.Close()
	t.Setenv("TARGET_PORTS", "9999")
	s = open()
	if _, err := s.dispatch(req, user, "legacy"); err == nil {
		t.Fatal("overwrote existing draft")
	}
	var state system
	if err := s.get("state", &state); err != nil || state.Draft == nil || len(state.Current.Connectors) > 0 || len(state.Current.Routes) > 0 {
		t.Fatal("draft was lost or activated on reopen")
	}
	if state.Draft.connector("legacy-tailscale").AuthKey != "synthetic-key" || state.Draft.connector("legacy-cloudflare").Token != "synthetic-token" {
		t.Fatal("encrypted credentials missing on reopen")
	}
	if strings.Contains(call("state"), "migrationRequired") {
		t.Fatal("persisted draft must allow review")
	}
	req.SetPathValue("id", state.Draft.ID)
	review := call("preview")
	if !strings.Contains(review, "tcp://app:8100") || !strings.Contains(review, "tcp://app:8101") || strings.Contains(review, "tcp://app:9999") {
		t.Fatal("preview lost the original port mapping")
	}
	if len(s.Runtime.nodes) != 0 {
		t.Fatal("preview activated a connector")
	}
	// Simulate a populated installation with no open draft.
	state.Draft = nil
	state.Current.Version = 1
	state.Current.Services = []Service{{ID: "edited", Name: "Edited", Target: "tcp://edited:5000"}}
	if err := s.save(&state); err != nil {
		t.Fatal(err)
	}
	if _, err := s.dispatch(req, user, "legacy"); err == nil {
		t.Fatal("accepted import after the initial configuration")
	}
	if view := call("state"); !strings.Contains(view, "tcp://edited:5000") || strings.Contains(view, "migrationRequired") {
		t.Fatal("legacy variables overwrote an existing service")
	}
}
