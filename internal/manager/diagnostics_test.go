package manager

import (
	"encoding/json"
	"strings"
	"testing"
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
