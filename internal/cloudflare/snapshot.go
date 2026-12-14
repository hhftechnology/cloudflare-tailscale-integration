package cloudflare

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

type Route struct {
	Hostname string `json:"hostname"`
	Target   string `json:"target"`
	Access   string `json:"access"`
	PolicyID string `json:"policyId,omitempty"`
}

type record struct {
	ID, Name, Type, Content, Comment string
	Proxied                          bool
	Modified                         string `json:"modified_on"`
}

type application struct {
	ID, Name, Domain, Type string
	Updated                string   `json:"updated_at"`
	Domains                []string `json:"self_hosted_domains"`
	Destinations           []struct {
		Type, URI string
		Overrides []json.RawMessage
	}
	PreflightBypass bool `json:"options_preflight_bypass"`
	Policies        []Policy
}

type configuration struct {
	AccountID string          `json:"account_id"`
	TunnelID  string          `json:"tunnel_id"`
	Source    string          `json:"source"`
	Version   *int64          `json:"version"`
	Config    json.RawMessage `json:"config"`
}

// Snapshot is sensitive. Persist it encrypted. Only Routes, Warnings and
// Version are suitable for the management API.
type Snapshot struct {
	Version                               int64
	Routes                                []Route
	Warnings                              []string
	AccountID, TunnelID, ZoneID, ZoneName string
	Config                                json.RawMessage
	DenyUnmatched                         bool
	Apps                                  []application
	Records                               []record
	Policies                              []policyState
	OwnedApps, OwnedRecords               map[string]bool
}

func same(a, b any) bool {
	normalized := func(v any) any {
		raw, _ := json.Marshal(v)
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		var data any
		_ = decoder.Decode(&data)
		return data
	}
	return reflect.DeepEqual(normalized(a), normalized(b))
}
func (s Snapshot) Equal(other Snapshot) bool { return same(s, other) }

func (c *Client) readConfig(ctx context.Context) (configuration, error) {
	var cfg configuration
	_, err := c.request(ctx, "GET", c.config(), nil, &cfg)
	if err != nil {
		return cfg, fmt.Errorf("read tunnel configuration: %w", err)
	}
	if cfg.AccountID != c.account || cfg.TunnelID != c.tunnel || cfg.Source != "cloudflare" ||
		cfg.Version == nil || *cfg.Version < 0 || len(cfg.Config) == 0 {
		return cfg, errors.New("expected a remotely managed Cloudflare tunnel with a configuration version")
	}
	return cfg, nil
}

func (c *Client) Snapshot(ctx context.Context) (Snapshot, error) {
	cfg, err := c.readConfig(ctx)
	if err != nil {
		return Snapshot{}, err
	}
	var zone struct {
		ID, Name string
		Account  struct{ ID string }
	}
	if _, err = c.request(ctx, "GET", "/zones/"+c.zone, nil, &zone); err != nil {
		return Snapshot{}, fmt.Errorf("read DNS zone: %w", err)
	}
	if zone.ID != c.zone || zone.Account.ID != c.account || zone.Name == "" {
		return Snapshot{}, errors.New("DNS zone does not belong to the tunnel account")
	}
	var org struct {
		Deny   *bool    `json:"deny_unmatched_requests"`
		Exempt []string `json:"deny_unmatched_requests_exempted_zone_names"`
	}
	if _, err = c.request(ctx, "GET", c.access()+"/organizations", nil, &org); err != nil {
		return Snapshot{}, fmt.Errorf("read Access settings: %w", err)
	}
	s := Snapshot{Version: *cfg.Version, AccountID: c.account, TunnelID: c.tunnel, ZoneID: c.zone, ZoneName: zone.Name,
		Config: cfg.Config, Routes: []Route{}, Warnings: []string{}, OwnedApps: map[string]bool{}, OwnedRecords: map[string]bool{},
		DenyUnmatched: org.Deny == nil || (*org.Deny && !slices.Contains(org.Exempt, zone.Name))}
	if s.Policies, err = list[policyState](ctx, c, c.access()+"/policies"); err != nil {
		return Snapshot{}, fmt.Errorf("list Access policies: %w", err)
	}
	if s.Apps, err = list[application](ctx, c, c.access()+"/apps"); err != nil {
		return Snapshot{}, fmt.Errorf("list Access applications: %w", err)
	}
	if s.Records, err = list[record](ctx, c, c.dns()); err != nil {
		return Snapshot{}, fmt.Errorf("list DNS records: %w", err)
	}
	for _, a := range s.Apps {
		if !validID.MatchString(a.ID) {
			return Snapshot{}, errResponse
		}
		if a.Name != "" && a.Name == c.marker("access", canonical(a.Domain)) {
			s.OwnedApps[a.ID] = true
		}
	}
	for _, d := range s.Records {
		if !validID.MatchString(d.ID) || d.Name == "" {
			return Snapshot{}, errResponse
		}
		if d.Comment != "" && d.Comment == c.marker("dns", canonical(d.Name)) {
			s.OwnedRecords[d.ID] = true
		}
	}
	s.inspect()
	return s, nil
}

func canonical(name string) string { return strings.ToLower(strings.TrimSuffix(name, ".")) }
func overlaps(name, host string) bool {
	name, _, _ = strings.Cut(name, "/")
	name, _, _ = strings.Cut(name, ":")
	match, _ := path.Match(canonical(name), host)
	return match
}

func (s Snapshot) recordFor(host string) (*record, error) {
	var found *record
	for _, d := range s.Records {
		if !overlaps(d.Name, host) {
			continue
		}
		if found != nil || canonical(d.Name) != host || d.Type != "CNAME" || !d.Proxied || canonical(d.Content) != s.TunnelID+".cfargotunnel.com" {
			return nil, errors.New("conflicting DNS or wildcard record")
		}
		found = &d
	}
	return found, nil
}

// Reject path, wildcard and multi-host applications even when a policy ID
// happens to match. A path override can make part of the origin public.
func (s Snapshot) appFor(host string) (*application, error) {
	var found *application
	for _, a := range s.Apps {
		names := slices.Clone(a.Domains)
		if a.Domain != "" {
			names = append(names, a.Domain)
		}
		exclusive := true
		for _, d := range a.Destinations {
			if d.Type == "public" || d.URI != "" {
				names = append(names, d.URI)
			}
			if d.Type != "public" || len(d.Overrides) > 0 {
				exclusive = false
			}
		}
		matches := false
		for _, name := range names {
			if overlaps(name, host) {
				matches = true
			}
			if canonical(name) != host {
				exclusive = false
			}
		}
		if !matches {
			continue
		}
		if found != nil || !exclusive || a.PreflightBypass || a.Type != "self_hosted" || len(a.Policies) != 1 {
			return nil, errors.New("overlapping or unsupported Access application")
		}
		found = &a
	}
	return found, nil
}

func (s Snapshot) policy(id string) policyState {
	for _, p := range s.Policies {
		if p.ID == id {
			return p
		}
	}
	return policyState{}
}
func (s Snapshot) exposure(host string) (string, string, error) {
	a, err := s.appFor(host)
	if err != nil {
		return "", "", err
	}
	if a == nil {
		if s.DenyUnmatched {
			return "", "", errors.New("account requires Access or an existing Bypass policy")
		}
		return "public", "", nil
	}
	p := s.policy(a.Policies[0].ID)
	if p.access() == "" || (a.Policies[0].Decision != "" && p.Decision != a.Policies[0].Decision) {
		return "", "", errors.New("Access policy unavailable or unsupported")
	}
	return p.access(), p.ID, nil
}

var label = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

func (s Snapshot) validRoute(r Route) bool {
	if len(r.Hostname) > 253 || (r.Hostname != s.ZoneName && !strings.HasSuffix(r.Hostname, "."+s.ZoneName)) {
		return false
	}
	for _, part := range strings.Split(r.Hostname, ".") {
		if !label.MatchString(part) {
			return false
		}
	}
	u, err := url.Parse(r.Target)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil ||
		u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(r.Target, "#") {
		return false
	}
	port, err := strconv.Atoi(u.Port())
	return err == nil && port > 0 && port <= 65535
}

type ingress struct{ Hostname, Service, Path string }

func (s *Snapshot) inspect() {
	var cfg struct{ Ingress []ingress }
	if json.Unmarshal(s.Config, &cfg) != nil || (string(s.Config) == "null" && s.Version != 0) {
		s.Warnings = append(s.Warnings, "Unreadable tunnel configuration")
		return
	}
	seen := map[string]bool{}
	for i, rule := range cfg.Ingress {
		if i == len(cfg.Ingress)-1 {
			if rule.Hostname != "" || rule.Path != "" || !strings.HasPrefix(rule.Service, "http_status:") {
				s.Warnings = append(s.Warnings, "Expected a final HTTP status catch-all")
			}
			break
		}
		host := canonical(rule.Hostname)
		r := Route{Hostname: host, Target: rule.Service}
		if !s.validRoute(r) || rule.Path != "" || seen[host] {
			s.Warnings = append(s.Warnings, fmt.Sprintf("Rule %d has an unsupported hostname, path or target, or duplicates a hostname", i+1))
			continue
		}
		seen[host] = true
		if d, err := s.recordFor(host); err != nil || d == nil {
			s.Warnings = append(s.Warnings, host+": expected one proxied CNAME to this tunnel without wildcard conflicts")
		}
		var err error
		r.Access, r.PolicyID, err = s.exposure(host)
		if err != nil {
			s.Warnings = append(s.Warnings, host+": "+err.Error())
		}
		s.Routes = append(s.Routes, r)
	}
}
