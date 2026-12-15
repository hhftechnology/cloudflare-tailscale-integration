package manager

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hhftechnology/cloudflare-tailscale-integration/internal/auth"
	cf "github.com/hhftechnology/cloudflare-tailscale-integration/internal/cloudflare"
)

type plannedTunnel struct {
	snap               cf.Snapshot
	snapErr, policyErr error
	outcomes           map[string]error
	applyErr           error
	calls              int
}

func (p *plannedTunnel) Policies(context.Context) ([]cf.Policy, error) { return nil, p.policyErr }
func (p *plannedTunnel) Snapshot(context.Context) (cf.Snapshot, error) { return p.snap, p.snapErr }
func (p *plannedTunnel) Apply(context.Context, cf.Snapshot, []cf.Route, []cf.Route, bool) (map[string]error, error) {
	p.calls++
	return p.outcomes, p.applyErr
}

func openPlanTest(t *testing.T) *Server {
	t.Helper()
	t.Setenv("CTI_SETUP_TOKEN", strings.Repeat("z", 36))
	s, err := Open(t.TempDir(), make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func TestReviewedTunnelAdoption(t *testing.T) {
	s := openPlanTest(t)
	if _, isConcrete := s.client(Connector{}).(*cf.Client); !isConcrete {
		t.Fatal("production provider was replaced")
	}
	cfg := Config{
		Version: 1, Services: []Service{{"existing", "Photos", "http://photos:80"}},
		Connectors: []Connector{{ID: "tunnel", Name: "Example", Kind: "cloudflare", Mode: "external", AccountID: "acct", TunnelID: "tunnel", ZoneID: "zone", APIToken: "test-only"}},
		Routes:     []Route{},
	}
	p := &plannedTunnel{snap: cf.Snapshot{
		Version: 2, ZoneName: "example.com",
		Routes: []cf.Route{
			{Hostname: "photos.example.com", Target: "http://photos:80", Access: "public"},
			{Hostname: "notes.example.com", Target: "http://notes:80", Access: "public"},
		},
	}}
	s.provider = func(x Connector) tunnelProvider {
		if x.ID != "tunnel" {
			t.Fatalf("wrong connector: %s", x.ID)
		}
		return p
	}
	u := &auth.User{ID: "operator", Role: "admin"}
	st := system{Current: cfg}
	call := func(action, data string) (any, error) {
		return s.tunnelAction(httptest.NewRequest(http.MethodPost, "/", strings.NewReader(data)), &st, u, cfg.Connectors[0], action)
	}
	expect := func(action, data, want string) {
		t.Helper()
		if _, err := call(action, data); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: want %s, got %v", action, want, err)
		}
	}
	if got, err := call("policies", ""); err != nil || got.(reply)["policies"] == nil {
		t.Fatalf("expected an empty policy list: %v, %v", got, err)
	}
	p.policyErr = errors.New("policy list unavailable")
	expect("policies", "", "policy list unavailable")
	p.snapErr = errors.New("tunnel read unavailable")
	expect("import", "", "tunnel read unavailable")
	p.snapErr = nil

	p.snap.Warnings = []string{"review outstanding ingress"}
	got, err := call("import", "")
	if err != nil || got.(reply)["backupId"] != "" {
		t.Fatalf("unsupported ingress must not be adoptable: %v, %v", got, err)
	}
	p.snap.Warnings = nil
	got, err = call("import", "")
	if err != nil {
		t.Fatal(err)
	}
	backupID, ok := got.(reply)["backupId"].(string)
	if !ok || backupID == "" {
		t.Fatal("import did not stage a verified backup")
	}
	expect("adopt", "{", "Invalid request body")
	expect("adopt", `{"backupId":"missing"}`, "settings changed or backup unavailable")
	payload := `{"backupId":"` + backupID + `"}`
	p.snap.Version++
	expect("adopt", payload, "settings changed or backup unavailable")
	p.snap.Version--
	if _, err := call("adopt", payload); err != nil {
		t.Fatal(err)
	}
	if len(st.Draft.Services) != 2 || len(st.Draft.Routes) != 2 || st.Adoption["tunnel"].Version != 2 || st.Current.connector("tunnel").Mode != "external" || st.Draft.connector("tunnel").Mode != "managed" {
		t.Fatalf("adoption changed live configuration or duplicated a service: %+v", st.Draft)
	}
	expect("import", "", "no open draft")
	p.snap.Version++
	if _, err := s.preview(t.Context(), &st, u); err == nil || !strings.Contains(err.Error(), "Tunnel changed") {
		t.Fatalf("stale import preview: %v", err)
	}
	p.snap.Version--
	if _, err := s.preview(t.Context(), &st, u); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(st.Review.Public, []string{"photos.example.com", "notes.example.com"}) {
		t.Fatalf("review missed public routes: %v", st.Review.Public)
	}
	request := func(confirmed bool) *http.Request {
		flag := "false"
		if confirmed {
			flag = "true"
		}
		return httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"reviewId":"`+st.Review.ID+`","confirmPublic":`+flag+`}`))
	}
	if _, err := s.apply(request(false), &st, u); !errors.Is(err, denied) {
		t.Fatalf("missing public confirmation was not rejected: %v", err)
	}
	p.snap.Version++
	if _, err := s.apply(request(true), &st, u); err == nil || !strings.Contains(err.Error(), "changed after review") {
		t.Fatalf("apply did not revalidate adoption: %v", err)
	}
	p.snap.Version--
	if _, err := s.apply(request(true), &st, u); err != nil {
		t.Fatal(err)
	}
	s.background.Wait()
	if p.calls != 0 || !st.Last.Done["remote:tunnel"] || st.History[0].Status != "success" || st.Current.Version != 2 {
		t.Fatal("adoption did not commit locally without rewriting provider settings")
	}
}

func TestExecuteReportsIndividualDNSOutcomesAndConverges(t *testing.T) {
	s := openPlanTest(t)
	x := Connector{ID: "tunnel", Kind: "cloudflare", Enabled: true}
	c := Config{Connectors: []Connector{x},
		Services: []Service{{"svc", "Photos", "http://photos:80"}},
		Routes: []Route{
			{ID: "unchanged", ServiceID: "svc", ConnectorID: x.ID, Hostname: "unchanged.example.com"},
			{ID: "pending", ServiceID: "svc", ConnectorID: x.ID, Hostname: "pending.example.com"},
		},
	}
	p := &plannedTunnel{outcomes: map[string]error{"unchanged.example.com": nil, "pending.example.com": errors.New("DNS service unavailable")}}
	s.provider = func(Connector) tunnelProvider { return p }
	st := system{Current: c, Last: &job{
		Done:   map[string]bool{x.ID: true},
		Review: review{Remote: map[string]cf.Snapshot{x.ID: {Version: 1}}},
	}, History: []Operation{{CreatedAt: time.Now()}}}
	s.execute(&st)
	if p.calls != 0 || st.History[0].Status != "failed" {
		t.Fatal("inactive connector reached the provider")
	}
	s.Runtime.transition(x.ID, "active")
	s.execute(&st)
	if p.calls != 1 || st.History[0].Status != "partial" || !st.Last.Done["unchanged"] || st.Last.Done["pending"] {
		t.Fatalf("independent DNS outcomes were not reflected: %+v", st.History[0])
	}
	diag := s.Runtime.Diagnostics(x.ID)
	if diag.LastError == nil || diag.LastError.RouteID != "pending" {
		t.Fatal("operation failure missing from route history")
	}
	p.outcomes["pending.example.com"] = nil
	s.execute(&st)
	if p.calls != 2 || st.History[0].Status != "success" || !st.Last.Done["pending"] {
		t.Fatalf("retry did not converge: %+v", st.History[0])
	}
}

func TestConnectorOperationsAndStateStayConsistent(t *testing.T) {
	s := openPlanTest(t)
	w := &stubWorker{}
	s.Runtime.worker = w
	x := Connector{ID: "worker", Kind: "advanced", Name: "Worker", Hostname: "worker", Enabled: true}
	c := empty()
	c.Version = 1
	c.Connectors = []Connector{x}
	c.Services = []Service{{"photos", "Photos", "http://photos:80"}}
	c.Routes = []Route{{ID: "route", ServiceID: "photos", ConnectorID: x.ID, Port: 80}}
	st := system{Current: c, History: []Operation{{Status: "partial", Results: []result{{ID: "route", Status: "failed", Error: "worker not ready"}}}}}
	if err := s.save(&st); err != nil {
		t.Fatal(err)
	}
	admin := &auth.User{ID: "admin", Role: "admin"}
	viewer := &auth.User{ID: "viewer", Role: "viewer"}
	call := func(u *auth.User, id, action, body string) (any, error) {
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		r.SetPathValue("id", id)
		return s.dispatch(r, u, action)
	}
	if _, err := call(viewer, "", "updates", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := call(viewer, "", "checkUpdates", ""); !errors.Is(err, denied) {
		t.Fatalf("viewer update write: %v", err)
	}
	got, err := call(viewer, "", "state", "")
	if err != nil {
		t.Fatal(err)
	}
	routes, ok := got.(reply)["routes"].([]Route)
	if !ok || len(routes) != 1 || routes[0].Status != "failed" || routes[0].Error != "worker not ready" {
		t.Fatalf("operation result not reflected in route state: %#v", routes)
	}
	if got, err := call(viewer, x.ID, "logs", ""); got == nil || err != nil {
		t.Fatalf("worker diagnostics unavailable: %v", err)
	}
	if _, err := call(viewer, "missing", "logs", ""); !errors.Is(err, missing) {
		t.Fatalf("missing connector logs: %v", err)
	}
	if _, err := call(admin, x.ID, "import", ""); !errors.Is(err, missing) {
		t.Fatalf("wrong connector provider: %v", err)
	}
	for _, action := range []string{"start", "restart", "stop"} {
		if _, err := call(admin, x.ID, action, ""); err != nil {
			t.Fatalf("%s: %v", action, err)
		}
	}
	if !slices.Equal(w.actions, []string{"start:worker", "start:worker", "stop:worker"}) {
		t.Fatalf("incorrect worker actions: %v", w.actions)
	}
	w.fail = true
	if _, err := call(admin, x.ID, "start", ""); err == nil || !strings.Contains(err.Error(), "offline") {
		t.Fatalf("start failure not returned: %v", err)
	}
	if err := s.get("state", &st); err != nil || !st.Paused[x.ID] {
		t.Fatalf("failed start cleared saved pause: %v", err)
	}
}

func TestPreviewRejectsIncompleteOrUnreviewedTunnelChanges(t *testing.T) {
	s := openPlanTest(t)
	user := &auth.User{ID: "admin", Role: "admin"}
	fixture := func() Config {
		c := empty()
		c.Version = 1
		c.Connectors = []Connector{{
			ID: "tunnel", Kind: "cloudflare", Name: "Tunnel", Mode: "managed", APIToken: "test-only",
			TunnelID: "tunnel", AccountID: "acct", ZoneID: "zone",
		}}
		c.Services = []Service{{"photos", "Photos", "http://photos:80"}}
		return c
	}
	type previewCase struct {
		name string
		edit func(*system)
		want string
	}
	addRoute := func(c *Config) {
		c.Routes = append(c.Routes, Route{
			ID: "new", ConnectorID: "tunnel", ServiceID: "photos", Hostname: "photos.example.com", Access: "public",
		})
	}
	tests := []previewCase{
		{"route removal before releasing tunnel", func(st *system) {
			addRoute(&st.Current)
			st.Draft.Connectors[0].Mode = "external"
		}, "Remove managed routes in a separate reviewed change"},
		{"provider replacement", func(st *system) {
			st.Draft.Connectors[0].AccountID = "different-account"
		}, "Replace a connector using a new ID"},
		{"guided adoption", func(st *system) {
			st.Current.Connectors[0].Mode = "external"
		}, "Use guided import"},
		{"adoption mixed with route edit", func(st *system) {
			st.Adoption = map[string]cf.Snapshot{"tunnel": {}}
			addRoute(st.Draft)
		}, "Apply the import alone"},
		{"disabled local connector", func(st *system) {
			addRoute(st.Draft)
		}, "Enable the managed tunnel"},
		{"stale new draft", func(st *system) {
			st.Draft.Services[0].Name = ""
		}, "invalid or duplicate service"},
		{"enrollment required", func(st *system) {
			st.Draft.Connectors = []Connector{{ID: "fresh", Kind: "tailscale", Name: "Home", Hostname: "home", Enabled: true}}
		}, "needs a Tailscale enrollment key"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := fixture()
			st := system{Current: fixture(), Draft: &d}
			tt.edit(&st)
			if _, err := s.preview(t.Context(), &st, user); err == nil || !strings.Contains(err.Error(), tt.want) || st.Review != nil {
				t.Fatalf("expected %q without a review, got %v", tt.want, err)
			}
		})
	}
}

func TestApplyRetryAndBusyStateDoNotQueueDuplicateWork(t *testing.T) {
	s := openPlanTest(t)
	u := &auth.User{ID: "owner", Role: "admin"}
	reviewed := review{ID: "review", Actor: u.ID, Version: 2, At: time.Now()}
	c := empty()
	c.Version = 2
	st := system{Current: c, Last: &job{DraftID: "draft", Review: reviewed}, History: []Operation{{ID: "op", Status: "running"}}}
	if err := s.save(&st); err != nil {
		t.Fatal(err)
	}
	call := func(id, action, body string) (any, error) {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		req.SetPathValue("id", id)
		return s.dispatch(req, u, action)
	}
	assertError := func(id, action, body, want string) {
		t.Helper()
		if _, err := call(id, action, body); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: expected %q got %v", action, want, err)
		}
	}
	for _, locked := range []bool{true, false} {
		if locked {
			s.edit.Lock()
		}
		got, err := call("draft", "apply", `{"reviewId":"review"}`)
		if locked {
			s.edit.Unlock()
		}
		if op, ok := got.(Operation); !ok || op.ID != "op" || err != nil {
			t.Fatalf("replayed apply did not return the existing operation: %v, %v", got, err)
		}
	}
	assertError("draft", "apply", "{", "Invalid request body")
	assertError("draft", "apply", `{"reviewId":"expired"}`, "Review expired")
	assertError("op", "retry", "", "Application in progress")
	s.edit.Lock()
	assertError("worker", "start", "", "Configuration change in progress")
	assertError("op", "retry", "", "Operation in progress")
	s.edit.Unlock()
	s.controls.Store("worker", true)
	assertError("worker", "stop", "", "Connector operation in progress")
	s.controls.Delete("worker")

	st.History[0].Status = "success"
	if err := s.save(&st); err != nil {
		t.Fatal(err)
	}
	assertError("op", "retry", "", "Only the latest incomplete operation")
	assertError("draft", "preview", "", "Draft expired")
	assertError("", "legacy", "", "Initial import only")
}

func TestPreviewChecksLiveProviderBeforeReviewingManagedRoutes(t *testing.T) {
	s := openPlanTest(t)
	u := &auth.User{ID: "admin", Role: "admin"}
	previous := empty()
	previous.Version = 1
	wanted := empty()
	wanted.Version = 1
	wanted.Connectors = []Connector{{
		ID: "tunnel", Name: "Tunnel", Kind: "cloudflare", Mode: "managed",
		AccountID: "acct", ZoneID: "zone", TunnelID: "tunnel", APIToken: "test-only",
		Enabled: true, Token: "eyJhIjoiYWNjdCIsInQiOiJ0dW5uZWwiLCJzIjoiYzNsdWRHaGxkR2xqIn0=",
	}}
	wanted.Services = []Service{{"photos", "Photos", "http://photos:80"}}
	wanted.Routes = []Route{{ID: "route", ConnectorID: "tunnel", ServiceID: "photos", Hostname: "photos.example.com", Access: "public"}}
	st := system{Current: previous, Draft: &wanted}
	p := &plannedTunnel{snap: cf.Snapshot{ZoneName: "example.com"}}
	s.provider = func(Connector) tunnelProvider { return p }
	check := func(want string) {
		t.Helper()
		if _, err := s.preview(t.Context(), &st, u); err == nil || !strings.Contains(err.Error(), want) || st.Review != nil {
			t.Fatalf("expected %q with no saved review: %v", want, err)
		}
	}
	check("Select an existing Bypass policy")
	wanted.Routes[0].PolicyID = "policy"
	p.snapErr = errors.New("provider unavailable")
	check("provider unavailable")
	p.snapErr = nil
	check("selected policy is missing")
}

func TestChangeReviewDescribesRemovedAndEditedResourcesWithoutCredentials(t *testing.T) {
	previous := empty()
	previous.Services = []Service{{"photo", "Photos", "http://photos:80"}, {"notes", "Notes", "http://notes:80"}}
	previous.Connectors = []Connector{
		{ID: "old", Kind: "tailscale", Name: "Old", Hostname: "old"},
		{ID: "work", Kind: "advanced", Name: "Work", Hostname: "work"},
	}
	previous.Routes = []Route{{ID: "map", ConnectorID: "old", ServiceID: "notes", Port: 80}}
	next := empty()
	next.Services = []Service{{"photo", "Photos", "http://photos:8080"}}
	next.Connectors = []Connector{
		{ID: "work", Kind: "advanced", Name: "Work", Hostname: "work", Enabled: true, SSH: true, AcceptRoutes: true, AuthKey: "diagnostic-test-marker"},
	}
	got := describeChanges(previous, next)
	want := []string{
		"Remove service Notes",
		"Change Photos (http://photos:80) to Photos (http://photos:8080)",
		"Remove connector Old",
		"Update Work (advanced, work, enabled)",
		"Set credentials for Work",
		"SSH true, exit node false, accept DNS false, accept routes true, advertise ",
		"Remove previous mapping for Notes on Old",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("review omitted changes or exposed credential material: %v", got)
	}
}

func TestWorkerStatusDefaultsToStoppedUntilTracked(t *testing.T) {
	w := &remoteWorker{}
	if got := w.Status("unknown"); got != "stopped" {
		t.Fatalf("untracked worker status: %s", got)
	}
	w.status.Store("node", "active")
	if got := w.Status("node"); got != "active" {
		t.Fatalf("tracked worker status: %s", got)
	}
}
