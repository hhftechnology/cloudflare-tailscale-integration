package manager

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/hhftechnology/cloudflare-tailscale-integration/internal/auth"
	cf "github.com/hhftechnology/cloudflare-tailscale-integration/internal/cloudflare"
)

type tunnelProvider interface {
	Policies(context.Context) ([]cf.Policy, error)
	Snapshot(context.Context) (cf.Snapshot, error)
	Apply(context.Context, cf.Snapshot, []cf.Route, []cf.Route, bool) (map[string]error, error)
}

func (s *Server) client(x Connector) tunnelProvider {
	if s.provider != nil {
		return s.provider(x)
	}
	return cf.New(x.AccountID, x.TunnelID, x.ZoneID, x.APIToken).WithOwnerKey(s.key)
}
func (c Config) remote(id string) []cf.Route {
	var a []cf.Route
	for _, r := range c.bindings(id) {
		a = append(a, cf.Route{Hostname: r.Hostname, Target: c.service(r.ServiceID).Target, Access: r.Access, PolicyID: r.PolicyID})
	}
	return a
}
func (s *Server) tunnelAction(r *http.Request, st *system, u *auth.User, x Connector, action string) (any, error) {
	client := s.client(x)
	if action == "policies" {
		policies, e := client.Policies(r.Context())
		if e != nil {
			return nil, invalid(e.Error())
		}
		return reply{"policies": append([]cf.Policy{}, policies...)}, nil
	}
	if x.Mode != "external" || st.Draft != nil {
		return nil, conflict("Import an external tunnel with no open draft")
	}
	snap, e := client.Snapshot(r.Context())
	if e != nil {
		return nil, conflict(e.Error())
	}
	if action == "import" {
		backupID := ""
		if len(snap.Warnings) == 0 {
			backupID = uid()
			if e = s.put("import:"+backupID, snap); e != nil {
				return nil, e
			}
			var check cf.Snapshot
			if e = s.get("import:"+backupID, &check); e != nil || !snap.Equal(check) {
				return nil, conflict("Cannot verify backup")
			}
		}
		return reply{"backupId": backupID, "version": snap.Version, "warnings": append([]string{}, snap.Warnings...), "routes": append([]cf.Route{}, snap.Routes...)}, nil
	}
	var in struct {
		BackupID string `json:"backupId"`
	}
	if e := jsonBody(r, &in); e != nil {
		return nil, e
	}
	var backed cf.Snapshot
	if in.BackupID == "" || s.get("import:"+in.BackupID, &backed) != nil || !snap.Equal(backed) || len(snap.Warnings) > 0 {
		return nil, conflict("Cloudflare settings changed or backup unavailable. Preview again.")
	}
	draft := st.Current
	draft.Connectors = slices.Clone(draft.Connectors)
	for i := range draft.Connectors {
		if draft.Connectors[i].ID == x.ID {
			draft.Connectors[i].Mode = "managed"
		}
	}
	for _, route := range snap.Routes {
		svc := Service{ID: uid(), Name: route.Hostname, Target: route.Target}
		for _, existing := range draft.Services {
			if existing.Target == route.Target {
				svc = existing
				break
			}
		}
		if draft.service(svc.ID).ID == "" {
			draft.Services = append(draft.Services, svc)
		}
		draft.Routes = append(draft.Routes, Route{ID: uid(), ConnectorID: x.ID, ServiceID: svc.ID, Hostname: route.Hostname, Access: route.Access, PolicyID: route.PolicyID})
	}
	if err := validate(draft); err != nil {
		return nil, invalid(err.Error())
	}
	st.Adoption = map[string]cf.Snapshot{x.ID: snap}
	st.Notices = []string{"Adopt " + x.Name + " without changing its live routes. Encrypted backup " + in.BackupID}
	return s.draft(st, draft, u)
}

func describeChanges(prev, next Config) []string {
	changes := []string{}
	for _, s := range prev.Services {
		if next.service(s.ID).ID == "" {
			changes = append(changes, "Remove service "+s.Name)
		}
	}
	for _, s := range next.Services {
		old := prev.service(s.ID)
		if old.ID == "" {
			changes = append(changes, "Add "+s.Name+" at "+s.Target)
		} else if old != s {
			changes = append(changes, "Change "+old.Name+" ("+old.Target+") to "+s.Name+" ("+s.Target+")")
		}
	}
	for _, x := range prev.Connectors {
		if next.connector(x.ID).ID == "" {
			changes = append(changes, "Remove connector "+x.Name)
		}
	}
	for _, x := range next.Connectors {
		old := prev.connector(x.ID)
		if x == old {
			continue
		}
		verb := "Update "
		if old.ID == "" {
			verb = "Add "
		}
		detail := x.Hostname
		if x.Kind == "cloudflare" {
			detail = x.Mode + " tunnel " + x.TunnelID
		}
		state := "disabled"
		if x.Enabled {
			state = "enabled"
		}
		changes = append(changes, fmt.Sprintf("%s%s (%s, %s, %s)", verb, x.Name, x.Kind, detail, state))
		if old.Token != x.Token || old.APIToken != x.APIToken || old.AuthKey != x.AuthKey {
			changes = append(changes, "Set credentials for "+x.Name)
		}
		if x.Kind == "advanced" {
			changes = append(changes, fmt.Sprintf("SSH %t, exit node %t, accept DNS %t, accept routes %t, advertise %s", x.SSH, x.ExitNode, x.AcceptDNS, x.AcceptRoutes, x.AdvertiseRoutes))
		}
	}
	for _, r := range next.Routes {
		if !slices.Contains(prev.Routes, r) {
			changes = append(changes, "Configure "+next.service(r.ServiceID).Name+" through "+next.connector(r.ConnectorID).Name+" at "+routeLabel(next, r))
		}
	}
	for _, r := range prev.Routes {
		if !slices.Contains(next.Routes, r) {
			changes = append(changes, "Remove previous mapping for "+prev.service(r.ServiceID).Name+" on "+prev.connector(r.ConnectorID).Name)
		}
	}
	return changes
}
func routeLabel(c Config, r Route) string {
	if r.Hostname != "" {
		return r.Hostname + " (" + r.Access + ")"
	}
	return fmt.Sprintf("%s:%d", c.connector(r.ConnectorID).Hostname, r.Port)
}
func (s *Server) preview(ctx context.Context, st *system, u *auth.User) (any, error) {
	before := st.Current
	d := *st.Draft
	if pending := st.Last; pending != nil && len(st.History) > 0 && st.History[0].Status != "success" {
		for _, old := range pending.Previous.Connectors {
			if old.Kind == "advanced" && before.connector(old.ID).ID == "" && !pending.Done[old.ID] {
				return nil, conflict("Retry outstanding worker removal before applying another revision")
			}
		}
		for id := range pending.Review.Remote {
			if !pending.Done["remote:"+id] {
				return nil, conflict("Retry the incomplete Cloudflare operation before replacing this revision")
			}
		}
	}
	if err := validate(d); err != nil {
		return nil, invalid(err.Error())
	}
	if err := s.Runtime.enrollment(before, d); err != nil {
		return nil, invalid(err.Error())
	}
	rev := &review{uid(), before.Version, u.ID, time.Now(), []string{}, map[string]cf.Snapshot{}}
	warnings := append([]string{}, st.Notices...)
	for _, old := range before.Connectors {
		x := d.connector(old.ID)
		if old.Kind == "cloudflare" && old.Mode == "managed" && x.Mode != "managed" && len(before.bindings(old.ID)) > 0 {
			return nil, conflict("Remove managed routes in a separate reviewed change before removing or releasing this tunnel")
		}
		if old.ID == x.ID && !sameProvider(old, x) {
			return nil, conflict("Replace a connector using a new ID")
		}
		if x.ID == "" && old.Kind == "advanced" {
			warnings = append(warnings, "Remove the isolated worker for "+old.Name+". Save its identity backup before continuing.")
		}
	}
	for _, x := range d.Connectors {
		if x.Kind != "cloudflare" || x.Mode != "managed" {
			continue
		}
		old := before.connector(x.ID)
		prior, wanted := before.remote(x.ID), d.remote(x.ID)
		adopted, adopting := st.Adoption[x.ID]
		if old.Mode == "external" && !adopting {
			return nil, conflict("Use guided import to adopt an existing tunnel")
		}
		if adopting {
			prior = adopted.Routes
			if !slices.Equal(prior, wanted) {
				return nil, conflict("Apply the import alone. Edit its routes in a new draft.")
			}
		}
		if !x.Enabled && !slices.Equal(prior, wanted) {
			return nil, conflict("Enable the managed tunnel before changing live hostnames")
		}
		if old == x && slices.Equal(prior, wanted) {
			continue
		}
		for _, route := range wanted {
			if route.Access == "public" && route.PolicyID == "" && !slices.Contains(prior, route) {
				return nil, invalid("Select an existing Bypass policy for a new or changed public hostname")
			}
		}
		live, e := s.client(x).Snapshot(ctx)
		if e != nil {
			return nil, conflict(e.Error())
		}
		if adopting && !live.Equal(adopted) {
			return nil, conflict("Tunnel changed. Discard and import again.")
		}
		if e = live.Validate(prior, wanted); e != nil {
			return nil, conflict(e.Error())
		}
		if !slices.Equal(prior, wanted) || adopting {
			rev.Remote[x.ID] = live
		}
		for _, route := range wanted {
			if route.Access == "public" && (adopting || !slices.Contains(prior, route) || !old.Enabled && x.Enabled) {
				rev.Public = append(rev.Public, route.Hostname)
			}
		}
	}
	rev.At = time.Now()
	st.Review = rev
	return reply{"reviewId": rev.ID, "expiresAt": rev.At.Add(10 * time.Minute), "changes": describeChanges(before, d), "warnings": warnings, "publicHosts": rev.Public}, s.save(st)
}

type applyInput struct {
	ReviewID      string `json:"reviewId"`
	ConfirmPublic bool   `json:"confirmPublic"`
}

func (s *Server) apply(r *http.Request, st *system, u *auth.User) (any, error) {
	var in applyInput
	if err := jsonBody(r, &in); err != nil {
		return nil, err
	}
	rev := st.Review
	if rev == nil || rev.ID != in.ReviewID || rev.Actor != u.ID || rev.Version != st.Current.Version || time.Since(rev.At) > 10*time.Minute {
		return nil, conflict("Review changed or expired")
	}
	if len(rev.Public) > 0 && (!in.ConfirmPublic || u.Role != "admin") {
		return nil, denied
	}
	for id, backup := range st.Adoption {
		live, e := s.client(st.Draft.connector(id)).Snapshot(r.Context())
		if e != nil || !live.Equal(backup) {
			return nil, conflict("Cloudflare changed after review. Import again.")
		}
	}
	st.Last = &job{st.Draft.ID, st.Current, *rev, in.ConfirmPublic, map[string]bool{}}
	for id := range st.Adoption {
		st.Last.Done["remote:"+id] = true
	}
	st.Current = *st.Draft
	st.Current.Version++
	st.Current.ID = ""
	st.Review = nil
	st.Adoption = nil
	st.Draft = nil
	st.LegacyDraft = false
	st.Notices = nil
	st.Owner = ""
	st.History = append([]Operation{{ID: uid(), CreatedAt: time.Now().UTC(), Results: []result{}}}, st.History...)
	st.History = st.History[:min(len(st.History), 25)]
	return s.queue(st)
}
func (s *Server) queue(st *system) (any, error) {
	op := &st.History[0]
	op.Status = "running"
	if err := s.save(st); err != nil {
		return nil, err
	}
	// Use a distinct copy for the response. Workers persist progress between calls,
	// never within a transaction spanning an external request.
	response := *op
	response.Results = slices.Clone(op.Results)
	s.background.Add(1)
	go func() {
		defer s.background.Done()
		s.edit.Lock()
		defer s.edit.Unlock()
		s.execute(st)
	}()
	return response, nil
}

func (s *Server) execute(st *system) {
	op, j, c := &st.History[0], st.Last, st.Current
	ctx, cancel := context.WithTimeout(s.ctx, 10*time.Minute)
	defer cancel()
	record := func(id, name string, err error) {
		r := result{ID: id, Name: name, Status: "success"}
		if err != nil {
			r.Status = "failed"
			r.Error = err.Error()
		}
		for i := range op.Results {
			if op.Results[i].ID == id {
				op.Results[i] = r
				return
			}
		}
		op.Results = append(op.Results, r)
	}
	for _, old := range j.Previous.Connectors {
		if c.connector(old.ID).ID != "" || j.Done[old.ID] {
			continue
		}
		old.Enabled = false
		e := s.Runtime.Set(ctx, old, c, false)
		record(old.ID, old.Name, e)
		j.Done[old.ID] = e == nil
		if s.save(st) != nil {
			return
		}
	}
	for _, x := range c.Connectors {
		if ctx.Err() != nil {
			break
		}
		var localErr error
		if !j.Done[x.ID] {
			if st.Paused[x.ID] && j.Previous.connector(x.ID).Enabled == x.Enabled {
				x.Enabled = false
			} else {
				delete(st.Paused, x.ID)
			}
			localErr = s.Runtime.Set(ctx, x, c, false)
			record(x.ID, x.Name, localErr)
			j.Done[x.ID] = localErr == nil
		}
		var remoteErr error
		var outcomes map[string]error
		if snap, exists := j.Review.Remote[x.ID]; exists && !j.Done["remote:"+x.ID] && localErr == nil {
			if !x.Enabled || s.Runtime.Status(x.ID) != "active" {
				remoteErr = errors.New("Start the reviewed tunnel before publishing route changes")
			} else {
				outcomes, remoteErr = s.client(x).Apply(ctx, snap, j.Previous.remote(x.ID), c.remote(x.ID), j.Confirmed)
				for host, e := range outcomes {
					if e != nil {
						record("dns:"+host, "DNS · "+host, e)
					} else if slices.ContainsFunc(op.Results, func(r result) bool { return r.ID == "dns:"+host }) {
						record("dns:"+host, "DNS · "+host, nil)
					}
				}
				if remoteErr == nil {
					for _, v := range outcomes {
						if v != nil {
							remoteErr = errors.New("DNS changes incomplete")
							break
						}
					}
				}
			}
			record("remote:"+x.ID, x.Name+" · Cloudflare", remoteErr)
			j.Done["remote:"+x.ID] = remoteErr == nil
		}
		for _, rt := range c.bindings(x.ID) {
			if j.Done[rt.ID] {
				continue
			}
			e := localErr
			if e == nil {
				e = remoteErr
				if v, ok := outcomes[rt.Hostname]; ok && remoteErr != nil && remoteErr.Error() == "DNS changes incomplete" {
					e = v
				}
			}
			name := c.service(rt.ServiceID).Name + " · " + x.Name
			if rt.Hostname != "" {
				name += " · " + rt.Hostname
			} else {
				name += fmt.Sprintf(":%d", rt.Port)
			}
			record(rt.ID, name, e)
			if e != nil {
				s.Runtime.record(x.ID, "route_apply_failed", "error", "Route could not be applied. See Operations for the result.", rt.ID)
			}
			j.Done[rt.ID] = e == nil
		}
		if s.save(st) != nil {
			return
		}
	}
	if len(op.Results) == 0 {
		record("configuration", "Saved settings", nil)
	}
	op.Status = "success"
	for _, r := range op.Results {
		if r.Status == "failed" {
			op.Status = "failed"
			break
		}
	}
	if op.Status == "failed" && slices.ContainsFunc(op.Results, func(v result) bool { return v.Status == "success" }) {
		op.Status = "partial"
	}
	if ctx.Err() != nil {
		op.Status = "interrupted"
	}
	if op.Status == "success" {
		j.Previous = empty()
		j.Review.Remote = nil
	}
	if err := s.save(st); err != nil {
		fmt.Println("Cannot persist final operation status. Check storage before restarting.")
	}
}
