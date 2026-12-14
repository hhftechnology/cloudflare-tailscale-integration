package manager

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"tailscale.com/derp/derpserver"
	"tailscale.com/net/stun/stuntest"
	"tailscale.com/tailcfg"
	"tailscale.com/tsnet"
	"tailscale.com/tstest/integration/testcontrol"
	"tailscale.com/types/key"
	"tailscale.com/types/logger"
)

type loopbackSTUN struct{}

func (loopbackSTUN) ListenPacket(ctx context.Context, network, _ string) (net.PacketConn, error) {
	return (&net.ListenConfig{}).ListenPacket(ctx, network, "127.0.0.1:0")
}

// Every tailnet gets its own enrollment server, relay, address space and peer.
// Never leave DERPMap nil: testcontrol would then use the production map.
func localTailnet(t *testing.T, ctx context.Context, name string) (string, *tsnet.Server) {
	t.Helper()
	relay := derpserver.New(key.NewNode(), logger.Discard)
	t.Cleanup(func() { relay.Close() })
	server := httptest.NewTLSServer(derpserver.Handler(relay))
	t.Cleanup(server.Close)
	addr := server.Listener.Addr().(*net.TCPAddr)
	stun, closeSTUN := stuntest.ServeWithPacketListener(t, loopbackSTUN{})
	t.Cleanup(closeSTUN)
	control := &testcontrol.Server{
		MagicDNSDomain: name + ".test",
		DNSConfig:      &tailcfg.DNSConfig{Proxied: true},
		Logf:           logger.Discard,
		DERPMap: &tailcfg.DERPMap{Regions: map[tailcfg.DERPRegionID]*tailcfg.DERPRegion{
			1: {RegionID: 1, RegionCode: "local", Nodes: []*tailcfg.DERPNode{{
				Name: "local1", RegionID: 1, HostName: addr.IP.String(), IPv4: addr.IP.String(),
				IPv6: "none", DERPPort: addr.Port, STUNPort: stun.Port,
				STUNTestIP: stun.IP.String(), InsecureForTests: true,
			}}},
		}},
	}
	control.HTTPTestServer = httptest.NewUnstartedServer(control)
	control.HTTPTestServer.Start()
	t.Cleanup(control.HTTPTestServer.Close)
	peer := &tsnet.Server{
		Dir: t.TempDir(), Hostname: "client-" + name, ControlURL: control.HTTPTestServer.URL,
		AuthKey: "synthetic-client", Ephemeral: true, Logf: logger.Discard, UserLogf: logger.Discard,
	}
	t.Cleanup(func() { peer.Close() })
	if _, err := peer.Up(ctx); err != nil {
		t.Fatal(err)
	}
	return control.HTTPTestServer.URL, peer
}

func TestPrivateNetwork(t *testing.T) {
	// A restart with an empty key must use saved state, never host credentials.
	for _, name := range []string{"TS_AUTHKEY", "TS_AUTH_KEY", "TS_CLIENT_SECRET", "TS_CLIENT_ID", "TS_ID_TOKEN", "TS_AUDIENCE", "TS_CONTROL_URL"} {
		t.Setenv(name, "")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	home, homePeer := localTailnet(t, ctx, "home")
	lab, labPeer := localTailnet(t, ctx, "lab")
	apps := map[string]string{}
	for _, name := range []string{"red", "blue"} {
		app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, name+r.URL.Path)
		}))
		t.Cleanup(app.Close)
		apps[name+":8080"] = app.Listener.Addr().String()
	}
	dir := t.TempDir()
	start := func() *Runtime {
		rt := NewRuntime(dir)
		t.Cleanup(rt.Close)
		rt.controlURL = func(id string) string {
			if id == "a" {
				return home
			}
			return lab
		}
		// The production dialer intentionally rejects same-host origins.
		// Resolve exactly the two synthetic names here, without host DNS.
		rt.dial = func(ctx context.Context, network, target string) (net.Conn, error) {
			addr, ok := apps[target]
			if !ok {
				return nil, errors.New("unknown test origin")
			}
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		}
		return rt
	}
	rt := start()
	c := Config{
		Services: []Service{{"red", "Red", "http://red:8080"}, {"blue", "Blue", "http://blue:8080"}},
		Connectors: []Connector{
			{ID: "a", Name: "Home", Kind: "tailscale", Hostname: "home", Enabled: true, AuthKey: "synthetic-home"},
			{ID: "b", Name: "Lab", Kind: "tailscale", Hostname: "lab", Enabled: true, AuthKey: "synthetic-lab"},
		},
		Routes: []Route{{ID: "ra", ServiceID: "red", ConnectorID: "a", Port: 8080}, {ID: "rb", ServiceID: "blue", ConnectorID: "b", Port: 8080}},
	}
	apply := func(i int) string {
		t.Helper()
		if err := validate(c); err != nil {
			t.Fatal(err)
		}
		x := c.Connectors[i]
		if err := rt.Set(ctx, x, c, false); err != nil {
			t.Fatal(err)
		}
		if rt.Status(x.ID) != "active" {
			t.Fatal("node did not become active")
		}
		ip, _ := rt.nodes[x.ID].node.TailscaleIPs()
		return net.JoinHostPort(ip.String(), "8080")
	}
	check := func(peer *tsnet.Server, addr, want string) {
		t.Helper()
		tr := &http.Transport{DialContext: peer.Dial, DisableKeepAlives: true}
		defer tr.CloseIdleConnections()
		client := &http.Client{Transport: tr, Timeout: 2 * time.Second}
		deadline, stop := context.WithTimeout(ctx, 10*time.Second)
		defer stop()
		for {
			req, err := http.NewRequestWithContext(deadline, "GET", "http://"+addr+"/probe", nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := client.Do(req)
			if err == nil {
				body, readErr := io.ReadAll(resp.Body)
				resp.Body.Close()
				if readErr != nil || string(body) != want+"/probe" || want == "" {
					t.Fatalf("unexpected response at %s, wanted %q", addr, want)
				}
				return
			}
			if want == "" && deadline.Err() == nil {
				return
			}
			select {
			case <-deadline.Done():
				t.Fatalf("peer could not reach %s: %v", addr, err)
			case <-time.After(50 * time.Millisecond):
			}
		}
	}
	a, b := apply(0), apply(1)
	if a != b {
		t.Fatal("fixture requires overlapping addresses")
	}
	check(homePeer, a, "red")
	check(labPeer, b, "blue")
	extra := strings.TrimSuffix(a, ":8080") + ":8081"
	check(homePeer, extra, "")
	c.Routes = append(c.Routes, Route{ID: "extra", ServiceID: "blue", ConnectorID: "a", Port: 8081})
	apply(0)
	check(homePeer, extra, "blue")
	check(labPeer, extra, "")
	rt.Close()
	rt = start()
	for i := range c.Connectors {
		c.Connectors[i].AuthKey = ""
	}
	if apply(0) != a || apply(1) != b {
		t.Fatal("node addresses changed across restart")
	}
	check(homePeer, a, "red")
	check(labPeer, b, "blue")
	check(homePeer, extra, "blue")
	c.Routes = c.Routes[1:]
	apply(0)
	check(homePeer, a, "")
	check(homePeer, extra, "blue")
	check(labPeer, b, "blue")
}
