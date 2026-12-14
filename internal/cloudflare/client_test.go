package cloudflare

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	tunnelPath   = "/accounts/account/cfd_tunnel/home/configurations"
	appsPath     = "/accounts/account/access/apps"
	policiesPath = "/accounts/account/access/policies"
	dnsPath      = "/zones/zone/dns_records"
	secret       = "synthetic-sensitive-token"
)

var protected = Route{"metrics.example.com", "http://metrics:3000", "protected", "staff"}
var public = Route{"blog.example.com", "https://blog:443", "public", ""}

type simulator struct {
	mu               sync.Mutex
	t                *testing.T
	client           *Client
	cfg              json.RawMessage
	version          int
	deny             bool
	apps             []application
	records          []record
	policies         []policyState
	writes           []string
	failHost         string
	timeoutHost      string
	rejectApp        bool
	skipApp          bool
	ignoreConfig     bool
	driftBeforeWrite bool
	configReads      int
}

func setup(t *testing.T) *simulator {
	s := &simulator{t: t, client: New("account", "home", "zone", secret).WithOwnerKey([]byte("test-owner-key-00001")),
		cfg: json.RawMessage(`{"ingress":[{"service":"http_status:404"}]}`), version: 10,
		apps: []application{}, records: []record{},
		policies: []policyState{
			{Policy: Policy{"staff", "Staff", "allow"}},
			{Policy: Policy{"all", "Everyone", "bypass"}},
			{Policy: Policy{"deny", "Block", "deny"}},
		}}
	server := httptest.NewServer(s)
	t.Cleanup(server.Close)
	s.client.base = server.URL
	return s
}

func (s *simulator) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer "+secret {
		s.t.Error("unexpected authorization")
		http.Error(w, "", 403)
		return
	}
	op := r.Method + " " + r.URL.Path
	var result any = struct{}{}
	if r.Method != "GET" {
		s.writes = append(s.writes, op)
	}
	switch op {
	case "GET " + tunnelPath:
		s.configReads++
		if s.driftBeforeWrite && s.configReads == 3 {
			s.version++
		}
		result = map[string]any{"tunnel_id": "home", "account_id": "account", "source": "cloudflare", "config": s.cfg, "version": s.version}
	case "GET /zones/zone":
		result = map[string]any{"name": "example.com", "id": "zone", "account": map[string]string{"id": "account"}}
	case "GET /accounts/account/access/organizations":
		result = map[string]any{"deny_unmatched_requests": s.deny}
	case "GET " + appsPath:
		result = s.apps
	case "GET " + dnsPath:
		result = s.records
	case "GET " + policiesPath:
		result = s.policies
	case "POST " + appsPath, "PUT " + appsPath + "/app1":
		if s.rejectApp {
			http.Error(w, secret, 403)
			return
		}
		var a application
		if err := json.NewDecoder(r.Body).Decode(&a); err != nil || a.Domain == "" || len(a.Policies) != 1 || a.Policies[0].Decision != "" {
			s.t.Error("expected exact hostname and reusable policy reference")
		}
		if !s.skipApp {
			if r.Method == "POST" {
				a.ID = fmt.Sprintf("app%d", len(s.apps)+1)
				s.apps = append(s.apps, a)
			} else {
				a.ID = "app1"
				s.apps[0] = a
			}
		}
	case "PUT " + tunnelPath:
		var payload struct{ Config json.RawMessage }
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || len(payload.Config) == 0 {
			s.t.Error("bad tunnel payload")
		}
		if !s.ignoreConfig {
			s.cfg = payload.Config
			s.version++
		}
	case "POST " + dnsPath:
		var d record
		if err := json.NewDecoder(r.Body).Decode(&d); err != nil || d.Comment == "" || d.Content != "home.cfargotunnel.com" || !d.Proxied {
			s.t.Error("bad DNS record")
		}
		if d.Name == s.failHost {
			http.Error(w, secret, 503)
			return
		}
		d.ID = fmt.Sprintf("record%d", len(s.records)+1)
		s.records = append(s.records, d)
		if d.Name == s.timeoutHost {
			s.mu.Unlock()
			<-r.Context().Done()
			s.mu.Lock()
			return
		}
	case "DELETE " + dnsPath + "/record1":
		s.records = slices.DeleteFunc(s.records, func(d record) bool { return d.ID == "record1" })
	default:
		s.t.Errorf("unexpected request %s", op)
		http.Error(w, "", 400)
		return
	}
	if err := json.NewEncoder(w).Encode(map[string]any{"success": true, "result": result}); err != nil {
		s.t.Error(err)
	}
}

func (s *simulator) snapshot() Snapshot {
	s.t.Helper()
	snap, err := s.client.Snapshot(s.t.Context())
	if err != nil {
		s.t.Fatal(err)
	}
	data, err := json.Marshal(snap)
	var restored Snapshot
	if err != nil || json.Unmarshal(data, &restored) != nil || !restored.Equal(snap) {
		s.t.Fatal("snapshot round-trip failed")
	}
	return restored
}

func (s *simulator) expectWrites(want ...string) {
	s.t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if !slices.Equal(s.writes, want) {
		s.t.Fatalf("writes %v, expected %v", s.writes, want)
	}
	s.writes = nil
}

func TestImportPreservesRulesAndExternalResources(t *testing.T) {
	s := setup(t)
	original := `{"ingress":[{"hostname":"metrics.example.com","service":"http://metrics:3000","originRequest":{"httpHostHeader":"internal"}},{"hostname":"blog.example.com","service":"https://blog:443"},{"service":"http_status:410"}],"warp-routing":{"enabled":false},"originRequest":{"connectTimeout":15},"future":9007199254740993}`
	s.cfg = json.RawMessage(original)
	s.apps = []application{{ID: "outside", Domain: protected.Hostname, Type: "self_hosted", Policies: []Policy{{ID: "staff"}}}}
	for i, r := range []Route{protected, public} {
		s.records = append(s.records, record{ID: fmt.Sprint(i), Type: "CNAME", Name: r.Hostname, Content: "home.cfargotunnel.com", Proxied: true})
	}
	reviewed := s.snapshot()
	if !slices.Equal(reviewed.Routes, []Route{protected, public}) || len(reviewed.Warnings) > 0 {
		t.Fatalf("import: %v, %v", reviewed.Routes, reviewed.Warnings)
	}
	if reviewed.Validate(nil, reviewed.Routes) == nil {
		t.Fatal("nonempty tunnel claimed without import")
	}
	if _, err := s.client.Apply(t.Context(), reviewed, reviewed.Routes, reviewed.Routes, true); err != nil {
		t.Fatal(err)
	}
	s.expectWrites()
	changed := protected
	changed.PolicyID = "all"
	changed.Access = "public"
	if reviewed.Validate(reviewed.Routes, []Route{changed, public}) == nil {
		t.Fatal("external Access app editable")
	}
	changed = protected
	changed.Target = "http://metrics:3001"
	if _, err := s.client.Apply(t.Context(), reviewed, reviewed.Routes, []Route{public, changed}, false); err != nil {
		t.Fatal(err)
	}
	s.expectWrites("PUT " + tunnelPath)
	updated := s.snapshot()
	if !same(updated.Config, json.RawMessage(strings.Replace(original, "3000", "3001", 1))) {
		t.Fatalf("configuration lost: %s", updated.Config)
	}
	if _, err := s.client.Apply(t.Context(), updated, updated.Routes, nil, false); err != nil {
		t.Fatal(err)
	}
	s.expectWrites("PUT " + tunnelPath)
	final := s.snapshot()
	if len(final.Records) != 2 || len(final.Apps) != 1 {
		t.Fatal("external records changed")
	}
}

func TestPartialDNSFailureAndRetry(t *testing.T) {
	s := setup(t)
	s.failHost = protected.Hostname
	routes := []Route{protected, public}
	reviewed := s.snapshot()
	outcomes, err := s.client.Apply(t.Context(), reviewed, nil, routes, true)
	if err != nil || outcomes[public.Hostname] != nil || outcomes[protected.Hostname] == nil || strings.Contains(outcomes[protected.Hostname].Error(), secret) {
		t.Fatalf("apply: %v %v", outcomes, err)
	}
	s.expectWrites("POST "+appsPath, "PUT "+tunnelPath, "POST "+dnsPath, "POST "+dnsPath)
	s.mu.Lock()
	s.failHost = ""
	s.mu.Unlock()
	for i := 0; i < 2; i++ {
		outcomes, err = s.client.Apply(t.Context(), reviewed, nil, routes, true)
		if err != nil || len(outcomes) != 2 || outcomes[public.Hostname] != nil || outcomes[protected.Hostname] != nil {
			t.Fatalf("retry: %v %v", outcomes, err)
		}
	}
	s.expectWrites("POST " + dnsPath)
	if len(s.snapshot().Records) != 2 {
		t.Error("duplicate or missing record")
	}
}

func TestTimeoutAfterDNSAccepted(t *testing.T) {
	s := setup(t)
	s.timeoutHost = protected.Hostname
	s.client.http.Timeout = 250 * time.Millisecond
	outcomes, err := s.client.Apply(t.Context(), s.snapshot(), nil, []Route{protected}, false)
	if err != nil || len(outcomes) != 1 || outcomes[protected.Hostname] != nil {
		t.Fatalf("read-back: %v %v", outcomes, err)
	}
	s.expectWrites("POST "+appsPath, "PUT "+tunnelPath, "POST "+dnsPath)
}

func TestAccessPrerequisites(t *testing.T) {
	for _, mode := range []string{"denied", "unverified", "config not saved", "removed policy", "changed policy", "external edit", "late edit"} {
		t.Run(mode, func(t *testing.T) {
			s := setup(t)
			reviewed := s.snapshot()
			s.mu.Lock()
			switch mode {
			case "denied":
				s.rejectApp = true
			case "unverified":
				s.skipApp = true
			case "config not saved":
				s.ignoreConfig = true
			case "removed policy":
				s.policies = s.policies[1:]
			case "changed policy":
				s.policies[0].Include = json.RawMessage(`[{"everyone":{}}]`)
			case "external edit":
				s.version++
			case "late edit":
				s.driftBeforeWrite = true
			}
			s.mu.Unlock()
			_, err := s.client.Apply(t.Context(), reviewed, nil, []Route{protected}, false)
			if err == nil || strings.Contains(err.Error(), secret) {
				t.Fatalf("unexpected error %v", err)
			}
			switch mode {
			case "config not saved":
				s.expectWrites("POST "+appsPath, "PUT "+tunnelPath)
			case "denied", "unverified", "late edit":
				s.expectWrites("POST " + appsPath)
			default:
				s.expectWrites()
			}
		})
	}
}

func TestPublicConfirmationBypassAndRemoval(t *testing.T) {
	s := setup(t)
	s.deny = true
	snap := s.snapshot()
	if snap.Validate(nil, []Route{public}) == nil {
		t.Fatal("allowed missing bypass")
	}
	bypass := public
	bypass.PolicyID = "all"
	if _, err := s.client.Apply(t.Context(), snap, nil, []Route{bypass}, false); err == nil {
		t.Fatal("allowed unconfirmed public hostname")
	}
	s.expectWrites()
	if _, err := s.client.Apply(t.Context(), snap, nil, []Route{bypass}, true); err != nil {
		t.Fatal(err)
	}
	s.expectWrites("POST "+appsPath, "PUT "+tunnelPath, "POST "+dnsPath)
	snap = s.snapshot()
	secured := bypass
	secured.Access, secured.PolicyID = "protected", "staff"
	if _, err := s.client.Apply(t.Context(), snap, snap.Routes, []Route{secured}, false); err != nil {
		t.Fatal(err)
	}
	s.expectWrites("PUT " + appsPath + "/app1")
	snap = s.snapshot()
	if _, err := s.client.Apply(t.Context(), snap, snap.Routes, nil, false); err != nil {
		t.Fatal(err)
	}
	s.expectWrites("PUT "+tunnelPath, "DELETE "+dnsPath+"/record1")
	if len(s.snapshot().Apps) != 1 {
		t.Fatal("Access removed")
	}
}

func TestConflicts(t *testing.T) {
	s := setup(t)
	snap := s.snapshot()
	for _, name := range []string{"*.example.com", "metrics.example.com/admin", "metrics.example.com"} {
		snap.Apps = []application{{ID: "foreign", Domain: name, Type: "self_hosted", Policies: []Policy{{ID: "all"}}}}
		if snap.Validate(nil, []Route{protected}) == nil {
			t.Errorf("missed conflict with %s", name)
		}
	}
	snap.Apps = nil
	snap.Records = []record{{Name: "*.example.com", Type: "A"}}
	if snap.Validate(nil, []Route{protected}) == nil {
		t.Error("missed wildcard DNS")
	}
	snap = s.snapshot()
	snap.Config = json.RawMessage(`{"ingress":[{"hostname":"metrics.example.com","service":"http://metrics:3000","path":"^/admin"},{"service":"http_status:404"}]}`)
	snap.inspect()
	if len(snap.Warnings) == 0 || snap.Validate(nil, nil) == nil {
		t.Error("adopted unsupported path rule")
	}
	s.expectWrites()
}

func TestPoliciesAndForeignSnapshot(t *testing.T) {
	s := setup(t)
	p, err := s.client.Policies(t.Context())
	if err != nil || len(p) != 2 || p[0].ID != "staff" || p[1].ID != "all" {
		t.Fatalf("unexpected policies %v %v", p, err)
	}
	reviewed := s.snapshot()
	reviewed.TunnelID = "second"
	if _, err = s.client.Apply(t.Context(), reviewed, nil, []Route{protected}, false); !errors.Is(err, errStale) {
		t.Fatalf("foreign snapshot: %v", err)
	}
	s.expectWrites()
}
