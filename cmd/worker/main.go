// The worker runs inside one isolated network namespace. Only the agent writes
// launch.json, before each start. Never relay CLI output or credentials to logs.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"

	"github.com/hhftechnology/cloudflare-tailscale-integration/internal/advanced"
	"tailscale.com/client/local"
	"tailscale.com/ipn"
	"tailscale.com/ipn/ipnstate"
)

const (
	socket    = "/run/tailscaled.sock"
	ready     = "/run/ready"
	keyFile   = "/run/authkey"
	bootstrap = "/state/launch.json"
)

type watcher interface {
	Next() (ipn.Notify, error)
	Close() error
}

type worker struct {
	boot, marker, auth, tailnet string
	status                      func(context.Context) (*ipnstate.Status, error)
	watch                       func(context.Context) (watcher, error)
	setServe                    func(context.Context, *ipn.ServeConfig) error
	resolve                     func(context.Context, string) (string, error)
	command                     func(context.Context, string, ...string) *exec.Cmd
}

func main() {
	ctx := context.Background()
	if len(os.Args) == 1 {
		var stop context.CancelFunc
		ctx, stop = signal.NotifyContext(ctx, syscall.SIGTERM, os.Interrupt)
		defer stop()
	}
	lc := &local.Client{Socket: socket, UseSocketOnly: true}
	w := worker{
		boot: bootstrap, marker: ready, auth: keyFile, tailnet: "/state/tailnet",
		status: lc.StatusWithoutPeers, setServe: lc.SetServeConfig, resolve: destination,
		watch:   func(ctx context.Context) (watcher, error) { return lc.WatchIPNBus(ctx, ipn.NotifyInitialState) },
		command: exec.CommandContext,
	}
	if code := w.execute(ctx, os.Args[1:], os.Stderr); code != 0 {
		os.Exit(code)
	}
}

func (w worker) execute(ctx context.Context, options []string, stderr io.Writer) int {
	if len(options) > 0 {
		if options[0] != "health" {
			return 1
		}
		if _, err := os.Stat(w.marker); err != nil {
			return 1
		}
		ctx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		st, err := w.status(ctx)
		if err != nil || st.BackendState != "Running" || st.CurrentTailnet == nil {
			return 1
		}
		return 0
	}
	if w.run(ctx) != nil && ctx.Err() == nil {
		fmt.Fprintln(stderr, "worker unavailable, check enrollment, network and service destinations")
		return 1
	}
	return 0
}

func (w worker) args(l advanced.Launch) []string {
	a := []string{"--socket=" + socket, "up", "--reset", "--timeout=40s", "--hostname=" + l.Hostname,
		fmt.Sprintf("--ssh=%t", l.SSH), fmt.Sprintf("--accept-routes=%t", l.AcceptRoutes),
		fmt.Sprintf("--accept-dns=%t", l.AcceptDNS), fmt.Sprintf("--advertise-exit-node=%t", l.ExitNode),
		"--advertise-routes=" + l.AdvertiseRoutes}
	if l.ControlURL != "" {
		a = append(a, "--login-server="+l.ControlURL)
	}
	if l.AuthKey != "" {
		a = append(a, "--auth-key=file:"+w.auth)
	}
	return a
}

func (w worker) enroll(ctx context.Context, l advanced.Launch) error {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	for {
		st, err := w.status(ctx)
		if err == nil && st.BackendState != "NoState" {
			if st.CurrentTailnet != nil && st.BackendState != "NeedsLogin" {
				l.AuthKey = ""
			}
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(150 * time.Millisecond):
		}
	}
	if l.AuthKey != "" {
		if err := os.WriteFile(w.auth, []byte(l.AuthKey), 0600); err != nil {
			return err
		}
		defer os.Remove(w.auth)
	}
	if err := w.command(ctx, "tailscale", w.args(l)...).Run(); err != nil {
		return err
	}
	st, err := w.status(ctx)
	if err != nil || st.BackendState != "Running" || st.CurrentTailnet == nil {
		return errors.New("not connected")
	}
	key := st.CurrentTailnet.MagicDNSSuffix
	path := w.tailnet
	if saved, err := os.ReadFile(path); errors.Is(err, os.ErrNotExist) {
		return os.WriteFile(path, []byte(key), 0600)
	} else if err != nil || string(saved) != key {
		return errors.New("unexpected tailnet")
	}
	return nil
}

// Pin each service to a checked address for this launch. Serve must never
// proxy to the worker's local API, loopback or another tailnet address.
func destination(ctx context.Context, target string) (string, error) {
	return resolveDestination(ctx, target, net.DefaultResolver.LookupNetIP, net.InterfaceAddrs)
}

func resolveDestination(ctx context.Context, target string, lookup func(context.Context, string, string) ([]netip.Addr, error), interfaces func() ([]net.Addr, error)) (string, error) {
	h, p, err := net.SplitHostPort(target)
	if err != nil {
		return "", err
	}
	addresses, err := lookup(ctx, "ip", h)
	if err != nil {
		return "", err
	}
	self, err := interfaces()
	if err != nil {
		return "", err
	}
	for _, ip := range addresses {
		ip = ip.Unmap()
		if !advanced.AllowedIP(ip) {
			continue
		}
		for _, iface := range self {
			if prefix, e := netip.ParsePrefix(iface.String()); e == nil && prefix.Addr().Unmap() == ip {
				return "", errors.New("self route")
			}
		}
		return net.JoinHostPort(ip.String(), p), nil
	}
	return "", errors.New("forbidden destination")
}

func (w worker) run(ctx context.Context) error {
	b, err := os.ReadFile(w.boot)
	if err != nil {
		return err
	}
	if err = os.Remove(w.boot); err != nil {
		return err
	}
	var launch advanced.Launch
	if json.Unmarshal(b, &launch) != nil || !launch.Valid() {
		return errors.New("invalid launch")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	flags := []string{"--statedir=/state", "--socket=" + socket}
	if !launch.NeedsTUN() {
		flags = append(flags, "--tun=userspace-networking")
	}
	daemon := w.command(ctx, "tailscaled", flags...)
	daemon.Cancel = func() error { return daemon.Process.Signal(syscall.SIGTERM) }
	daemon.WaitDelay = 3 * time.Second
	daemon.Env = append(os.Environ(), "TS_SSH_DISABLE_FORWARDING=true", "TS_NO_LOGS_NO_SUPPORT=true")
	if err = daemon.Start(); err != nil {
		return err
	}
	done := make(chan struct{})
	go func() { daemon.Wait(); cancel(); close(done) }()
	defer func() { cancel(); <-done }()
	if err = w.enroll(ctx, launch); err != nil {
		return err
	}
	if len(launch.Routes) > 0 {
		// Foreground Serve rules expire with this watcher. A previous route
		// is never reactivated from disk during a later restart.
		bus, err := w.watch(ctx)
		if err != nil {
			return err
		}
		defer bus.Close()
		n, err := bus.Next()
		if err != nil || n.SessionID == "" {
			return errors.New("missing session")
		}
		fg := &ipn.ServeConfig{TCP: map[uint16]*ipn.TCPPortHandler{}}
		deadline, stop := context.WithTimeout(ctx, 8*time.Second)
		defer stop()
		for _, route := range launch.Routes {
			addr, err := w.resolve(deadline, route.Target)
			if err != nil {
				return err
			}
			fg.TCP[route.Port] = &ipn.TCPPortHandler{TCPForward: addr}
		}
		if err = w.setServe(deadline, &ipn.ServeConfig{Foreground: map[string]*ipn.ServeConfig{n.SessionID: fg}}); err != nil {
			return err
		}
		go func() {
			for {
				if _, err := bus.Next(); err != nil {
					cancel()
					return
				}
			}
		}()
	}
	if err = os.WriteFile(w.marker, nil, 0600); err != nil {
		return err
	}
	defer os.Remove(w.marker)
	<-ctx.Done()
	return ctx.Err()
}
