package manager

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tailscale.com/tsnet"
)

func TestRuntimeEnrollmentPolicy(t *testing.T) {
	r := NewRuntime(t.TempDir())
	existing := Connector{ID: "advanced", Kind: "advanced", Enabled: true}
	embedded := Connector{ID: "embedded", Kind: "tailscale", Enabled: true}
	desired := Config{Connectors: []Connector{
		{ID: "cloud", Kind: "cloudflare", Enabled: true},
		{ID: "disabled", Kind: "tailscale"},
		{ID: "new", Kind: "tailscale", Enabled: true, AuthKey: "fixture"},
		existing, embedded,
	}}
	if err := r.enrollment(Config{}, desired); err == nil {
		t.Fatal("accepted an enabled new advanced worker without a key")
	}
	before := Config{Connectors: []Connector{existing}}
	if err := r.enrollment(before, desired); err == nil {
		t.Fatal("accepted an enabled embedded worker without saved state")
	}
	dir := filepath.Join(r.dir, "nodes", embedded.ID)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tailscaled.state"), []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := r.enrollment(before, desired); err != nil {
		t.Fatal(err)
	}
}

func TestManagementIdentityReportsMissingEnrollment(t *testing.T) {
	r := NewRuntime(t.TempDir())
	err := r.ServeManagement(t.Context(), http.NotFoundHandler(), "")
	var failure *connectorFailure
	if !errors.As(err, &failure) || failure.code != enrollmentRequired {
		t.Fatalf("missing management enrollment classification: %v", err)
	}
	if len(r.nodes) != 0 {
		t.Fatal("management identity appeared as an editable route")
	}
}

func TestRuntimeRejectsUnwritableNodeState(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "nodes"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	r := NewRuntime(dir)
	x := Connector{ID: "fixture", Kind: "tailscale", Enabled: true}
	if err := r.Set(t.Context(), x, Config{}, false); err == nil || r.Status(x.ID) != "failed" {
		t.Fatalf("unwritable state was not reported: %v (%s)", err, r.Status(x.ID))
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	before := len(r.Logs(x.ID))
	if err := r.Set(ctx, x, Config{}, false); !errors.Is(err, context.Canceled) || len(r.Logs(x.ID)) != before {
		t.Fatalf("pre-canceled change modified diagnostics: %v", err)
	}
}

type runtimePipeListener struct {
	in   chan net.Conn
	stop chan struct{}
}

func (l runtimePipeListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.in:
		return conn, nil
	case <-l.stop:
		return nil, net.ErrClosed
	}
}
func (l runtimePipeListener) Close() error   { close(l.stop); return nil }
func (l runtimePipeListener) Addr() net.Addr { return &net.TCPAddr{} }

func TestRuntimeListenerReportsAndThrottlesOriginFailures(t *testing.T) {
	r := NewRuntime(t.TempDir())
	ln := runtimePipeListener{in: make(chan net.Conn), stop: make(chan struct{})}
	done := make(chan struct{})
	defer func() {
		ln.Close()
		<-done
	}()
	failed := make(chan struct{}, 3)
	mark := r.destinationFailure("fixture", "route", 8080)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	go func() {
		defer close(done)
		serveTCP(ctx, ln, "origin.invalid:8080", func(_ context.Context, network, target string) (net.Conn, error) {
			if network != "tcp" || target != "origin.invalid:8080" {
				t.Errorf("unexpected dial: %s %s", network, target)
			}
			return nil, errors.New("synthetic origin unavailable")
		}, func() { mark(); failed <- struct{}{} })
	}()
	for range 2 {
		in, peer := net.Pipe()
		if err := peer.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
			in.Close()
			peer.Close()
			t.Fatal(err)
		}
		select {
		case ln.in <- in:
		case <-ctx.Done():
			in.Close()
			peer.Close()
			t.Fatal(ctx.Err())
		}
		_, err := io.Copy(io.Discard, peer)
		peer.Close()
		if err != nil {
			t.Fatal(err)
		}
		select {
		case <-failed:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	got := r.Diagnostics("fixture").Events
	if len(got) != 1 || got[0].RouteID != "route" || got[0].Code != "destination_unavailable" {
		t.Fatalf("expected one throttled route error, got %+v", got)
	}
}

// A local subprocess stands in for the cloudflared readiness endpoint. It does
// not use the token file or contact a provider.
func TestRuntimeTunnelReadySubprocess(t *testing.T) {
	for i := 1; i < len(os.Args)-1; i++ {
		if os.Args[i] != "--metrics" {
			continue
		}
		address, err := net.ResolveTCPAddr("tcp", os.Args[i+1])
		if err != nil || !address.IP.IsLoopback() {
			t.Fatal("readiness fixture must bind loopback only")
		}
		srv := &http.Server{
			Addr: address.String(), ReadHeaderTimeout: time.Second,
			Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/ready" {
					http.NotFound(w, r)
					return
				}
				w.WriteHeader(http.StatusOK)
			}),
		}
		if err := srv.ListenAndServe(); err != nil {
			t.Fatal(err)
		}
		return
	}
}

func TestRuntimeTunnelReadinessAndClose(t *testing.T) {
	dir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// Single quotes ensure the executable path is literal in the script.
	script := fmt.Sprintf("#!/bin/sh\nif [ ! -f '%[1]s/first-start' ]; then : > '%[1]s/first-start'; exit 1; fi\nexec '%[2]s' -test.run '^TestRuntimeTunnelReadySubprocess$' -- \"$@\"\n", strings.ReplaceAll(dir, "'", "'\\''"), strings.ReplaceAll(exe, "'", "'\\''"))
	if err := os.WriteFile(filepath.Join(dir, "cloudflared"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("CTI_RUN_DIR", dir)
	r := NewRuntime(dir)
	defer r.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	x := Connector{ID: "fixture", Kind: "cloudflare", Enabled: true, Token: "synthetic"}
	if err := r.Set(ctx, x, Config{}, false); err != nil {
		t.Fatal(err)
	}
	if got := r.Status(x.ID); got != "active" {
		t.Fatalf("ready connector status is %s", got)
	}
	var retried bool
	for _, event := range r.Diagnostics(x.ID).Events {
		retried = retried || event.Code == "connector_retry_scheduled"
	}
	if !retried {
		t.Fatal("tunnel became ready without recording its first failed launch")
	}

	if err := r.Set(ctx, x, Config{}, false); err != nil {
		t.Fatalf("reconciling an active tunnel: %v", err)
	}
	x.Enabled = false
	if err := r.Set(ctx, x, Config{}, false); err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(dir, "tunnel-*"))
	if err != nil || len(files) != 0 || r.Status(x.ID) != "stopped" {
		t.Fatalf("tunnel did not cleanly stop: %v %v (%s)", files, err, r.Status(x.ID))
	}
}

func TestRuntimeKeepsUnchangedListenerAndStopsObsoleteBinding(t *testing.T) {
	r := NewRuntime(t.TempDir())
	x := Connector{ID: "fixture", Enabled: true, Kind: "tailscale"}
	unchanged := 0
	obsolete := 0
	n := &instance{settings: x, node: &tsnet.Server{}, stop: func() {}, ports: map[int]binding{
		8080: {target: "origin.invalid:80", routeID: "known", stop: func() { unchanged++ }},
		8081: {target: "old.invalid:80", routeID: "old", stop: func() { obsolete++ }},
	}}
	r.setInstance(x.ID, n)
	config := Config{
		Services: []Service{{ID: "origin", Target: "http://origin.invalid:80"}},
		Routes:   []Route{{ID: "known", ServiceID: "origin", ConnectorID: x.ID, Port: 8080}},
	}
	if err := r.Set(t.Context(), x, config, false); err != nil {
		t.Fatal(err)
	}
	if unchanged != 0 || obsolete != 1 || len(n.ports) != 1 || r.Status(x.ID) != "active" {
		t.Fatalf("unexpected reconciliation: unchanged=%d obsolete=%d ports=%d", unchanged, obsolete, len(n.ports))
	}
	config.Services[0].Target = "malformed"
	err := r.Set(t.Context(), x, config, false)
	var failure *connectorFailure
	if !errors.As(err, &failure) || failure.code != settingsInvalid || unchanged != 0 {
		t.Fatalf("invalid settings disturbed the active listener: %v", err)
	}
}

func TestRuntimeManagementListenerLifecycleAndTailnetPin(t *testing.T) {
	// Do not inherit enrollment or control settings from the host.
	for _, name := range []string{"TS_AUTHKEY", "TS_AUTH_KEY", "TS_CLIENT_SECRET", "TS_CLIENT_ID", "TS_ID_TOKEN", "TS_AUDIENCE", "TS_CONTROL_URL"} {
		t.Setenv(name, "")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	controlURL, _ := localTailnet(t, ctx, "management")
	r := NewRuntime(t.TempDir())
	defer r.Close()
	r.controlURL = func(id string) string {
		if id != ".dashboard" {
			t.Errorf("management tried to enroll editable connector %q", id)
		}
		return controlURL
	}
	nodeDir := filepath.Join(r.dir, "nodes", ".dashboard")
	pin := filepath.Join(nodeDir, "tailnet")
	serveCtx, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan error, 1)
	go func() { done <- r.ServeManagement(serveCtx, http.NotFoundHandler(), "synthetic-management") }()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		if saved, err := os.ReadFile(pin); err == nil && len(saved) != 0 {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("management exited before pinning identity: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-ticker.C:
		}
	}
	stop()
	select {
	case err := <-done:
		if !errors.Is(err, http.ErrServerClosed) {
			t.Fatalf("management did not shut down its HTTP listener: %v", err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := os.WriteFile(pin, []byte("different.test"), 0600); err != nil {
		t.Fatal(err)
	}
	err := r.ServeManagement(ctx, http.NotFoundHandler(), "")
	var failure *connectorFailure
	if !errors.As(err, &failure) || failure.code != enrollmentFailed || err.Error() != "unexpected tailnet; review enrollment" {
		t.Fatalf("management ignored a changed tailnet pin: %v", err)
	}
}

func TestRuntimeBridgePreservesTCPHalfClose(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	pair := func() (*net.TCPConn, net.Conn) {
		t.Helper()
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		client, err := (&net.Dialer{}).DialContext(ctx, "tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { client.Close() })
		server, err := ln.Accept()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { server.Close() })
		deadline, _ := ctx.Deadline()
		if err := client.SetDeadline(deadline); err != nil {
			t.Fatal(err)
		}
		if err := server.SetDeadline(deadline); err != nil {
			t.Fatal(err)
		}
		return client.(*net.TCPConn), server
	}
	left, managerLeft := pair()
	right, managerRight := pair()
	done := make(chan struct{})
	go func() { bridge(ctx, managerLeft, managerRight); close(done) }()
	send := func(dst *net.TCPConn, src *net.TCPConn, payload string) {
		t.Helper()
		if _, err := io.WriteString(src, payload); err != nil {
			t.Fatal(err)
		}
		if err := src.CloseWrite(); err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(dst)
		if err != nil || string(data) != payload {
			t.Fatalf("half-close delivery got %q, %v", data, err)
		}
	}
	send(right, left, "request")
	send(left, right, "response")
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func TestRuntimeDialGuardReadsLocalInterfaces(t *testing.T) {
	// guardDial validates addresses only; it never opens a connection.
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		if callErr := guardDial(t.Context(), "tcp", "192.0.2.13:8080", nil); callErr == nil {
			t.Fatal("dial guard must fail closed when local interfaces cannot be read")
		}
		return
	}
	local := map[string]bool{}
	for _, a := range addrs {
		ip, ok := a.(*net.IPNet)
		if !ok || ip.IP.IsLoopback() || ip.IP.IsLinkLocalUnicast() {
			continue
		}
		local[ip.IP.String()] = true
		if err := guardDial(t.Context(), "tcp", net.JoinHostPort(ip.IP.String(), "8080"), nil); err == nil {
			t.Fatalf("dial guard accepted own assigned address %s", ip.IP)
		}
	}
	for _, destination := range []string{"192.0.2.13", "198.51.100.13", "203.0.113.13"} {
		if !local[destination] {
			if err := guardDial(t.Context(), "tcp", net.JoinHostPort(destination, "8080"), nil); err != nil {
				t.Fatalf("dial guard rejected non-local fixture address: %v", err)
			}
			return
		}
	}
	t.Fatal("all test address fixtures are assigned locally")
}
