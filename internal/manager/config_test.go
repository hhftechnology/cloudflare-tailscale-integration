package manager

import (
	"encoding/base64"
	"reflect"
	"strings"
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
	token := base64.StdEncoding.EncodeToString([]byte(`{"a":"account","t":"tunnel","s":"dGVzdA=="}`))
	previous := empty()
	previous.Connectors = []Connector{{ID: "external", Name: "Legacy", Kind: "cloudflare", Mode: "external", Token: token}}
	next := empty()
	next.Connectors = []Connector{{ID: "external", Name: "Legacy", Kind: "cloudflare", Mode: "external", AccountID: "account", ZoneID: "zone", TunnelID: "tunnel"}}
	if err := clean(&next, previous); err != nil || next.Connectors[0].Token != token {
		t.Fatalf("could not add IDs to a token-only tunnel: %v", err)
	}
	other := next.Connectors[0]
	other.ZoneID = "other"
	if sameProvider(next.Connectors[0], other) {
		t.Fatal("changed a bound zone")
	}
	next.Connectors[0].TunnelID = "unrelated"
	if validate(next) == nil {
		t.Fatal("accepted a token from another tunnel")
	}
}

func TestConnectorAndRouteValidation(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*Config)
		want string
	}{
		{"empty service name", func(c *Config) { c.Services[0].Name = " " }, "invalid or duplicate service"},
		{"unknown connector kind", func(c *Config) { c.Connectors[0].Kind = "unknown" }, "unknown connector type"},
		{"case insensitive duplicate hostname", func(c *Config) { c.Connectors[1].Hostname = "HOME" }, "unique valid hostname"},
		{"embedded node cannot accept DNS", func(c *Config) { c.Connectors[0].AcceptDNS = true }, "isolated worker"},
		{"malformed advertised subnet", func(c *Config) {
			c.Connectors[0].Kind = "advanced"
			c.Connectors[0].AdvertiseRoutes = "10.9.0.0/999"
		}, "invalid advertised subnet"},
		{"multiple valid subnets", func(c *Config) {
			c.Connectors[0].Kind = "advanced"
			c.Connectors[0].AdvertiseRoutes = "10.9.0.0/16, 10.10.0.0/16"
		}, ""},
		{"missing service", func(c *Config) { c.Routes[0].ServiceID = "missing" }, "missing service or connector"},
		{"tunnel requires ownership choice", func(c *Config) { c.Connectors[0].Kind = "cloudflare" }, "choose tunnel ownership"},
		{"enabled tunnel requires token", func(c *Config) {
			c.Connectors[0].Kind = "cloudflare"
			c.Connectors[0].Mode = "external"
		}, "needs a run token"},
		{"managed tunnel requires provider binding", func(c *Config) {
			c.Connectors[0].Kind = "cloudflare"
			c.Connectors[0].Mode = "managed"
			c.Connectors[0].Enabled = false
		}, "require API token"},
		{"external tunnel cannot own managed route", func(c *Config) {
			c.Connectors[0].Kind = "cloudflare"
			c.Connectors[0].Mode = "external"
			c.Connectors[0].Enabled = false
		}, "require managed tunnel"},
		{"protected route requires a policy", func(c *Config) {
			c.Connectors[0] = Connector{ID: "a", Name: "Tunnel", Kind: "cloudflare", Mode: "managed", AccountID: "acct", ZoneID: "zone", TunnelID: "tun", APIToken: "fixture"}
			c.Routes[0].Port = 0
			c.Routes[0].Hostname = "app.example.test"
			c.Routes[0].Access = "protected"
		}, "select an Access policy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := sample()
			tc.edit(&c)
			err := validate(c)
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("validation error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestCleanKeepsBoundProviderAndRejectsRetargeting(t *testing.T) {
	previous := sample()
	next := sample()
	next.Connectors[0].Kind = "advanced"
	if err := clean(&next, previous); err == nil || !strings.Contains(err.Error(), "create a new connector") {
		t.Fatalf("retargeted existing provider: %v", err)
	}
}

func TestDestinationNormalizesAddresses(t *testing.T) {
	for _, tc := range []struct {
		url, want string
	}{
		{"https://EXAMPLE.NET:443", "example.net:443"},
		{"tcp://[2001:db8::1]:1234", "[2001:db8::1]:1234"},
		{"http://192.0.2.1:8080", "192.0.2.1:8080"},
		{"http://-bad.example:80", ""},
		{"http://" + strings.Repeat("a.", 126) + "aaa:80", ""},
	} {
		got, err := destination(tc.url)
		if got != tc.want || (err != nil) != (tc.want == "") {
			t.Errorf("destination(%q) = %q, %v; want %q", tc.url, got, err, tc.want)
		}
	}
}
