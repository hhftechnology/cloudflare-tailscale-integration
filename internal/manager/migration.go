package manager

import (
	"errors"
	"os"
	"strconv"
	"strings"
)

// LegacyConfigured distinguishes a first-run migration from a clean setup.
// Check only the presence of values. Never put credentials into diagnostics.
func LegacyConfigured() bool {
	for _, name := range []string{
		"ENABLE_TAILSCALE", "ENABLE_CLOUDFLARE", "TAILSCALE_AUTH_KEY", "TAILSCALE_AUTHKEY",
		"TAILSCALE_HOSTNAME", "CLOUDFLARE_TUNNEL_TOKEN", "CLOUDFLARED_TOKEN",
		"CLOUDFLARE_TUNNEL_ID", "TARGET_PORTS", "SERVICE_PORT",
		"TAILSCALE_SSH", "TAILSCALE_ACCEPT_DNS", "TAILSCALE_ACCEPT_ROUTES",
		"TAILSCALE_ADVERTISE_EXIT_NODE", "TAILSCALE_ADVERTISE_ROUTES",
	} {
		if os.Getenv(name) != "" {
			return true
		}
	}
	return false
}

// Legacy builds a review-only draft from the environment the old container saw.
// The caller must persist it only on first import, encrypted, and redact before
// displaying. Never read, move or modify a running tailscaled's private state.
func Legacy() (Config, []string, error) {
	c := empty()
	var warnings []string
	for _, name := range []string{"ENABLE_TAILSCALE", "ENABLE_CLOUDFLARE"} {
		if v := os.Getenv(name); v != "" && v != "true" && v != "false" {
			return empty(), nil, errors.New("set " + name + " to true or false")
		}
	}
	for _, pair := range [][2]string{
		{"TAILSCALE_AUTHKEY", "TAILSCALE_AUTH_KEY"},
		{"CLOUDFLARED_TOKEN", "CLOUDFLARE_TUNNEL_TOKEN"},
		{"SERVICE_PORT", "TARGET_PORTS"},
	} {
		alias, effective := os.Getenv(pair[0]), os.Getenv(pair[1])
		if alias == "" {
			continue
		}
		if effective != "" && alias != effective {
			return empty(), warnings, errors.New("conflicting " + pair[0] + " and " + pair[1] + ". Choose a value for " + pair[1] + " and remove " + pair[0])
		}
		warnings = append(warnings, pair[0]+" had no effect. Only "+pair[1]+" was used.")
	}
	if os.Getenv("ENABLE_TAILSCALE") == "true" {
		node := Connector{
			ID: "legacy-tailscale", Name: "Legacy Tailscale", Kind: "tailscale",
			Hostname: os.Getenv("TAILSCALE_HOSTNAME"), AuthKey: os.Getenv("TAILSCALE_AUTH_KEY"),
			AdvertiseRoutes: os.Getenv("TAILSCALE_ADVERTISE_ROUTES"),
		}
		if node.Hostname == "" {
			node.Hostname = "legacy-tailscale"
			warnings = append(warnings, "The old container supplied its own hostname. Check the proposed name before applying.")
		}
		node.Enabled = node.AuthKey != ""
		if !node.Enabled {
			warnings = append(warnings, "TAILSCALE_AUTH_KEY was absent. The node remains disabled.")
		}
		for name, field := range map[string]*bool{
			"TAILSCALE_SSH":                 &node.SSH,
			"TAILSCALE_ACCEPT_ROUTES":       &node.AcceptRoutes,
			"TAILSCALE_ADVERTISE_EXIT_NODE": &node.ExitNode,
			"TAILSCALE_ACCEPT_DNS":          &node.AcceptDNS,
		} {
			if v := os.Getenv(name); v != "" {
				b, err := strconv.ParseBool(v)
				if err != nil {
					return empty(), warnings, errors.New("invalid legacy boolean in " + name)
				}
				*field = b
			}
		}
		if node.SSH || node.AcceptRoutes || node.ExitNode || node.AcceptDNS || node.AdvertiseRoutes != "" {
			node.Kind = "advanced"
			if os.Getenv("TAILSCALE_ACCEPT_DNS") == "" {
				node.AcceptDNS = true
			}
			warnings = append(warnings, "These settings require a restricted agent and an isolated Tailscale worker.")
		} else if os.Getenv("TAILSCALE_ACCEPT_DNS") == "" {
			warnings = append(warnings, "The legacy default accepted DNS. Embedded nodes do not change host DNS. Choose an advanced worker for that setting.")
		}
		warnings = append(warnings, "Back up the original node state and stop the old container before transferring its identity. An enrollment key alone creates a new node.")
		c.Connectors = append(c.Connectors, node)
		ports := os.Getenv("TARGET_PORTS")
		if ports == "" {
			ports = "3000"
		}
		for _, raw := range strings.Split(ports, ",") {
			port, err := strconv.ParseUint(strings.TrimSpace(raw), 10, 16)
			if err != nil || port == 0 {
				return empty(), warnings, errors.New("TARGET_PORTS must list TCP ports from 1 to 65535 separated by commas")
			}
			p := strconv.Itoa(int(port))
			s := Service{ID: "legacy-app-" + p, Name: "app " + p, Target: "tcp://app:" + p}
			c.Services = append(c.Services, s)
			c.Routes = append(c.Routes, Route{ID: "legacy-port-" + p, ServiceID: s.ID, ConnectorID: node.ID, Port: int(port)})
		}
	}
	if os.Getenv("ENABLE_CLOUDFLARE") == "true" {
		tunnel := Connector{ID: "legacy-cloudflare", Name: "Legacy Cloudflare", Kind: "cloudflare",
			Mode: "external", Token: os.Getenv("CLOUDFLARE_TUNNEL_TOKEN")}
		tunnel.Enabled = tunnel.Token != ""
		if tunnel.Enabled && os.Getenv("CLOUDFLARE_TUNNEL_ID") != "" {
			warnings = append(warnings, "The old script preferred the run token and ignored CLOUDFLARE_TUNNEL_ID. The ID was omitted.")
		}
		if !tunnel.Enabled {
			tunnel.TunnelID = os.Getenv("CLOUDFLARE_TUNNEL_ID")
			warnings = append(warnings, "A tunnel ID alone cannot start this connector. Provide a run token before enabling it.")
		}
		c.Connectors = append(c.Connectors, tunnel)
	}
	if err := validate(c); err != nil {
		return empty(), warnings, err
	}
	if len(c.Connectors) == 0 {
		warnings = append(warnings, "No enabled legacy providers found. Check ENABLE_TAILSCALE and ENABLE_CLOUDFLARE in the container environment.")
	}
	return c, warnings, nil
}
