package manager

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

type Service struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Target string `json:"target"`
}
type Connector struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	Kind            string `json:"kind"`
	Enabled         bool   `json:"enabled"`
	Hostname        string `json:"hostname,omitempty"`
	Mode            string `json:"mode,omitempty"`
	TunnelID        string `json:"tunnelId,omitempty"`
	AccountID       string `json:"accountId,omitempty"`
	ZoneID          string `json:"zoneId,omitempty"`
	Token           string `json:"token,omitempty"`
	APIToken        string `json:"apiToken,omitempty"`
	AuthKey         string `json:"authKey,omitempty"`
	SSH             bool   `json:"ssh,omitempty"`
	ExitNode        bool   `json:"exitNode,omitempty"`
	AdvertiseRoutes string `json:"advertiseRoutes,omitempty"`
	AcceptRoutes    bool   `json:"acceptRoutes,omitempty"`
	AcceptDNS       bool   `json:"acceptDNS,omitempty"`
	Status          string `json:"status,omitempty"`
	Error           string `json:"error,omitempty"`
}
type Route struct {
	ID          string `json:"id"`
	ServiceID   string `json:"serviceId"`
	ConnectorID string `json:"connectorId"`
	Port        int    `json:"port,omitempty"`
	Hostname    string `json:"hostname,omitempty"`
	Access      string `json:"access,omitempty"`
	PolicyID    string `json:"policyId,omitempty"`
	Status      string `json:"status,omitempty"`
	Error       string `json:"error,omitempty"`
}
type Config struct {
	ID         string      `json:"id,omitempty"`
	Version    int         `json:"version"`
	Services   []Service   `json:"services"`
	Connectors []Connector `json:"connectors"`
	Routes     []Route     `json:"routes"`
}

func empty() Config {
	return Config{Services: []Service{}, Connectors: []Connector{}, Routes: []Route{}}
}
func (c Config) connector(id string) Connector {
	for _, x := range c.Connectors {
		if x.ID == id {
			return x
		}
	}
	return Connector{}
}
func (c Config) service(id string) Service {
	for _, s := range c.Services {
		if s.ID == id {
			return s
		}
	}
	return Service{}
}
func (c Config) bindings(id string) []Route {
	var routes []Route
	for _, r := range c.Routes {
		if r.ConnectorID == id {
			routes = append(routes, r)
		}
	}
	return routes
}
func redact(c Config) Config {
	c.Connectors = slices.Clone(c.Connectors)
	c.Routes = slices.Clone(c.Routes)
	for i := range c.Connectors {
		x := &c.Connectors[i]
		x.Token = ""
		x.APIToken = ""
		x.AuthKey = ""
	}
	return c
}

// Token-only external tunnels can be completed before guided import. Once
// supplied, provider IDs stay bound to this connector and its credentials.
func sameProvider(old, next Connector) bool {
	match := func(a, b string) bool {
		return a == b || (old.Kind == "cloudflare" && old.Mode == "external" && a == "")
	}
	return old.Kind == next.Kind && match(old.TunnelID, next.TunnelID) &&
		match(old.AccountID, next.AccountID) && match(old.ZoneID, next.ZoneID)
}

func clean(c *Config, prev Config) error {
	if c.Services == nil || c.Connectors == nil || c.Routes == nil {
		return errors.New("submit all three configuration lists")
	}
	for i := range c.Connectors {
		x := &c.Connectors[i]
		x.Status = ""
		x.Error = ""
		old := prev.connector(x.ID)
		if old.ID != "" {
			if !sameProvider(old, *x) {
				return errors.New("create a new connector to change provider identifiers")
			}
			if x.Token == "" {
				x.Token = old.Token
			}
			if x.APIToken == "" {
				x.APIToken = old.APIToken
			}
			if x.AuthKey == "" {
				x.AuthKey = old.AuthKey
			}
		}
	}
	for i := range c.Routes {
		r := &c.Routes[i]
		r.Error = ""
		r.Status = ""
		r.Hostname = strings.ToLower(r.Hostname)
	}
	return validate(*c)
}
func privateOnly(a, b Config) bool {
	if !slices.Equal(a.Services, b.Services) || !slices.Equal(a.Connectors, b.Connectors) {
		return false
	}
	cf := func(c Config) []Route {
		return slices.DeleteFunc(slices.Clone(c.Routes), func(r Route) bool { return c.connector(r.ConnectorID).Kind != "cloudflare" })
	}
	return slices.Equal(cf(a), cf(b))
}

var identifier = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$")
var label = regexp.MustCompile("(?i)^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$")

func dnsName(s string) bool {
	if len(s) > 253 {
		return false
	}
	for part := range strings.SplitSeq(s, ".") {
		if !label.MatchString(part) {
			return false
		}
	}
	return true
}

var tail4 = netip.MustParsePrefix("100.64.0.0/10")
var tail6 = netip.MustParsePrefix("fd7a:115c:a1e0::/48")

func blockedIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	return !ip.IsGlobalUnicast() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || tail4.Contains(ip) || tail6.Contains(ip)
}
func destination(s string) (string, error) {
	bad := errors.New("use an application URL with http, https or tcp and an explicit port")
	u, err := url.Parse(s)
	if err != nil || u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Hostname() == "" || !slices.Contains([]string{"http", "https", "tcp"}, u.Scheme) {
		return "", bad
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || port < 1 || port > 65535 {
		return "", bad
	}
	h := strings.ToLower(u.Hostname())
	if ip, e := netip.ParseAddr(h); e == nil {
		if blockedIP(ip) {
			return "", bad
		}
	} else if !dnsName(h) || strings.HasSuffix(h, ".localhost") || slices.Contains([]string{"localhost", "manager", "gateway", "agent", "host.docker.internal", "gateway.docker.internal", "metadata.google.internal"}, h) {
		return "", bad
	}
	return net.JoinHostPort(h, u.Port()), nil
}
func validate(c Config) error {
	seen := map[string]bool{}
	unique := func(key string) bool {
		if seen[key] {
			return false
		}
		seen[key] = true
		return true
	}
	valid := func(id string) bool { return identifier.MatchString(id) && unique("id:"+id) }
	for _, s := range c.Services {
		if !valid(s.ID) || strings.TrimSpace(s.Name) == "" {
			return errors.New("invalid or duplicate service")
		}
		if _, err := destination(s.Target); err != nil {
			return fmt.Errorf("%s: %w", s.Name, err)
		}
	}
	for _, x := range c.Connectors {
		if !valid(x.ID) || strings.TrimSpace(x.Name) == "" {
			return errors.New("invalid or duplicate connector")
		}
		switch x.Kind {
		case "cloudflare":
			if x.Mode != "managed" && x.Mode != "external" {
				return errors.New("choose tunnel ownership")
			}
			if x.Enabled && x.Token == "" {
				return errors.New("enabled tunnel needs a run token")
			}
			if x.Token != "" && (x.TunnelID != "" || x.AccountID != "") {
				var token struct {
					Account string `json:"a"`
					Tunnel  string `json:"t"`
					Secret  []byte `json:"s"`
				}
				data, err := base64.StdEncoding.DecodeString(x.Token)
				if err != nil || json.Unmarshal(data, &token) != nil || len(token.Secret) == 0 ||
					x.TunnelID != "" && !strings.EqualFold(token.Tunnel, x.TunnelID) ||
					x.AccountID != "" && !strings.EqualFold(token.Account, x.AccountID) {
					return errors.New("run token does not match this tunnel and account")
				}
			}
			if x.TunnelID != "" && (!identifier.MatchString(x.TunnelID) || !unique("tunnel:"+strings.ToLower(x.TunnelID))) {
				return errors.New("invalid or duplicate tunnel ID")
			}
			if x.Mode == "managed" && (x.TunnelID == "" || !identifier.MatchString(x.AccountID) || !identifier.MatchString(x.ZoneID) || x.APIToken == "") {
				return errors.New("managed tunnels require API token, tunnel, account and zone IDs")
			}
		case "tailscale", "advanced":
			if !label.MatchString(x.Hostname) || !unique("node:"+strings.ToLower(x.Hostname)) {
				return errors.New("give each node a unique valid hostname")
			}
			if x.Kind != "advanced" && (x.SSH || x.ExitNode || x.AcceptDNS || x.AcceptRoutes || x.AdvertiseRoutes != "") {
				return errors.New("advanced features require an isolated worker")
			}
			if x.AdvertiseRoutes != "" {
				for _, v := range strings.Split(x.AdvertiseRoutes, ",") {
					if prefix, err := netip.ParsePrefix(strings.TrimSpace(v)); err != nil || prefix.Bits() == 0 {
						return errors.New("invalid advertised subnet")
					}
				}
			}
		default:
			return errors.New("unknown connector type")
		}
	}
	for _, r := range c.Routes {
		x := c.connector(r.ConnectorID)
		s := c.service(r.ServiceID)
		if !valid(r.ID) || s.ID == "" || x.ID == "" {
			return errors.New("invalid route or missing service or connector")
		}
		if x.Kind == "cloudflare" {
			if x.Mode != "managed" || r.Port != 0 || !strings.Contains(r.Hostname, ".") || !dnsName(r.Hostname) || !unique("host:"+strings.ToLower(r.Hostname)) || strings.HasPrefix(s.Target, "tcp:") {
				return errors.New("require managed tunnel, unique hostname and HTTP service")
			}
			if (r.Access != "protected" && r.Access != "public") || (r.Access == "protected" && r.PolicyID == "") {
				return errors.New("select an Access policy or explicitly choose public")
			}
		} else if r.Port < 1 || r.Port > 65535 || r.Hostname != "" || r.Access != "" || r.PolicyID != "" || r.Port == 22 && x.SSH || !unique(fmt.Sprintf("port:%s:%d", x.ID, r.Port)) {
			return errors.New("invalid or conflicting private listener")
		}
	}
	return nil
}
