package manager

import (
	"reflect"
	"testing"
)

func sample() Config {
	return Config{Version: 1, Services: []Service{{"svc", "Hello", "http://hello:8080"}}, Connectors: []Connector{{ID: "a", Name: "Home", Kind: "tailscale", Hostname: "home", Enabled: true, AuthKey: "private"}, {ID: "b", Name: "Lab", Kind: "tailscale", Hostname: "lab", Enabled: true}}, Routes: []Route{{ID: "ra", ConnectorID: "a", ServiceID: "svc", Port: 80}, {ID: "rb", ConnectorID: "b", ServiceID: "svc", Port: 80}}}
}
func TestBoundaries(t *testing.T) {
	c := sample()
	if err := validate(c); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"http://localhost:8000", "tcp://127.0.0.1:88", "http://169.254.169.254:80", "http://manager:8080", "http://foo:0", "https://a:b@hi:90", "http://hello:80/x", "http://[::1]:8080"} {
		c.Services[0].Target = bad
		if validate(c) == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	c = sample()
	c.Routes[1].ConnectorID = "a"
	if validate(c) == nil {
		t.Fatal("duplicate listener")
	}
	c = sample()
	c.Connectors[0].ID = "../a"
	if validate(c) == nil {
		t.Fatal("path escape")
	}
}
func TestPrivateOnly(t *testing.T) {
	old := sample()
	now := sample()
	now.Routes[0].Port = 9090
	if !privateOnly(old, now) {
		t.Fatal("cannot edit port")
	}
	now.Services[0].Target = "http://another:99"
	if privateOnly(old, now) {
		t.Fatal("redirected service")
	}
	now = sample()
	now.Connectors[0].AuthKey = "another"
	if privateOnly(old, now) {
		t.Fatal("secret changed")
	}
	if reflect.DeepEqual(old, redact(old)) || old.Connectors[0].AuthKey != "private" {
		t.Fatal("redaction mutated state")
	}
}

func TestCompleteExternalTunnel(t *testing.T) {
	previous := empty()
	previous.Connectors = []Connector{{ID: "external", Name: "Legacy", Kind: "cloudflare", Mode: "external", Token: "run"}}
	next := empty()
	next.Connectors = []Connector{{ID: "external", Name: "Legacy", Kind: "cloudflare", Mode: "external", AccountID: "account", ZoneID: "zone", TunnelID: "tunnel"}}
	if err := clean(&next, previous); err != nil || next.Connectors[0].Token != "run" {
		t.Fatalf("could not add IDs to a token-only tunnel: %v", err)
	}
	other := next.Connectors[0]
	other.ZoneID = "other"
	if sameProvider(next.Connectors[0], other) {
		t.Fatal("changed a bound zone")
	}
}
