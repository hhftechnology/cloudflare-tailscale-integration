package manager

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"tailscale.com/tsnet"
)

type worker interface {
	Set(context.Context, Connector, Config, bool) error
	Status(string) string
}
type instance struct {
	settings Connector
	node     *tsnet.Server
	ports    map[int]binding
	stop     func()
}
type binding struct {
	target  string
	routeID string
	stop    func()
}
type Runtime struct {
	dial       func(context.Context, string, string) (net.Conn, error)
	controlURL func(string) string
	dir        string
	actions    sync.RWMutex
	locks      sync.Map
	nodes      map[string]*instance
	mu         sync.RWMutex
	states     map[string]string
	logs       map[string]*connectorLog
	logMu      sync.Mutex
	worker     worker
}

func NewRuntime(dir string) *Runtime {
	return &Runtime{dir: dir, worker: NewWorker(), dial: (&net.Dialer{Timeout: 10 * time.Second, ControlContext: guardDial}).DialContext, controlURL: func(string) string { return os.Getenv("CTI_TS_CONTROL_URL") }, nodes: map[string]*instance{}, states: map[string]string{}, logs: map[string]*connectorLog{}}
}
func (r *Runtime) transition(id, state string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.states[id] == state {
		return
	}
	r.states[id] = state
	switch state {
	case "connecting":
		r.record(id, "connector_connecting", "info", "Connector is connecting", "")
	case "active":
		r.record(id, "connector_active", "info", "Connector is active", "")
	case "stopped":
		r.record(id, "connector_stopped", "info", "Connector is stopped", "")
	}
}
func (r *Runtime) Logs(id string) []string { return r.Diagnostics(id).Logs }

func (r *Runtime) enrollment(before, desired Config) error {
	for _, x := range desired.Connectors {
		if !x.Enabled || x.Kind == "cloudflare" || strings.TrimSpace(x.AuthKey) != "" {
			continue
		}
		// Advanced state is private to the agent. An existing worker can
		// restart without sending its enrollment secret back to the manager.
		if x.Kind == "advanced" && before.connector(x.ID).Enabled {
			continue
		}
		if x.Kind == "tailscale" {
			info, err := os.Stat(filepath.Join(r.dir, "nodes", x.ID, "tailscaled.state"))
			if err == nil && info.Mode().IsRegular() && info.Size() > 0 {
				continue
			}
		}
		return fmt.Errorf("%s needs a Tailscale enrollment key. Supply a key or disable the connector", x.Name)
	}
	return nil
}

func (r *Runtime) setInstance(id string, n *instance) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if n == nil {
		delete(r.nodes, id)
	} else {
		r.nodes[id] = n
	}
}

func (r *Runtime) destinationFailure(id, routeID string, port int) func() {
	var mu sync.Mutex
	var last time.Time
	return func() {
		mu.Lock()
		defer mu.Unlock()
		if time.Since(last) < 30*time.Second {
			return
		}
		last = time.Now()
		r.record(id, "destination_unavailable", "error", fmt.Sprintf("Destination unavailable on port %d", port), routeID)
	}
}
func (r *Runtime) Status(id string) string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if s := r.states[id]; s != "" {
		return s
	}
	return "stopped"
}
func (r *Runtime) Close() {
	r.actions.Lock()
	defer r.actions.Unlock()
	for id, n := range r.nodes {
		n.stop()
		delete(r.nodes, id)
	}
}

func (r *Runtime) Set(ctx context.Context, x Connector, c Config, restart bool) (err error) {
	r.actions.RLock()
	defer r.actions.RUnlock()
	lock, _ := r.locks.LoadOrStore(x.ID, &sync.Mutex{})
	lock.(*sync.Mutex).Lock()
	defer lock.(*sync.Mutex).Unlock()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	defer func() {
		if err != nil {
			r.transition(x.ID, "failed")
			r.recordConnectorFailure(x.ID, err)
		}
	}()
	if x.Kind == "advanced" {
		if r.worker == nil {
			return withConnectorFailure(agentUnavailable, errors.New("restricted agent is not configured"))
		}
		if err = r.worker.Set(ctx, x, c, restart); err != nil {
			return err
		}
		r.transition(x.ID, r.worker.Status(x.ID))
		return nil
	}
	r.mu.RLock()
	old := r.nodes[x.ID]
	r.mu.RUnlock()
	if old != nil && (old.settings != x || restart || !x.Enabled || old.node == nil && r.Status(x.ID) != "active") {
		old.stop()
		r.setInstance(x.ID, nil)
		old = nil
	}
	if !x.Enabled {
		r.transition(x.ID, "stopped")
		return nil
	}
	if old != nil && old.node == nil {
		return nil
	}
	if old == nil {
		r.transition(x.ID, "connecting")
		if x.Kind == "cloudflare" {
			return r.tunnel(ctx, x)
		}
		node, err := r.startNode(ctx, x)
		if err != nil {
			return err
		}
		old = &instance{settings: x, node: node, ports: map[int]binding{}}
		instancePorts := old.ports
		old.stop = func() {
			for _, b := range instancePorts {
				b.stop()
			}
			node.Close()
		}
		r.setInstance(x.ID, old)
	}
	wanted := map[int]binding{}
	for _, rt := range c.bindings(x.ID) {
		addr, e := destination(c.service(rt.ServiceID).Target)
		if e != nil {
			return withConnectorFailure(settingsInvalid, e)
		}
		wanted[rt.Port] = binding{target: addr, routeID: rt.ID}
	}
	for p, b := range old.ports {
		if desired := wanted[p]; desired.target != b.target || desired.routeID != b.routeID {
			b.stop()
			delete(old.ports, p)
		}
	}
	for p, desired := range wanted {
		if _, ok := old.ports[p]; ok {
			continue
		}
		ln, e := old.node.Listen("tcp", ":"+strconv.Itoa(p))
		if e != nil {
			return withConnectorFailure(listenerUnavailable, fmt.Errorf("cannot listen on port %d", p))
		}
		link, cancel := context.WithCancel(context.Background())
		desired.stop = func() { cancel(); ln.Close() }
		old.ports[p] = desired
		go serveTCP(link, ln, desired.target, r.dial, r.destinationFailure(x.ID, desired.routeID, p))
	}
	r.transition(x.ID, "active")
	return nil
}

func (r *Runtime) startNode(ctx context.Context, x Connector) (*tsnet.Server, error) {
	dir := filepath.Join(r.dir, "nodes", x.ID)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, errors.New("node state unavailable")
	}
	if x.AuthKey == "" {
		if _, err := os.Stat(filepath.Join(dir, "tailscaled.state")); err != nil {
			return nil, withConnectorFailure(enrollmentRequired, errors.New("supply an enrollment key for a new identity"))
		}
	}
	silence := func(string, ...any) {}
	n := &tsnet.Server{Dir: dir, Hostname: x.Hostname, AuthKey: x.AuthKey, Logf: silence, UserLogf: silence, ControlURL: r.controlURL(x.ID)}
	deadline, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	status, err := n.Up(deadline)
	if err != nil || status.CurrentTailnet == nil {
		n.Close()
		return nil, withConnectorFailure(enrollmentFailed, errors.New("Tailscale enrollment failed or timed out"))
	}
	path := filepath.Join(dir, "tailnet")
	key := status.CurrentTailnet.MagicDNSSuffix
	if saved, e := os.ReadFile(path); e == nil {
		if string(saved) != key {
			n.Close()
			return nil, withConnectorFailure(enrollmentFailed, errors.New("unexpected tailnet; review enrollment"))
		}
	} else if !os.IsNotExist(e) || os.WriteFile(path, []byte(key), 0600) != nil {
		n.Close()
		return nil, withConnectorFailure(enrollmentFailed, errors.New("cannot verify tailnet identity"))
	}
	return n, nil
}

// ServeManagement uses a separate identity. Its state never belongs to an editable route.
func (r *Runtime) ServeManagement(ctx context.Context, h http.Handler, key string) error {
	node, err := r.startNode(ctx, Connector{ID: ".dashboard", Hostname: "cti-dashboard", AuthKey: key})
	if err != nil {
		return err
	}
	defer node.Close()
	ln, err := node.ListenTLS("tcp", ":443")
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 60 * time.Second}
	stop := context.AfterFunc(ctx, func() { srv.Close() })
	defer stop()
	return srv.Serve(ln)
}

func serveTCP(ctx context.Context, ln net.Listener, target string, dial func(context.Context, string, string) (net.Conn, error), failed func()) {
	capacity := make(chan struct{}, 128)
	for {
		incoming, err := ln.Accept()
		if err != nil {
			return
		}
		select {
		case capacity <- struct{}{}:
		default:
			incoming.Close()
			continue
		}
		go func() {
			defer func() { <-capacity }()

			conn, err := dial(ctx, "tcp", target)
			if err != nil {
				incoming.Close()
				if ctx.Err() == nil {
					failed()
				}
				return
			}
			bridge(ctx, incoming, conn)
		}()
	}
}

// Check the actual resolved address at connect time as well as the reviewed URL.
func guardDial(_ context.Context, _ string, address string, _ syscall.RawConn) error {
	ap, e := netip.ParseAddrPort(address)
	if e != nil || blockedIP(ap.Addr()) {
		return errors.New("forbidden destination")
	}
	// Check the live interface set on every dial. A stale address cache could
	// permit a destination newly assigned to the manager namespace.
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return err
	}
	for _, a := range addrs {
		if ip, ok := a.(*net.IPNet); ok {
			if local, valid := netip.AddrFromSlice(ip.IP); valid && local.Unmap() == ap.Addr().WithZone("").Unmap() {
				return errors.New("cannot route to the manager")
			}
		}
	}
	return nil
}
func bridge(ctx context.Context, a, b net.Conn) {
	defer a.Close()
	defer b.Close()
	stop := context.AfterFunc(ctx, func() { a.Close(); b.Close() })
	defer stop()
	done := make(chan struct{})
	pipe := func(dst, src net.Conn) {
		io.Copy(dst, src)
		if tcp, ok := dst.(interface{ CloseWrite() error }); ok {
			tcp.CloseWrite()
		} else {
			dst.Close()
		}
	}
	go func() { pipe(b, a); close(done) }()
	pipe(a, b)
	<-done
}

func (r *Runtime) tunnel(parent context.Context, x Connector) error {
	path, err := os.CreateTemp(os.Getenv("CTI_RUN_DIR"), "tunnel-*")
	if err != nil {
		return withConnectorFailure(tunnelNotReady, errors.New("private runtime directory unavailable"))
	}
	name := path.Name()
	_, err = path.WriteString(x.Token)
	e := path.Close()
	if err != nil || e != nil {
		os.Remove(name)
		return withConnectorFailure(tunnelNotReady, errors.New("cannot store runtime token"))
	}
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		os.Remove(name)
		return withConnectorFailure(listenerUnavailable, errors.New("cannot reserve readiness port"))
	}
	addr := probe.Addr().String()
	probe.Close()
	binary, err := exec.LookPath("cloudflared")
	if err != nil {
		os.Remove(name)
		return withConnectorFailure(tunnelNotReady, errors.New("cloudflared is missing"))
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	ready := make(chan struct{})
	var signal sync.Once
	r.setInstance(x.ID, &instance{settings: x, stop: func() { cancel(); <-done }})
	go func() {
		defer close(done)
		defer os.Remove(name)
		backoff := time.Second
		for attempt := 0; attempt < 5 && ctx.Err() == nil; attempt++ {
			cmd := exec.CommandContext(ctx, binary, "tunnel", "--no-autoupdate", "--output", "json", "--metrics", addr, "run", "--token-file", name)
			cmd.Env = []string{"HOME=" + os.Getenv("HOME"), "PATH=" + os.Getenv("PATH")}
			cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
			cmd.WaitDelay = 4 * time.Second
			// The child logs to its own stream; publish only fixed classifications.
			output := &cloudflaredDiagnostics{emit: func(code, level, message string) {
				r.record(x.ID, code, level, message, "")
			}}
			cmd.Stderr, cmd.Stdout = output, output
			r.transition(x.ID, "connecting")
			if err := cmd.Start(); err == nil {
				stopped := make(chan struct{})
				go func() { cmd.Wait(); close(stopped) }()
				ticker := time.NewTicker(2 * time.Second)
				health := http.Client{Timeout: time.Second}
			loop:
				for {
					select {
					case <-stopped:
						break loop
					case <-ticker.C:
						state := "connecting"
						resp, e := health.Get("http://" + addr + "/ready")
						if e == nil {
							resp.Body.Close()
							if resp.StatusCode == 200 {
								state = "active"
								backoff = time.Second
							}
						}
						if r.Status(x.ID) != state {
							r.transition(x.ID, state)
						}
						if state == "active" {
							signal.Do(func() { close(ready) })
						}
					}
				}
				ticker.Stop()
			}
			if ctx.Err() != nil {
				return
			}
			if attempt == 4 {
				r.transition(x.ID, "failed")
				r.record(x.ID, "connector_restart_limit", "error", "Connector restart limit reached", "")
				return
			}
			r.transition(x.ID, "failed")
			r.record(x.ID, "connector_retry_scheduled", "warn", "Connector exited, retry scheduled", "")
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			backoff = min(30*time.Second, 2*backoff)
		}
	}()
	timer := time.NewTimer(35 * time.Second)
	defer timer.Stop()
	select {
	case <-ready:
		return nil
	case <-done:
	case <-timer.C:
	case <-parent.Done():
	}
	cancel()
	<-done
	r.setInstance(x.ID, nil)
	return withConnectorFailure(tunnelNotReady, errors.New("Cloudflare tunnel did not become ready. Verify its run token and network access."))
}
