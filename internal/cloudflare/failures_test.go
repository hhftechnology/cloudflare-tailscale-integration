package cloudflare

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestSnapshotFailsClosedOnIncompleteProviderReads(t *testing.T) {
	for _, tc := range []struct {
		name, path, body, want string
	}{
		{"tunnel offline", tunnelPath, "", "read tunnel configuration"},
		{"local tunnel", tunnelPath, `{"source":"local","account_id":"account","tunnel_id":"home","config":{},"version":1}`, "remotely managed"},
		{"zone offline", "/zones/zone", "", "read DNS zone"},
		{"unrelated zone", "/zones/zone", `{"id":"zone","name":"example.com","account":{"id":"other"}}`, "does not belong"},
		{"organization offline", "/accounts/account/access/organizations", "", "read Access settings"},
		{"policy offline", policiesPath, "", "list Access policies"},
		{"app offline", appsPath, "", "list Access applications"},
		{"invalid app", appsPath, `[{"id":"","domain":"app.example.com"}]`, errResponse.Error()},
		{"DNS offline", dnsPath, "", "list DNS records"},
		{"invalid DNS record", dnsPath, `[{"id":"record","name":""}]`, errResponse.Error()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := setup(t)
			s.client.http.Transport = responseTransport(func(r *http.Request) (*http.Response, error) {
				if r.URL.Path != tc.path {
					return http.DefaultTransport.RoundTrip(r)
				}
				if tc.body == "" {
					return nil, errors.New("offline")
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"success":true,"result":` + tc.body + `}`))}, nil
			})
			got, err := s.client.Snapshot(t.Context())
			if err == nil || !strings.Contains(err.Error(), tc.want) || got.AccountID != "" {
				t.Fatalf("snapshot = %+v, %v, expected %q and no partial snapshot", got, err, tc.want)
			}
			s.expectWrites()
		})
	}
}

func TestRouteReviewRejectsInconsistentDraftsBeforeWrites(t *testing.T) {
	s := setup(t)
	snap := s.snapshot()
	for _, tc := range []struct {
		name            string
		before, desired []Route
		want            string
	}{
		{"duplicate", nil, []Route{public, public}, "duplicate"},
		{"unimported", []Route{public}, nil, "import and review"},
		{"outside zone", nil, []Route{{"outside.invalid", "http://origin:80", "public", ""}}, "exact hostname"},
		{"bad label", nil, []Route{{"bad_label.example.com", "http://origin:80", "public", ""}}, "exact hostname"},
		{"unintended access", nil, []Route{{public.Hostname, public.Target, "", ""}}, "select protection"},
		{"missing policy", nil, []Route{{protected.Hostname, protected.Target, protected.Access, ""}}, "existing Access policy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := s.client.Apply(t.Context(), snap, tc.before, tc.desired, false)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("apply = %v, want %q", err, tc.want)
			}
			s.expectWrites()
		})
	}
	if _, err := s.client.WithOwnerKey(nil).Apply(t.Context(), snap, nil, []Route{public}, true); err == nil || !strings.Contains(err.Error(), "ownership key required") {
		t.Fatalf("apply without ownership = %v", err)
	}
	s.expectWrites()
}

func TestApplyStopsBeforeWritingOnLiveDrift(t *testing.T) {
	for _, drift := range []string{"organization", "policy", "dns", "access"} {
		t.Run(drift, func(t *testing.T) {
			s := setup(t)
			reviewed := s.snapshot()
			s.mu.Lock()
			switch drift {
			case "organization":
				s.deny = true
			case "policy":
				s.policies[0].Decision = "deny"
			case "dns":
				s.records = append(s.records, record{ID: "existing", Type: "A", Name: protected.Hostname})
			case "access":
				s.apps = append(s.apps, application{ID: "existing", Domain: protected.Hostname, Type: "self_hosted"})
			}
			s.mu.Unlock()
			if _, err := s.client.Apply(t.Context(), reviewed, nil, []Route{protected}, false); err == nil {
				t.Fatal("apply ignored provider change")
			}
			s.expectWrites()
		})
	}
}

func TestPoliciesFilterAndRecoverChangingPagination(t *testing.T) {
	s := setup(t)
	n := 0
	responses := []string{
		`{"success":true,"result":[{"id":"staff","decision":"allow"}],"result_info":{"page":1,"total_count":2,"per_page":1}}`,
		`{"success":true,"result":[{"id":"all","decision":"bypass"}],"result_info":{"page":2,"total_count":3,"per_page":1}}`,
		`{"success":true,"result":[{"id":"staff","decision":"allow"},{"id":"local","decision":"allow","reusable":false},{"id":"all","decision":"bypass"}],"result_info":{"page":1,"total_count":3}}`,
	}
	s.client.http.Transport = responseTransport(func(r *http.Request) (*http.Response, error) {
		n++
		if r.URL.Path != policiesPath || n > len(responses) {
			if r.URL.Path != policiesPath {
				t.Errorf("unexpected policy request: %s", r.URL.Path)
			}
			return nil, errors.New("unexpected request")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(responses[n-1]))}, nil
	})
	got, err := s.client.Policies(t.Context())
	if err != nil || n != 3 || len(got) != 2 || got[0].ID != "staff" || got[1].ID != "all" {
		t.Fatalf("policies = %+v, requests = %d, err = %v", got, n, err)
	}
	if got, err = s.client.WithOwnerKey(nil).Policies(t.Context()); err == nil || got != nil {
		t.Fatal("unavailable policy list returned partial results")
	}
}

func TestApplyHandlesUnverifiedDNSAndConfigurationWrites(t *testing.T) {
	for _, mode := range []string{"dns-not-saved", "config-rejected", "snapshot-unavailable"} {
		t.Run(mode, func(t *testing.T) {
			s := setup(t)
			snap := s.snapshot()
			configReads := 0
			s.client.http.Transport = responseTransport(func(r *http.Request) (*http.Response, error) {
				if r.URL.Path == tunnelPath && r.Method == http.MethodGet {
					configReads++
					if mode == "snapshot-unavailable" && configReads == 4 {
						return nil, errors.New("read unavailable")
					}
				}
				if mode == "dns-not-saved" && r.Method == http.MethodPost && r.URL.Path == dnsPath {
					return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"success":true}`))}, nil
				}
				if mode == "config-rejected" && r.Method == http.MethodPut && r.URL.Path == tunnelPath {
					return &http.Response{StatusCode: 403, Body: io.NopCloser(strings.NewReader(`{"success":false,"errors":[{"code":10000}]}`))}, nil
				}
				return http.DefaultTransport.RoundTrip(r)
			})
			got, err := s.client.Apply(t.Context(), snap, nil, []Route{public}, true)
			switch mode {
			case "dns-not-saved":
				if err != nil || got[public.Hostname] == nil || !strings.Contains(got[public.Hostname].Error(), "DNS verification failed") {
					t.Fatalf("apply returned %v, %v", got, err)
				}
			case "config-rejected":
				if err == nil || !strings.Contains(err.Error(), "update tunnel") {
					t.Fatalf("apply = %v, %v", got, err)
				}
			case "snapshot-unavailable":
				if err == nil || !strings.Contains(err.Error(), "read tunnel configuration") {
					t.Fatalf("apply = %v, %v", got, err)
				}
			}
			if mode == "config-rejected" {
				s.expectWrites()
			} else {
				s.expectWrites("PUT " + tunnelPath)
			}
		})
	}
}

func TestImportWarnsBeforeReviewingIncompleteIngress(t *testing.T) {
	for _, tc := range []struct{ config, want string }{
		{`null`, "Unreadable tunnel configuration"},
		{`{"ingress":[{"hostname":"app.example.com","service":"http://app:80"}]}`, "final HTTP status catch-all"},
		{`{"ingress":[{"hostname":"app.example.com","path":"/admin","service":"http://app:80"},{"service":"http_status:404"}]}`, "unsupported hostname, path or target"},
		{`{"ingress":[{"hostname":"app.example.com","service":"http://app:80"},{"service":"http_status:404"}]}`, "expected one proxied CNAME"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			s := setup(t)
			s.deny = true
			s.cfg = []byte(tc.config)
			reviewed := s.snapshot()
			if len(reviewed.Warnings) == 0 || !strings.Contains(reviewed.Warnings[0], tc.want) {
				t.Fatalf("warnings: %v", reviewed.Warnings)
			}
			if _, err := s.client.Apply(t.Context(), reviewed, reviewed.Routes, nil, false); err == nil {
				t.Fatal("applied ingress with import warnings")
			}
			s.expectWrites()
		})
	}
}

func TestReviewRetainsOrRejectsConfigurationBeforeApply(t *testing.T) {
	for _, tc := range []struct {
		config string
		valid  bool
	}{
		{`{}`, true},
		{`null`, true},
		{`[]`, false},
		{`{"ingress":{}}`, false},
		{`{"ingress":[{"hostname":"another.example.com","service":"http://app:80"},{"service":"http_status:404"}]}`, false},
	} {
		s := Snapshot{Config: []byte(tc.config)}
		got, err := s.plannedConfig(nil)
		if tc.valid && (err != nil || string(got) != tc.config) || !tc.valid && err == nil {
			t.Errorf("plan for %s returned %s, %v", tc.config, got, err)
		}
	}
}
