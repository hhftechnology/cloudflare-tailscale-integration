//go:build worker_e2e

package advanced

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"tailscale.com/derp/derpserver"
	"tailscale.com/net/netns"
	"tailscale.com/net/stun/stuntest"
	"tailscale.com/tailcfg"
	"tailscale.com/tsnet"
	"tailscale.com/tstest/integration/testcontrol"
	"tailscale.com/types/key"
	"tailscale.com/types/logger"
)

// Run only via scripts/test-workers.sh. No Docker socket, credentials, volume
// state or outside network connectivity is available to this fixture.
func TestWorkerContainers(t *testing.T) {
	id := os.Getenv("CTI_FIXTURE_ID")
	if !strings.HasPrefix(id, "ctitest-") || !identifier.MatchString(id) {
		t.Fatal("run via scripts/test-workers.sh")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	// The fixture shares its DERP server's IP and has no default route.
	// Binding peer sockets to a default interface would prevent self-dial.
	netns.SetEnabled(false)
	defer netns.SetEnabled(true)
	host, _ := os.Hostname()
	ips, err := net.LookupIP(host)
	if err != nil || len(ips) == 0 {
		t.Fatal("fixture IP unavailable")
	}
	ip := ips[0].String()
	listen := func(port int) net.Listener {
		t.Helper()
		ln, err := net.Listen("tcp4", fmt.Sprintf("%s:%d", ip, port))
		if err != nil {
			t.Fatal(err)
		}
		return ln
	}
	relay := derpserver.New(key.NewNode(), logger.Discard)
	defer relay.Close()
	derp := httptest.NewUnstartedServer(derpserver.Handler(relay))
	derp.Listener.Close()
	derp.Listener = listen(0)
	derp.StartTLS()
	defer derp.Close()
	stun, cleanup := stuntest.Serve(t)
	defer cleanup()
	control := &testcontrol.Server{
		AllOnline:      true,
		MagicDNSDomain: "lab.test", DNSConfig: &tailcfg.DNSConfig{Proxied: true}, Logf: logger.Discard,
		SSHPolicy: &tailcfg.SSHPolicy{Rules: []*tailcfg.SSHRule{{Principals: []*tailcfg.SSHPrincipal{{Any: true}}, SSHUsers: map[string]string{"cti": "cti"}, Action: &tailcfg.SSHAction{Accept: true}}}},
		DERPMap:   &tailcfg.DERPMap{Regions: map[tailcfg.DERPRegionID]*tailcfg.DERPRegion{1: {RegionID: 1, RegionCode: "local", Nodes: []*tailcfg.DERPNode{{Name: "local1", RegionID: 1, HostName: ip, IPv4: ip, IPv6: "none", DERPPort: derp.Listener.Addr().(*net.TCPAddr).Port, STUNPort: stun.Port, STUNTestIP: ip, InsecureForTests: true}}}}},
	}
	server := httptest.NewUnstartedServer(control)
	control.HTTPTestServer = server
	server.Listener.Close()
	server.Listener = listen(8080)
	server.Start()
	defer server.Close()

	for i, name := range []string{"red", "blue"} {
		srv := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, name) })}
		go srv.Serve(listen(8100 + i))
		defer srv.Close()
	}
	local := httptest.NewServer(control)
	defer local.Close()
	peer := &tsnet.Server{Dir: t.TempDir(), ControlURL: local.URL, AuthKey: "synthetic", Hostname: "probe", Ephemeral: true, Logf: logger.Discard, UserLogf: logger.Discard}
	defer peer.Close()
	setup, stop := context.WithTimeout(ctx, 15*time.Second)
	defer stop()
	if _, err := peer.Up(setup); err != nil {
		t.Fatal(err)
	}
	t.Log("fixture and peer ready")
	client := NewClient("/run/control/agent.sock")
	set := func(name, op string, s *Settings) {
		t.Helper()
		if err := client.Set(ctx, Request{id + "-" + name, op, s}); err != nil {
			t.Fatalf("%s %s: %v", op, name, err)
		}
		t.Log(op, name)
	}
	node := func(name string) *tailcfg.Node {
		t.Helper()
		for _, n := range control.AllNodes() {
			if n.Hostinfo.Hostname() == name {
				return n
			}
		}
		t.Fatal("missing worker", name)
		return nil
	}
	check := func(name string) {
		t.Helper()
		addr := node(name).Addresses[0].Addr().String()
		h := peer.HTTPClient()
		h.Timeout = 3 * time.Second
		defer h.CloseIdleConnections()
		for range 5 {
			resp, err := h.Get("http://" + addr + ":8443/")
			if err == nil {
				b, err := io.ReadAll(resp.Body)
				resp.Body.Close()
				if err != nil || string(b) != name {
					t.Fatalf("wrong destination for %s: %s", name, b)
				}
				t.Log("verified peer response", name, addr)
				return
			}
			t.Logf("peer dial %s failed: %v", addr, err)
			time.Sleep(300 * time.Millisecond)
		}
		t.Fatal("peer could not reach", name)
	}
	red := &Settings{Hostname: "red", SSH: true, AuthKey: "synthetic", Routes: []Route{{8443, ip + ":8100"}}}
	blue := &Settings{Hostname: "blue", AuthKey: "synthetic", Routes: []Route{{8443, ip + ":8101"}}}
	workerHealth := func(name, want string) {
		t.Helper()
		if got := client.Health(ctx, id+"-"+name).Status; got != want {
			t.Fatalf("%s health = %q, want %q", name, got, want)
		}
	}
	workerHealth("red", "missing")
	set("red", Run, red)
	set("blue", Run, blue)
	workerHealth("red", "healthy")
	workerHealth("blue", "healthy")
	for _, n := range control.AllNodes() {
		t.Log(n.Hostinfo.Hostname(), n.Addresses, n.Endpoints, n.HomeDERP)
	}
	check("red")
	check("blue")
	original := node("red")
	checkSSH(t, ctx, peer, original)
	set("red", Restart, red)
	if node("red").Key != original.Key {
		t.Fatal("restart changed node identity")
	}
	check("red")
	set("red", Stop, nil)
	workerHealth("red", "stopped")
	check("blue")
	set("red", Remove, nil)
	workerHealth("red", "missing")
	check("blue")
	blue.AcceptDNS, blue.AcceptRoutes, blue.ExitNode = true, true, true
	blue.AdvertiseRoutes = ip + "/32"
	set("blue", Run, blue)
	workerHealth("blue", "healthy")
	check("blue")
	t.Log("advertised", node("blue").Hostinfo.RoutableIPs().AsSlice())
	set("blue", Remove, nil)
}

func checkSSH(t *testing.T, ctx context.Context, peer *tsnet.Server, node *tailcfg.Node) {
	t.Helper()
	addr := net.JoinHostPort(node.Addresses[0].Addr().String(), "22")
	conn, err := peer.Dial(ctx, "tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	config := &ssh.ClientConfig{User: "cti", HostKeyCallback: func(_ string, _ net.Addr, k ssh.PublicKey) error {
		for _, pub := range node.Hostinfo.SSH_HostKeys().AsSlice() {
			if key, _, _, _, e := ssh.ParseAuthorizedKey([]byte(pub)); e == nil && bytes.Equal(key.Marshal(), k.Marshal()) {
				return nil
			}
		}
		return fmt.Errorf("worker SSH host key mismatch")
	}}
	c, ch, req, err := ssh.NewClientConn(conn, addr, config)
	if err != nil {
		t.Fatal(err)
	}
	client := ssh.NewClient(c, ch, req)
	defer client.Close()
	session, err := client.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	out, err := session.Output("test ! -e /var/run/docker.sock && test ! -e /run/control && id -un")
	if err != nil || strings.TrimSpace(string(out)) != "cti" {
		t.Fatalf("unexpected SSH account %q: %v", out, err)
	}
	t.Log("SSH verified as cti without Docker or control socket")
}
