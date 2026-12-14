package cloudflare

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
)

var errStale = errors.New("Cloudflare state changed, review again before applying")

func byHost(routes []Route) map[string]Route {
	indexed := make(map[string]Route, len(routes))
	for _, r := range routes {
		indexed[r.Hostname] = r
	}
	return indexed
}

// Validate compares the last locally managed routes to the actual ingress
// rules. An existing nonempty tunnel cannot be claimed by adding it as new.
func (s Snapshot) Validate(before, desired []Route) error {
	s = s.indexed()
	if len(s.Warnings) > 0 {
		return errors.New(s.Warnings[0])
	}
	prior := byHost(before)
	if len(prior) != len(before) || !maps.Equal(prior, byHost(s.Routes)) {
		return errors.New("tunnel routes differ from the managed state, import and review the tunnel first")
	}
	if len(byHost(desired)) != len(desired) {
		return errors.New("duplicate Cloudflare hostname")
	}
	for _, r := range desired {
		if !s.validRoute(r) {
			return errors.New("expected an exact hostname in this zone and an HTTP(S) origin with port")
		}
		if err := s.validateRoute(prior[r.Hostname], r); err != nil {
			return fmt.Errorf("%s: %w", r.Hostname, err)
		}
	}
	return nil
}

func (s Snapshot) validateRoute(old, r Route) error {
	d, err := s.recordFor(r.Hostname)
	if err != nil {
		return err
	}
	if d != nil && old.Hostname == "" {
		return errors.New("DNS record already exists outside this route")
	}
	app, err := s.appFor(r.Hostname)
	if err != nil {
		return err
	}
	if r.Access != "protected" && r.Access != "public" {
		return errors.New("select protection or explicit public access")
	}
	if r.PolicyID == "" {
		if r.Access != "public" {
			return errors.New("select an existing Access policy")
		}
		if s.DenyUnmatched || app != nil {
			return errors.New("select an existing Bypass policy to make this hostname public")
		}
	} else if s.policy(r.PolicyID).access() != r.Access {
		return errors.New("selected policy is missing or has the wrong decision")
	}
	if app != nil && app.Policies[0].ID != r.PolicyID && !s.OwnedApps[app.ID] {
		return errors.New("an externally controlled Access application covers this hostname")
	}
	if old.Access == "protected" && r.Access == "public" && old.Target != r.Target {
		return errors.New("review the target change separately before making this hostname public")
	}
	return nil
}

// Rewrite only the service value on existing rules. Leave unknown fields,
// originRequest, rule order and the final catch-all exactly as imported.
func (s Snapshot) plannedConfig(desired []Route) (json.RawMessage, error) {
	type object map[string]json.RawMessage
	var cfg object
	if json.Unmarshal(s.Config, &cfg) != nil {
		return nil, errResponse
	}
	if cfg == nil {
		cfg = object{}
	}
	var rules []object
	if data, ok := cfg["ingress"]; ok && json.Unmarshal(data, &rules) != nil {
		return nil, errResponse
	}
	if len(rules) == 0 && len(desired) == 0 {
		return s.Config, nil
	}
	catchAll := object{"service": json.RawMessage(`"http_status:404"`)}
	if len(rules) > 0 {
		catchAll = rules[len(rules)-1]
		rules = rules[:len(rules)-1]
	}
	if len(rules) != len(s.Routes) {
		return nil, errStale
	}
	wanted := byHost(desired)
	var out []object
	for i, r := range s.Routes {
		next, keep := wanted[r.Hostname]
		if !keep {
			continue
		}
		rules[i]["service"], _ = json.Marshal(next.Target)
		out = append(out, rules[i])
		delete(wanted, r.Hostname)
	}
	for _, r := range desired {
		if _, ok := wanted[r.Hostname]; !ok {
			continue
		}
		host, _ := json.Marshal(r.Hostname)
		target, _ := json.Marshal(r.Target)
		out = append(out, object{"hostname": host, "service": target})
	}
	cfg["ingress"], _ = json.Marshal(append(out, catchAll))
	return json.Marshal(cfg)
}

// A retry may observe exactly the state produced by this operation, including
// a partially completed set of DNS records. Any other drift needs a review.
func (s Snapshot) checkLive(live Snapshot, desired []Route, planned json.RawMessage) error {
	s, live = s.indexed(), live.indexed()
	if s.AccountID != live.AccountID || s.TunnelID != live.TunnelID || s.ZoneID != live.ZoneID ||
		s.ZoneName != live.ZoneName || s.DenyUnmatched != live.DenyUnmatched {
		return errStale
	}
	unchanged := s.Version == live.Version && same(s.Config, live.Config)
	written := live.Version > s.Version && !same(s.Config, planned) && same(live.Config, planned)
	if !unchanged && !written {
		return errStale
	}
	wanted := byHost(desired)
	hosts := byHost(s.Routes)
	maps.Copy(hosts, wanted)
	for host, r := range hosts {
		_, keep := wanted[host]
		if r.PolicyID != "" && !same(s.policy(r.PolicyID), live.policy(r.PolicyID)) {
			return errStale
		}
		original, _ := s.appFor(host)
		current, err := live.appFor(host)
		if err != nil {
			return err
		}
		if !same(original, current) && !(keep && current != nil && live.OwnedApps[current.ID] &&
			current.Policies[0].ID == r.PolicyID && (original == nil || original.ID == current.ID && s.OwnedApps[original.ID] && same(original.appSettings, current.appSettings))) {
			return errStale
		}
		previous, _ := s.recordFor(host)
		now, err := live.recordFor(host)
		if err != nil {
			return err
		}
		if same(previous, now) {
			continue
		}
		created := keep && previous == nil && now != nil && live.OwnedRecords[now.ID]
		deleted := !keep && previous != nil && s.OwnedRecords[previous.ID] && now == nil
		if !written || (!created && !deleted) {
			return errStale
		}
	}
	return nil
}

func (s Snapshot) verifiesAccess(r Route) bool {
	access, id, err := s.exposure(r.Hostname)
	return err == nil && access == r.Access && id == r.PolicyID
}

func (c *Client) ensureAccess(ctx context.Context, reviewed, live Snapshot, desired []Route, planned json.RawMessage) (Snapshot, error) {
	changed := false
	live = live.indexed()
	records := live.index.records
	for _, r := range desired {
		if live.verifiesAccess(r) {
			continue
		}
		if r.PolicyID == "" {
			return live, errStale
		}
		method, endpoint := "POST", c.access()+"/apps"
		app, err := live.appFor(r.Hostname)
		if err != nil {
			return live, err
		}
		if app != nil {
			if !live.OwnedApps[app.ID] {
				return live, errStale
			}
			method, endpoint = "PUT", endpoint+"/"+app.ID
		}
		body := struct {
			appSettings
			Type     string           `json:"type"`
			Domain   string           `json:"domain"`
			Name     string           `json:"name"`
			Policies []map[string]any `json:"policies"`
		}{Type: "self_hosted", Domain: r.Hostname, Name: c.marker("access", r.Hostname), Policies: []map[string]any{{"id": r.PolicyID, "precedence": 1}}}
		if app != nil {
			body.appSettings = app.appSettings
		}
		_, writeErr := c.request(ctx, method, endpoint, body, nil)
		changed = true
		err = c.refreshAccess(ctx, &live)
		if err != nil {
			return live, err
		}
		// Only the fresh Access collections changed. Keep the immutable DNS index.
		live = live.indexWithRecords(records)
		if err = reviewed.checkLive(live, desired, planned); err != nil {
			return live, err
		}
		if !live.verifiesAccess(r) {
			if writeErr != nil {
				return live, fmt.Errorf("%s Access: %w", r.Hostname, writeErr)
			}
			return live, fmt.Errorf("%s: Access verification failed, publishing paused", r.Hostname)
		}
	}
	if changed {
		// Recheck the full tunnel, organization and DNS once before routing.
		fresh, err := c.Snapshot(ctx)
		if err != nil {
			return live, err
		}
		live = fresh.indexed()
		if err := reviewed.checkLive(live, desired, planned); err != nil {
			return live, err
		}
	}
	return live, nil
}

// Cloudflare replaces the entire configuration with a PUT. The API has no
// compare-and-swap guard, so an external edit between this GET and PUT can
// still race. Serialize applies per tunnel in the manager.
func (c *Client) ensureConfig(ctx context.Context, live Snapshot, planned json.RawMessage) error {
	now, err := c.readConfig(ctx)
	if err != nil {
		return err
	}
	if *now.Version != live.Version || !same(now.Config, live.Config) {
		return errStale
	}
	if same(now.Config, planned) {
		return nil
	}
	_, writeErr := c.request(ctx, "PUT", c.config(), map[string]any{"config": planned}, nil)
	saved, err := c.readConfig(ctx)
	if err != nil {
		return err
	}
	if *saved.Version <= live.Version || !same(saved.Config, planned) {
		if writeErr != nil {
			return fmt.Errorf("update tunnel: %w", writeErr)
		}
		return errors.New("tunnel configuration verification failed, DNS changes paused")
	}
	return nil
}

// Apply requires a server-held reviewed snapshot and a managed tunnel.
// Shared prerequisite failures stop the group. Independent DNS outcomes
// are keyed by hostname, including removed routes. Access is never removed.
func (c *Client) Apply(ctx context.Context, reviewed Snapshot, before, desired []Route, confirmPublic bool) (map[string]error, error) {
	reviewed = reviewed.indexed()
	if err := reviewed.Validate(before, desired); err != nil {
		return nil, err
	}
	if len(c.ownerKey) < 16 {
		return nil, errors.New("Cloudflare resource ownership key required")
	}
	prior := byHost(before)
	for _, r := range desired {
		if r.Access == "public" && prior[r.Hostname] != r && !confirmPublic {
			return nil, fmt.Errorf("%s: Admin confirmation required for public access", r.Hostname)
		}
	}
	planned, err := reviewed.plannedConfig(desired)
	if err != nil {
		return nil, err
	}
	live, err := c.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	if err = reviewed.checkLive(live, desired, planned); err != nil {
		return nil, err
	}
	live, err = c.ensureAccess(ctx, reviewed, live.indexed(), desired, planned)
	if err != nil {
		return nil, err
	}
	for _, r := range desired {
		if !live.verifiesAccess(r) {
			return nil, errStale
		}
	}
	if err = c.ensureConfig(ctx, live, planned); err != nil {
		return nil, err
	}
	live, err = c.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	live = live.indexed()
	if err = reviewed.checkLive(live, desired, planned); err != nil {
		return nil, err
	}
	if !same(live.Config, planned) {
		return nil, errStale
	}

	results := map[string]error{}
	wanted := byHost(desired)
	for _, r := range desired {
		results[r.Hostname] = nil
		if !live.verifiesAccess(r) {
			return nil, errStale
		}
		if d, _ := live.recordFor(r.Hostname); d != nil {
			continue
		}
		body := map[string]any{"type": "CNAME", "name": r.Hostname, "content": c.tunnel + ".cfargotunnel.com",
			"proxied": true, "ttl": 1, "comment": c.marker("dns", r.Hostname)}
		_, results[r.Hostname] = c.request(ctx, "POST", c.dns(), body, nil)
	}
	for _, r := range before {
		if _, keep := wanted[r.Hostname]; keep {
			continue
		}
		results[r.Hostname] = nil
		d, _ := live.recordFor(r.Hostname)
		if d != nil && live.OwnedRecords[d.ID] && reviewed.OwnedRecords[d.ID] {
			_, results[r.Hostname] = c.request(ctx, "DELETE", c.dns()+"/"+d.ID, nil, nil)
		}
	}
	// Read back even after a timeout. Do not replay an uncertain creation.
	final, err := c.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	final = final.indexed()
	if err = reviewed.checkLive(final, desired, planned); err != nil {
		return nil, err
	}
	if !same(final.Config, planned) {
		return nil, errStale
	}
	for host, writeErr := range results {
		d, _ := final.recordFor(host)
		r, keep := wanted[host]
		if keep && !final.verifiesAccess(r) {
			return nil, errStale
		}
		if keep && d != nil || !keep && (d == nil || !reviewed.OwnedRecords[d.ID]) {
			results[host] = nil
		} else if writeErr == nil {
			results[host] = errors.New("DNS verification failed, retry after checking Cloudflare")
		}
	}
	return results, nil
}
