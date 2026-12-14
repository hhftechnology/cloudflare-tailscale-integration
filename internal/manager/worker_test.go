package manager

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hhftechnology/cloudflare-tailscale-integration/internal/advanced"
)

func TestRemoteWorkerLifecycle(t *testing.T) {
	t.Setenv("CTI_AGENT_SOCKET", "")
	if NewWorker() != nil {
		t.Fatal("unexpected worker without a control socket")
	}
	r := NewRuntime(t.TempDir())
	if got := r.WorkerHealth(t.Context(), "node"); got.Status != "unavailable" {
		t.Fatalf("worker health = %q", got.Status)
	}

	dir := t.TempDir()
	socket := filepath.Join(dir, "agent.sock")
	l, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	key := strings.Repeat("x", 40)
	if err := os.WriteFile(filepath.Join(dir, "agent.key"), []byte(key), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CTI_AGENT_SOCKET", socket)
	requests := make(chan advanced.Request, 8)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Header.Get("Authorization") != "Bearer "+key {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if req.URL.Path == "/v1/health/node" && req.Method == http.MethodGet {
			if err := json.NewEncoder(w).Encode(advanced.Health{Status: "healthy"}); err != nil {
				t.Error(err)
			}
			return
		}
		var q advanced.Request
		if req.Method != http.MethodPost || req.URL.Path != "/v1/set" || json.NewDecoder(req.Body).Decode(&q) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		requests <- q
		switch q.ID {
		case "invalid":
			w.WriteHeader(http.StatusBadRequest)
		case "unavailable":
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	})}
	t.Cleanup(func() {
		if err := srv.Close(); err != nil {
			t.Error(err)
		}
	})
	go func() {
		if err := srv.Serve(l); !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("agent service: %v", err)
		}
	}()
	r = NewRuntime(t.TempDir())
	node := Connector{ID: "node", Hostname: "test-node", Enabled: true, AdvertiseRoutes: "10.2.0.0/24, 10.3.0.0/24"}
	desired := Config{
		Connectors: []Connector{node},
		Services:   []Service{{ID: "web", Target: "http://app:8000"}},
		Routes:     []Route{{ConnectorID: "node", ServiceID: "web", Port: 8001}},
	}
	for _, tt := range []struct {
		operation string
		enabled   bool
		restart   bool
		cfg       Config
		status    string
	}{
		{advanced.Run, true, false, desired, "active"},
		{advanced.Restart, true, true, desired, "active"},
		{advanced.Stop, false, false, desired, "stopped"},
		{advanced.Remove, false, false, Config{}, "stopped"},
	} {
		node.Enabled = tt.enabled
		if err := r.worker.Set(t.Context(), node, tt.cfg, tt.restart); err != nil {
			t.Fatalf("%s: %v", tt.operation, err)
		}
		var got advanced.Request
		select {
		case got = <-requests:
		default:
			t.Fatalf("%s did not send a request", tt.operation)
		}
		if got.Operation != tt.operation || got.ID != "node" || r.worker.Status("node") != tt.status {
			t.Fatalf("%s: wrong request or status: %+v", tt.operation, got)
		}
		if tt.enabled {
			if s := got.Settings; s == nil || s.Hostname != "test-node" || s.AdvertiseRoutes != "10.2.0.0/24,10.3.0.0/24" ||
				len(s.Routes) != 1 || s.Routes[0] != (advanced.Route{Port: 8001, Target: "app:8000"}) {
				t.Fatalf("%s: wrong settings: %+v", tt.operation, s)
			}
		} else if got.Settings != nil {
			t.Fatalf("%s unexpectedly included settings", tt.operation)
		}
	}
	if got := r.WorkerHealth(t.Context(), "node"); got.Status != "healthy" {
		t.Fatalf("worker health = %q", got.Status)
	}

	for _, tt := range []struct {
		id   string
		code connectorFailureCode
	}{{"invalid", settingsInvalid}, {"unavailable", agentUnavailable}} {
		err := r.worker.Set(t.Context(), Connector{ID: tt.id}, Config{}, false)
		var failure *connectorFailure
		if !errors.As(err, &failure) || failure.code != tt.code {
			t.Fatalf("%s: unexpected error: %v", tt.id, err)
		}
	}
}

func TestRemoteWorkerRejectsInvalidRouteSettingsBeforeContact(t *testing.T) {
	x := Connector{ID: "node", Enabled: true}
	w := &remoteWorker{}
	for _, tt := range []struct {
		target string
		port   int
	}{{"not an address", 1234}, {"http://app:8000", 0}, {"http://app:8000", 65536}} {
		c := Config{
			Connectors: []Connector{x},
			Services:   []Service{{ID: "web", Target: tt.target}},
			Routes:     []Route{{ConnectorID: x.ID, ServiceID: "web", Port: tt.port}},
		}
		err := w.Set(t.Context(), x, c, false)
		var failure *connectorFailure
		if !errors.As(err, &failure) || failure.code != settingsInvalid {
			t.Fatalf("unexpected error: %v", err)
		}
	}
}
