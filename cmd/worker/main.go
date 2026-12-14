// The worker runs inside one isolated network namespace. Only the agent writes
// launch.json, before each start. Never relay CLI output or credentials to logs.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
)

const (
	socket    = "/run/tailscaled.sock"
	ready     = "/run/ready"
	keyFile   = "/run/authkey"
	bootstrap = "/state/launch.json"
)

func main() {
	lc := &local.Client{Socket: socket, UseSocketOnly: true}
	if len(os.Args) > 1 {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if os.Args[1] != "health" {
			os.Exit(1)
		}
		if _, err := os.Stat(ready); err != nil {
			os.Exit(1)
		}
		st, err := lc.StatusWithoutPeers(ctx)
		if err != nil || st.BackendState != "Running" || st.CurrentTailnet == nil {
			os.Exit(1)
		}
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	if run(ctx, lc) != nil && ctx.Err() == nil {
		fmt.Fprintln(os.Stderr, "worker unavailable, check enrollment, network and service destinations")
		os.Exit(1)
	}
}

func args(l advanced.Launch) []string {
	a := []string{"--socket=" + socket, "up", "--reset", "--timeout=40s", "--hostname=" + l.Hostname,
		fmt.Sprintf("--ssh=%t", l.SSH), fmt.Sprintf("--accept-routes=%t", l.AcceptRoutes),
		fmt.Sprintf("--accept-dns=%t", l.AcceptDNS), fmt.Sprintf("--advertise-exit-node=%t", l.ExitNode),
		"--advertise-routes=" + l.AdvertiseRoutes}
	if l.ControlURL != "" {
		a = append(a, "--login-server="+l.ControlURL)
	}
	if l.AuthKey != "" {
		a = append(a, "--auth-key=file:"+keyFile)
	}
	return a
}

func enroll(ctx context.Context, lc *local.Client, l advanced.Launch) error {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	for {
		st, err := lc.StatusWithoutPeers(ctx)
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
		if err := os.WriteFile(keyFile, []byte(l.AuthKey), 0600); err != nil {
			return err
		}
		defer os.Remove(keyFile)
	}
	if err := exec.CommandContext(ctx, "tailscale", args(l)...).Run(); err != nil {
		return err
	}
	st, err := lc.StatusWithoutPeers(ctx)
	if err != nil || st.BackendState != "Running" || st.CurrentTailnet == nil {
		return errors.New("not connected")
	}
	key := st.CurrentTailnet.MagicDNSSuffix
	const path = "/state/tailnet"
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
	h, p, err := net.SplitHostPort(target)
	if err != nil {
		return "", err
	}
	addresses, err := net.DefaultResolver.LookupNetIP(ctx, "ip", h)
	if err != nil {
		return "", err
	}
	self, err := net.InterfaceAddrs()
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

func run(ctx context.Context, lc *local.Client) error {
	b, err := os.ReadFile(bootstrap)
	if err != nil {
		return err
	}
	if err = os.Remove(bootstrap); err != nil {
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
	daemon := exec.CommandContext(ctx, "tailscaled", flags...)
	daemon.Cancel = func() error { return daemon.Process.Signal(syscall.SIGTERM) }
	daemon.WaitDelay = 3 * time.Second
	daemon.Env = append(os.Environ(), "TS_SSH_DISABLE_FORWARDING=true", "TS_NO_LOGS_NO_SUPPORT=true")
	if err = daemon.Start(); err != nil {
		return err
	}
	done := make(chan struct{})
	go func() { daemon.Wait(); cancel(); close(done) }()
	defer func() { cancel(); <-done }()
	if err = enroll(ctx, lc, launch); err != nil {
		return err
	}
	if len(launch.Routes) > 0 {
		// Foreground Serve rules expire with this watcher. A previous route
		// is never reactivated from disk during a later restart.
		w, err := lc.WatchIPNBus(ctx, ipn.NotifyInitialState)
		if err != nil {
			return err
		}
		defer w.Close()
		n, err := w.Next()
		if err != nil || n.SessionID == "" {
			return errors.New("missing session")
		}
		fg := &ipn.ServeConfig{TCP: map[uint16]*ipn.TCPPortHandler{}}
		deadline, stop := context.WithTimeout(ctx, 8*time.Second)
		defer stop()
		for _, route := range launch.Routes {
			addr, err := destination(deadline, route.Target)
			if err != nil {
				return err
			}
			fg.TCP[route.Port] = &ipn.TCPPortHandler{TCPForward: addr}
		}
		if err = lc.SetServeConfig(deadline, &ipn.ServeConfig{Foreground: map[string]*ipn.ServeConfig{n.SessionID: fg}}); err != nil {
			return err
		}
		go func() {
			for {
				if _, err := w.Next(); err != nil {
					cancel()
					return
				}
			}
		}()
	}
	if err = os.WriteFile(ready, nil, 0600); err != nil {
		return err
	}
	defer os.Remove(ready)
	<-ctx.Done()
	return ctx.Err()
}
