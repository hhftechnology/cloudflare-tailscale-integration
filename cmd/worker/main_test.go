package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"tailscale.com/ipn"
	"tailscale.com/ipn/ipnstate"
	"testing"
	"time"

	"github.com/hhftechnology/cloudflare-tailscale-integration/internal/advanced"
)

func TestConfiguration(t *testing.T) {
	l := advanced.Launch{Settings: advanced.Settings{Hostname: "node", AuthKey: "synthetic", SSH: true, ExitNode: true, AcceptRoutes: true, AcceptDNS: true, AdvertiseRoutes: "10.10.0.0/16"}}
	a := (worker{auth: keyFile}).args(l)
	for _, flag := range []string{"--ssh=true", "--advertise-exit-node=true", "--accept-dns=true", "--accept-routes=true", "--advertise-routes=10.10.0.0/16", "--auth-key=file:/run/authkey"} {
		if !slices.Contains(a, flag) {
			t.Fatal("missing", flag)
		}
	}
	if strings.Contains(strings.Join(a, " "), l.AuthKey) {
		t.Fatal("secret exposed")
	}
}

func TestDestination(t *testing.T) {
	if _, err := destination(t.Context(), "missing-port"); err == nil {
		t.Fatal("destination without port accepted")
	}
	resolve := func(target string) (string, error) {
		// Numeric input avoids DNS, and no host interface enumeration is needed.
		return resolveDestination(t.Context(), target, net.DefaultResolver.LookupNetIP, func() ([]net.Addr, error) { return nil, nil })
	}
	for _, target := range []string{"127.0.0.1:22", "169.254.169.254:80", "100.88.12.1:80", "[::1]:22"} {
		if _, err := resolve(target); err == nil {
			t.Fatal("accepted", target)
		}
	}
	if addr, err := resolve("192.0.2.1:8080"); err != nil || addr != "192.0.2.1:8080" {
		t.Fatal(addr, err)
	}
}

var fixtureErr = errors.New("fixture error")

func connected() *ipnstate.Status {
	return &ipnstate.Status{BackendState: "Running", CurrentTailnet: &ipnstate.TailnetStatus{MagicDNSSuffix: "lab.invalid"}}
}

func workerFixture(t *testing.T) worker {
	t.Helper()
	dir := t.TempDir()
	return worker{
		boot: filepath.Join(dir, "launch.json"), marker: filepath.Join(dir, "ready"),
		auth: filepath.Join(dir, "auth"), tailnet: filepath.Join(dir, "tailnet"),
		status: func(context.Context) (*ipnstate.Status, error) { return connected(), nil },
		command: func(ctx context.Context, name string, _ ...string) *exec.Cmd {
			if name == "tailscaled" {
				return exec.CommandContext(ctx, "sleep", "30")
			}
			return exec.CommandContext(ctx, "true")
		},
	}
}

func TestExecuteHealth(t *testing.T) {
	w := workerFixture(t)
	for _, option := range []string{"unknown", "health"} {
		if got := w.execute(t.Context(), []string{option}, new(bytes.Buffer)); got != 1 {
			t.Fatalf("%s unexpectedly succeeded: %d", option, got)
		}
	}
	if err := os.WriteFile(w.marker, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if got := w.execute(t.Context(), []string{"health"}, new(bytes.Buffer)); got != 0 {
		t.Fatalf("healthy worker returned %d", got)
	}
	w.status = func(context.Context) (*ipnstate.Status, error) {
		return &ipnstate.Status{BackendState: "NeedsLogin"}, nil
	}
	if got := w.execute(t.Context(), []string{"health"}, new(bytes.Buffer)); got != 1 {
		t.Fatalf("unhealthy worker returned %d", got)
	}
	var stderr bytes.Buffer
	if got := w.execute(t.Context(), nil, &stderr); got != 1 || !strings.Contains(stderr.String(), "worker unavailable") || strings.Contains(stderr.String(), w.boot) {
		t.Fatalf("unexpected failure: %d %q", got, stderr.String())
	}
}

func TestEnrollmentAndStoredIdentity(t *testing.T) {
	w := workerFixture(t)
	launch := advanced.Launch{Settings: advanced.Settings{Hostname: "node", AuthKey: "fixture-auth-value"}, ControlURL: "https://control.invalid"}
	checkKey := true
	statusCalls := 0
	w.status = func(context.Context) (*ipnstate.Status, error) {
		statusCalls++
		switch statusCalls {
		case 1:
			return &ipnstate.Status{BackendState: "NoState"}, nil
		case 2:
			return &ipnstate.Status{BackendState: "NeedsLogin"}, nil
		}
		return connected(), nil
	}
	w.command = func(ctx context.Context, name string, argv ...string) *exec.Cmd {
		if name != "tailscale" || !slices.Contains(argv, "--login-server=https://control.invalid") {
			t.Fatalf("invalid invocation: %q %q", name, argv)
		}
		var keyArgs []string
		for _, arg := range argv {
			if value, found := strings.CutPrefix(arg, "--auth-key="); found {
				keyArgs = append(keyArgs, value)
			}
		}
		if checkKey {
			if len(keyArgs) != 1 || keyArgs[0] != "file:"+w.auth {
				t.Fatal("enrollment did not use the configured key file")
			}
			path := strings.TrimPrefix(keyArgs[0], "file:")
			data, err := os.ReadFile(path)
			if err != nil || string(data) != launch.AuthKey {
				t.Fatal("enrollment key was not passed through the private file")
			}
			info, err := os.Stat(path)
			if err != nil || info.Mode().Perm() != 0600 {
				t.Fatal("key file is not private")
			}
		} else {
			if _, err := os.Stat(w.auth); !errors.Is(err, os.ErrNotExist) || len(keyArgs) != 0 {
				t.Fatal("enrolled identity was given a fresh key")
			}
		}
		return exec.CommandContext(ctx, "true")
	}
	if err := w.enroll(t.Context(), launch); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(w.auth); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("key file not removed")
	}
	data, err := os.ReadFile(w.tailnet)
	if err != nil || string(data) != "lab.invalid" {
		t.Fatalf("tailnet pin not recorded: %q %v", data, err)
	}
	checkKey = false
	if err := w.enroll(t.Context(), launch); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(w.tailnet, []byte("other.invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := w.enroll(t.Context(), launch); err == nil || err.Error() != "unexpected tailnet" {
		t.Fatalf("wrong tailnet accepted: %v", err)
	}
}

func TestEnrollmentFailures(t *testing.T) {
	for _, tc := range []string{"canceled", "invalid key path", "command", "not connected"} {
		t.Run(tc, func(t *testing.T) {
			w := workerFixture(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			l := advanced.Launch{Settings: advanced.Settings{Hostname: "node"}}
			calls := 0
			w.status = func(context.Context) (*ipnstate.Status, error) {
				calls++
				if tc == "canceled" || tc == "not connected" && calls > 1 {
					return nil, fixtureErr
				}
				return &ipnstate.Status{BackendState: "NeedsLogin"}, nil
			}
			switch tc {
			case "canceled":
				cancel()
			case "invalid key path":
				l.AuthKey = "fixture"
				w.auth += "/missing"
			case "command":
				w.command = func(ctx context.Context, _ string, _ ...string) *exec.Cmd { return exec.CommandContext(ctx, "false") }
			}
			if err := w.enroll(ctx, l); err == nil {
				t.Fatal("failed enrollment reported success")
			}
		})
	}
}

func TestResolverFailures(t *testing.T) {
	for _, tc := range []string{"invalid", "lookup", "interfaces", "self"} {
		t.Run(tc, func(t *testing.T) {
			target := "service.invalid:80"
			if tc == "invalid" {
				target = "service.invalid"
			}
			lookup := func(context.Context, string, string) ([]netip.Addr, error) {
				if tc == "lookup" {
					return nil, fixtureErr
				}
				return []netip.Addr{netip.MustParseAddr("192.0.2.8")}, nil
			}
			interfaces := func() ([]net.Addr, error) {
				if tc == "interfaces" {
					return nil, fixtureErr
				}
				_, ip, err := net.ParseCIDR("192.0.2.8/32")
				return []net.Addr{ip}, err
			}
			if addr, err := resolveDestination(t.Context(), target, lookup, interfaces); err == nil || addr != "" {
				t.Fatalf("invalid target accepted: %q, %v", addr, err)
			}
		})
	}
}

type fixtureBus struct {
	ctx     context.Context
	session string
	hungUp  chan struct{}
	closed  chan struct{}
}

func (b *fixtureBus) Next() (ipn.Notify, error) {
	if b.session != "" {
		session := b.session
		b.session = ""
		return ipn.Notify{SessionID: session}, nil
	}
	select {
	case <-b.ctx.Done():
		return ipn.Notify{}, b.ctx.Err()
	case <-b.hungUp:
		return ipn.Notify{}, fixtureErr
	}
}
func (b *fixtureBus) Close() error { close(b.closed); return nil }

func TestRunLifecycle(t *testing.T) {
	for _, tc := range []string{"ready", "tun", "missing", "invalid", "start", "key", "watch", "session", "destination", "serve", "marker"} {
		t.Run(tc, func(t *testing.T) {
			w := workerFixture(t)
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			l := advanced.Launch{Settings: advanced.Settings{Hostname: "node", Routes: []advanced.Route{{Port: 8080, Target: "192.0.2.17:8081"}}}}
			if tc == "tun" {
				l.ExitNode = true
				l.Routes = nil
			}
			data, err := json.Marshal(l)
			if err != nil {
				t.Fatal(err)
			}
			if tc == "invalid" {
				data = []byte("[]")
			}
			if tc != "missing" {
				if err := os.WriteFile(w.boot, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			hungUp := make(chan struct{})
			closed := make(chan struct{})
			w.watch = func(ctx context.Context) (watcher, error) {
				if tc == "watch" {
					return nil, fixtureErr
				}
				session := "fixture-session"
				if tc == "session" {
					return nilSessionBus{}, nil
				}
				return &fixtureBus{ctx: ctx, session: session, hungUp: hungUp, closed: closed}, nil
			}
			w.resolve = func(_ context.Context, target string) (string, error) {
				if tc == "destination" {
					return "", fixtureErr
				}
				return target, nil
			}
			serve := make(chan *ipn.ServeConfig, 1)
			w.setServe = func(_ context.Context, config *ipn.ServeConfig) error {
				if tc == "serve" {
					return fixtureErr
				}
				serve <- config
				return nil
			}
			command := w.command
			w.command = func(ctx context.Context, name string, argv ...string) *exec.Cmd {
				if name == "tailscaled" {
					if slices.Contains(argv, "--tun=userspace-networking") == l.NeedsTUN() {
						t.Error("daemon TUN mode does not match launch")
					}
					if tc == "start" {
						return exec.CommandContext(ctx, filepath.Join(t.TempDir(), "missing"))
					}
				}
				if name == "tailscale" && tc == "key" {
					return exec.CommandContext(ctx, "false")
				}
				return command(ctx, name, argv...)
			}
			if tc == "marker" {
				w.marker += "/missing"
			}
			if tc != "ready" && tc != "tun" {
				if err := w.run(ctx); err == nil {
					t.Fatal("failed launch reported success")
				}
				return
			}
			done := make(chan error, 1)
			go func() { done <- w.run(ctx) }()
			timer := time.NewTicker(10 * time.Millisecond)
			defer timer.Stop()
		wait:
			for {
				select {
				case e := <-done:
					t.Fatalf("worker exited before ready: %v", e)
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				case <-timer.C:
					if _, e := os.Stat(w.marker); e == nil {
						break wait
					}
				}
			}
			if _, err := os.Stat(w.boot); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("one-shot launch file retained")
			}
			if tc == "ready" {
				select {
				case config := <-serve:
					if len(config.Foreground) != 1 || config.Foreground["fixture-session"] == nil || config.Foreground["fixture-session"].TCP[8080] == nil || config.Foreground["fixture-session"].TCP[8080].TCPForward != "192.0.2.17:8081" {
						t.Fatalf("unexpected foreground configuration: %+v", config)
					}
				default:
					t.Fatal("worker ready without applying foreground configuration")
				}
				close(hungUp)
			} else {
				cancel()
			}
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("unexpected lifecycle error: %v", err)
				}
			case <-time.After(4 * time.Second):
				t.Fatal("worker failed to shut down")
			}
			if tc == "ready" {
				select {
				case <-closed:
				default:
					t.Fatal("notification watcher not closed")
				}
			}
			if _, err := os.Stat(w.marker); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("ready marker survived shutdown")
			}
		})
	}
}

type nilSessionBus struct{}

func (nilSessionBus) Next() (ipn.Notify, error) { return ipn.Notify{}, nil }
func (nilSessionBus) Close() error              { return nil }
