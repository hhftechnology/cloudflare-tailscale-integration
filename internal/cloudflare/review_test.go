package cloudflare

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestServiceAuthNotUserLogin(t *testing.T) {
	s := setup(t)
	s.policies[0].Decision = "non_identity"
	if policies, err := s.client.Policies(t.Context()); err != nil || len(policies) != 1 || policies[0].ID != "all" {
		t.Fatal(policies, err)
	}
	if s.snapshot().Validate(nil, []Route{protected}) == nil {
		t.Fatal("accepted service auth")
	}
}

func TestPreserveAccessSettingsAndBoundConfigReads(t *testing.T) {
	s := setup(t)
	var routes []Route
	for i := 0; i < 20; i++ {
		r := protected
		r.Hostname = fmt.Sprintf("n%d.example.com", i)
		routes = append(routes, r)
	}
	if _, err := s.client.Apply(t.Context(), s.snapshot(), nil, routes, false); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	if s.configReads > 8 {
		t.Errorf("full snapshots per route: %d", s.configReads)
	}
	idps := []string{"approved"}
	off := false
	tags := []string{"synthetic-test"}
	s.apps[0].appSettings = appSettings{
		AllowedIDPs: &idps, SessionDuration: "8h", LauncherVisible: &off, AutoRedirect: &off,
		AllowIframe: &off, SkipInterstitial: &off, Tags: &tags,
		CORSHeaders: json.RawMessage("{\"allow_all_headers\":false}"),
	}
	s.mu.Unlock()
	snap := s.snapshot()
	routes[0].Access = "public"
	routes[0].PolicyID = "all"
	if _, err := s.client.Apply(t.Context(), snap, snap.Routes, routes, true); err != nil {
		t.Fatal(err)
	}
	if !same(s.snapshot().Apps[0].appSettings, snap.Apps[0].appSettings) {
		t.Fatal("application settings changed")
	}
}

func TestRetryGetOnlyAndSanitize(t *testing.T) {
	var n atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "0")
		if n.Add(1) == 3 {
			fmt.Fprint(w, `{"success":true,"result":[]}`)
			return
		}
		w.WriteHeader(429)
		fmt.Fprint(w, `{"errors":[{"code":10000,"message":"sensitive-value"}]}`)
	}))
	defer server.Close()
	c := New("a", "t", "z", "token")
	c.base = server.URL
	if _, err := c.Policies(t.Context()); err != nil || n.Load() != 3 {
		t.Fatal(n.Load(), err)
	}
	_, err := c.request(t.Context(), "POST", "/", nil, nil)
	if n.Load() != 4 || err == nil || !strings.Contains(err.Error(), "10000") || strings.Contains(err.Error(), "sensitive") {
		t.Fatal(n.Load(), err)
	}
	resp := &http.Response{StatusCode: 503, Header: make(http.Header)}
	resp.Header.Set("Retry-After", "60")
	if _, ok := retryDelay(resp, 0); ok {
		t.Fatal("impatient retry")
	}
	resp.Header.Set("Retry-After", "2")
	if d, ok := retryDelay(resp, 0); !ok || d != 2*time.Second {
		t.Fatal(d)
	}
}

func TestCappedPagesAndIncompleteResponses(t *testing.T) {
	var changed atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page := r.URL.Query().Get("page")
		total := 2
		if changed.Load() {
			total = 3
		}
		fmt.Fprintf(w, `{"success":true,"result":[%s],"result_info":{"page":%s,"per_page":1,"total_pages":2,"total_count":%d}}`, page, page, total)
	}))
	defer server.Close()
	c := New("a", "t", "z", "token")
	c.base = server.URL
	if l, err := list[int](context.Background(), c, "/"); err != nil || len(l) != 2 {
		t.Fatal(err, l)
	}
	changed.Store(true)
	if _, err := list[int](t.Context(), c, "/"); err == nil {
		t.Fatal("incomplete snapshot")
	}
}

func TestProviderApplicationRejection(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "{\"success\":false,\"errors\":[{\"code\":10001,\"message\":\"private provider detail\"}]}")
	}))
	defer server.Close()
	c := New("a", "t", "z", "token")
	c.base = server.URL
	_, err := c.request(t.Context(), http.MethodGet, "/", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "Cloudflare rejected the request (code 10001)") || strings.Contains(err.Error(), "HTTP 200") || strings.Contains(err.Error(), "private") {
		t.Fatalf("unexpected rejection: %v", err)
	}
}
