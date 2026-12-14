package manager

import (
	"encoding/json"
	"strings"
	"testing"
)

func legacyEnv(t *testing.T, settings map[string]string) {
	t.Helper()
	// Never inherit a real deployment's settings or credentials.
	for _, name := range []string{
		"ENABLE_TAILSCALE", "ENABLE_CLOUDFLARE",
		"TAILSCALE_AUTH_KEY", "TAILSCALE_AUTHKEY", "TAILSCALE_HOSTNAME",
		"TAILSCALE_SSH", "TAILSCALE_ACCEPT_DNS", "TAILSCALE_ACCEPT_ROUTES",
		"TAILSCALE_ADVERTISE_ROUTES", "TAILSCALE_ADVERTISE_EXIT_NODE",
		"CLOUDFLARE_TUNNEL_TOKEN", "CLOUDFLARE_TUNNEL_ID", "CLOUDFLARED_TOKEN",
		"TARGET_PORTS", "SERVICE_PORT",
	} {
		t.Setenv(name, settings[name])
	}
}

func TestLegacyEffectiveSettings(t *testing.T) {
	legacyEnv(t, nil)
	if LegacyConfigured() {
		t.Fatal("clean install should not require migration")
	}
	t.Setenv("ENABLE_TAILSCALE", "TRUE")
	if _, _, err := Legacy(); !LegacyConfigured() || err == nil {
		t.Fatal("invalid legacy enable flag should not result in an empty migration")
	}
	legacyEnv(t, map[string]string{
		"ENABLE_TAILSCALE": "true", "ENABLE_CLOUDFLARE": "true",
		"TAILSCALE_AUTH_KEY": "synthetic-key", "TAILSCALE_HOSTNAME": "legacy",
		"CLOUDFLARE_TUNNEL_TOKEN": "synthetic-token", "CLOUDFLARE_TUNNEL_ID": "ignored",
		"TARGET_PORTS": "3001, 8080",
	})
	c, warnings, err := Legacy()
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Connectors) != 2 || len(c.Services) != 2 || len(c.Routes) != 2 {
		t.Fatal("expected two connectors and two forwarded ports")
	}
	node, tunnel := c.Connectors[0], c.Connectors[1]
	if !node.Enabled || node.Kind != "tailscale" || node.Hostname != "legacy" || node.AuthKey != "synthetic-key" {
		t.Fatal("incorrect Tailscale settings")
	}
	if !tunnel.Enabled || tunnel.Mode != "external" || tunnel.TunnelID != "" || tunnel.Token != "synthetic-token" {
		t.Fatal("incorrect tunnel ownership or credential precedence")
	}
	for i, target := range []string{"tcp://app:3001", "tcp://app:8080"} {
		r := c.Routes[i]
		if r.ConnectorID != node.ID || r.Port != []int{3001, 8080}[i] || c.service(r.ServiceID).Target != target {
			t.Fatal("forwarding changed")
		}
	}
	view, err := json.Marshal(redact(c))
	if err != nil || strings.Contains(string(view)+strings.Join(warnings, " "), "synthetic-") {
		t.Fatal("secret in migration preview")
	}
}

func TestLegacyExampleAliasesNeverEnableRoutes(t *testing.T) {
	legacyEnv(t, map[string]string{
		"ENABLE_TAILSCALE": "true", "ENABLE_CLOUDFLARE": "true",
		"TAILSCALE_AUTHKEY": "synthetic-key", "CLOUDFLARED_TOKEN": "synthetic-token",
		"SERVICE_PORT": "8080",
	})
	c, warnings, err := Legacy()
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Routes) != 1 || c.Routes[0].Port != 3000 || c.Services[0].Target != "tcp://app:3000" {
		t.Fatal("legacy default port was not preserved")
	}
	for _, x := range c.Connectors {
		if x.Enabled || x.AuthKey != "" || x.Token != "" {
			t.Fatal("used example-only credential")
		}
	}
	msg := strings.Join(warnings, " ")
	for _, alias := range []string{"TAILSCALE_AUTHKEY", "CLOUDFLARED_TOKEN", "SERVICE_PORT"} {
		if !strings.Contains(msg, alias) {
			t.Fatalf("missing warning for %s", alias)
		}
	}
	if strings.Contains(msg, "synthetic-") {
		t.Fatal("credential in alias warning")
	}
}

func TestLegacyRejectsAmbiguityAndInvalidValues(t *testing.T) {
	for name, settings := range map[string]map[string]string{
		"key":       {"TAILSCALE_AUTH_KEY": "synthetic-first", "TAILSCALE_AUTHKEY": "synthetic-second"},
		"token":     {"CLOUDFLARE_TUNNEL_TOKEN": "synthetic-first", "CLOUDFLARED_TOKEN": "synthetic-second"},
		"port":      {"SERVICE_PORT": "8080", "TARGET_PORTS": "9090"},
		"zero":      {"TARGET_PORTS": "0"},
		"overflow":  {"TARGET_PORTS": "65536"},
		"duplicate": {"TARGET_PORTS": "80,080"},
		"missing":   {"TARGET_PORTS": "80,,21"},
		"flag":      {"TAILSCALE_SSH": "synthetic-mistake"},
		"subnet":    {"TAILSCALE_ADVERTISE_ROUTES": "synthetic-mistake"},
	} {
		t.Run(name, func(t *testing.T) {
			settings["ENABLE_TAILSCALE"] = "true"
			settings["ENABLE_CLOUDFLARE"] = "true"
			legacyEnv(t, settings)
			c, warnings, err := Legacy()
			if err == nil || len(c.Connectors)+len(c.Routes)+len(c.Services) != 0 {
				t.Fatal("expected an error and no partial draft")
			}
			if strings.Contains(err.Error()+strings.Join(warnings, " "), "synthetic-") {
				t.Fatal("exposed private value")
			}
		})
	}
}

func TestLegacyAdvancedAndDisabled(t *testing.T) {
	legacyEnv(t, map[string]string{
		"ENABLE_TAILSCALE": "true", "TAILSCALE_AUTH_KEY": "synthetic-key",
		"TAILSCALE_SSH": "true", "TAILSCALE_ADVERTISE_ROUTES": "10.0.0.0/24",
		"TAILSCALE_ADVERTISE_EXIT_NODE": "true", "TAILSCALE_ACCEPT_ROUTES": "true",
		"ENABLE_CLOUDFLARE": "false", "CLOUDFLARE_TUNNEL_TOKEN": "synthetic-token",
	})
	c, _, err := Legacy()
	if err != nil || len(c.Connectors) != 1 {
		t.Fatal("unexpected connector selection")
	}
	node := c.Connectors[0]
	if node.Kind != "advanced" || !node.SSH || !node.AcceptDNS || !node.ExitNode || !node.AcceptRoutes || node.AdvertiseRoutes != "10.0.0.0/24" {
		t.Fatal("advanced settings lost")
	}
	t.Setenv("ENABLE_TAILSCALE", "false")
	t.Setenv("ENABLE_CLOUDFLARE", "true")
	t.Setenv("CLOUDFLARE_TUNNEL_TOKEN", "")
	t.Setenv("CLOUDFLARE_TUNNEL_ID", "example")
	c, _, err = Legacy()
	if err != nil || len(c.Connectors) != 1 || c.Connectors[0].Enabled || c.Connectors[0].TunnelID != "example" || len(c.Routes) != 0 {
		t.Fatal("ID-only tunnel or disabled private routes became active")
	}
}

func TestLegacyDisabledProvidersReturnsNotice(t *testing.T) {
	legacyEnv(t, map[string]string{"ENABLE_TAILSCALE": "false", "ENABLE_CLOUDFLARE": "false"})
	c, warnings, err := Legacy()
	if err != nil || len(c.Connectors)+len(c.Services)+len(c.Routes) != 0 || len(warnings) != 1 ||
		!strings.Contains(warnings[0], "No enabled legacy providers") {
		t.Fatalf("unexpected result for disabled providers: %+v, %v, %v", c, warnings, err)
	}
}
