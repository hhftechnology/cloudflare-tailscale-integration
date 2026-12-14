package manager

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestConnectorDiagnosticsCoalesceAndKeepLastError(t *testing.T) {
	r := NewRuntime(t.TempDir())
	r.transition("connector", "connecting")
	r.record("connector", "destination_unavailable", "error", "Destination unavailable", "route-a")
	r.record("connector", "destination_unavailable", "error", "Destination unavailable", "route-a")
	r.record("connector", "destination_unavailable", "error", "Destination unavailable", "route-b")
	r.transition("connector", "active")
	out := r.Diagnostics("connector")
	if len(out.Events) != 4 || out.Events[1].Count != 2 || out.Events[1].LastAt.Before(out.Events[1].At) {
		t.Fatalf("unexpected diagnostics: %+v", out)
	}
	if out.LastError == nil || out.LastError.RouteID != "route-b" || r.Status("connector") != "active" {
		t.Fatalf("missing sticky route error: %+v", out.LastError)
	}
	out.LastError.RouteID = "mutated"
	for i := range diagnosticLimit {
		if i%2 == 0 {
			r.transition("connector", "connecting")
		} else {
			r.transition("connector", "active")
		}
	}
	out = r.Diagnostics("connector")
	if len(out.Events) != diagnosticLimit || out.LastError == nil || out.LastError.RouteID != "route-b" {
		t.Fatalf("error was mutated or evicted: %+v", out.LastError)
	}
}

func TestCloudflaredDiagnosticsAllowlistAndRecoveryAfterLongLine(t *testing.T) {
	r := NewRuntime(t.TempDir())
	w := &cloudflaredDiagnostics{emit: func(code, level, message string) {
		r.record("connector", code, level, message, "")
	}}
	for _, piece := range []string{
		`{"message":"Registered tunnel `,
		"connection\",\"url\":\"example.invalid/SECRET\"}\n",
		`{"message":"Registered tunnel connection SECRET"}` + "\n",
		strings.Repeat("X", cloudflaredLineLimit+1),
		`{"message":"Registered tunnel connection"}` + "\n",
		`{"message":"Failed to serve tunnel connection","error":"SECRET","ip":"192.0.2.99"}` + "\n",
		"raw error SECRET\n",
	} {
		n, err := w.Write([]byte(piece))
		if n != len(piece) || err != nil {
			t.Fatalf("short write: %d, %v", n, err)
		}
	}
	got := r.Diagnostics("connector")
	if len(got.TunnelEvents) != 2 || got.TunnelEvents[0].Code != "cloudflare_connected" || got.TunnelEvents[1].Code != "cloudflare_edge_unreachable" {
		t.Fatalf("unexpected classifications: %+v", got)
	}
	b, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"SECRET", "example.invalid", "192.0.2.99"} {
		if strings.Contains(string(b), private) {
			t.Fatalf("diagnostics exposed %s", private)
		}
	}
}

func TestEachDiagnosticsBufferHasItsOwnBudget(t *testing.T) {
	r := NewRuntime(t.TempDir())
	r.record("connector", "running", "info", "Running", "")
	for i := range 100 {
		if i%2 == 0 {
			r.record("connector", "cloudflare_edge", "warn", "Edge unavailable", "")
		} else {
			r.record("connector", "cloudflare_origin", "error", "Origin unavailable", "")
		}
	}
	got := r.Diagnostics("connector")
	if len(got.TunnelEvents) != tunnelDiagnosticLimit || len(got.Events) != 1 || got.LastError == nil {
		t.Fatalf("unexpected ring sizes: %d and %d", len(got.TunnelEvents), len(got.Events))
	}
}

func TestConnectorFailureDiagnosticsAllowlist(t *testing.T) {
	cause := errors.New("private cause")
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"enrollment key", withConnectorFailure(enrollmentRequired, cause), "enrollment_required"},
		{"enrollment failure", withConnectorFailure(enrollmentFailed, cause), "enrollment_failed"},
		{"listener", withConnectorFailure(listenerUnavailable, cause), "listener_unavailable"},
		{"tunnel", withConnectorFailure(tunnelNotReady, cause), "tunnel_not_ready"},
		{"agent", withConnectorFailure(agentUnavailable, cause), "agent_unavailable"},
		{"settings", withConnectorFailure(settingsInvalid, cause), "settings_invalid"},
		{"unknown code", withConnectorFailure("private code", cause), "connector_change_failed"},
		{"unknown error", cause, "connector_change_failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := NewRuntime(t.TempDir())
			wrapped := fmt.Errorf("set: %w", tt.err)
			if !errors.Is(wrapped, cause) {
				t.Fatal("original cause lost")
			}
			r.recordConnectorFailure("connector", wrapped)
			diag := r.Diagnostics("connector")
			if diag.LastError == nil || diag.LastError.Code != tt.want || diag.LastError.Level != "error" || diag.LastError.Message == "" {
				t.Fatalf("unexpected diagnostic: %+v", diag.LastError)
			}
			data, err := json.Marshal(diag)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(data), "private") {
				t.Fatal("diagnostics included the original error or an unknown code")
			}
		})
	}
}

func TestSetRetainsSpecificConnectorError(t *testing.T) {
	tests := []struct {
		kind string
		code string
	}{
		{"tailscale", "enrollment_required"},
		{"advanced", "agent_unavailable"},
	}
	for _, tt := range tests {
		t.Run(tt.kind, func(t *testing.T) {
			r := NewRuntime(t.TempDir())
			r.worker = nil
			x := Connector{ID: "connector", Kind: tt.kind, Enabled: true}
			if err := r.Set(t.Context(), x, Config{}, false); err == nil {
				t.Fatal("expected connector change to fail")
			}
			diag := r.Diagnostics(x.ID)
			if r.Status(x.ID) != "failed" || diag.LastError == nil || diag.LastError.Code != tt.code {
				t.Fatalf("unexpected connector failure state: %+v", diag)
			}
		})
	}
}

func TestDiagnosticsEvictInactiveConnectors(t *testing.T) {
	r := NewRuntime(t.TempDir())
	r.record("oldest", "stopped", "info", "Stopped", "")
	// Set a deterministic order instead of depending on wall-clock resolution.
	r.logs["oldest"].updatedAt = time.Time{}
	for i := range diagnosticConnectors - 1 {
		r.record(fmt.Sprintf("node-%d", i), "stopped", "info", "Stopped", "")
	}
	r.operatorAction("newest", "start")
	r.operatorAction("newest", "stop")
	r.operatorAction("newest", "restart")
	if len(r.logs) != diagnosticConnectors || len(r.Diagnostics("oldest").Events) != 0 {
		t.Fatal("inactive connector not evicted")
	}
	events := r.Diagnostics("newest").Events
	if len(events) != 3 || events[0].Code != "start_requested" || events[1].Code != "stop_requested" || events[2].Code != "restart_requested" {
		t.Fatalf("unexpected operator activity: %+v", events)
	}
}

func TestDiagnosticsSeparateEventsAndCombinedLogBudget(t *testing.T) {
	r := NewRuntime(t.TempDir())
	for i := range diagnosticLimit {
		r.record("node", "destination_unavailable", "error", "Destination unavailable", fmt.Sprintf("route-%d", i))
	}
	w := &cloudflaredDiagnostics{emit: func(code, level, message string) { r.record("node", code, level, message, "") }}
	for _, line := range []string{
		`{"message":"Unable to reach the origin service"}`,
		`{"message":"Updated to new configuration"}`,
	} {
		if _, err := w.Write([]byte(line + "\n")); err != nil {
			t.Fatal(err)
		}
	}
	r.record("node", "invalid-route", "error", "Unexpected", "invalid route identifier")
	r.record("invalid connector identifier", "ignored", "error", "Unexpected", "")
	got := r.Diagnostics("node")
	if len(got.Events) != diagnosticLimit || len(got.Logs) != diagnosticLimit || len(got.TunnelEvents) != 2 ||
		got.TunnelEvents[0].Code != "cloudflare_origin_unreachable" || got.TunnelEvents[1].Code != "cloudflare_configuration_updated" ||
		got.LastError == nil || got.LastError.Code != "cloudflare_origin_unreachable" ||
		len(r.Diagnostics("invalid connector identifier").Events) != 0 ||
		got.Events[diagnosticLimit-1].Code != "destination_unavailable" {
		t.Fatal("diagnostic storage, ordering, or bounds changed")
	}
}
