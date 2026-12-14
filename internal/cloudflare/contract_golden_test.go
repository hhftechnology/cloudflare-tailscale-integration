package cloudflare

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
)

type journalTransport struct {
	base   http.RoundTripper
	calls  []string
	bodies []string
}

func (j *journalTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	line := r.Method + " " + r.URL.Path
	j.calls = append(j.calls, line)
	if r.GetBody != nil && r.Method != http.MethodGet {
		copyBody, err := r.GetBody()
		if err != nil {
			return nil, err
		}
		defer copyBody.Close()
		var parsed any
		if err := json.NewDecoder(io.LimitReader(copyBody, 64<<10)).Decode(&parsed); err != nil {
			return nil, fmt.Errorf("invalid test journal body: %w", err)
		}
		body, err := json.Marshal(parsed)
		if err != nil {
			return nil, err
		}
		j.bodies = append(j.bodies, line+" "+string(body))
	}
	return j.base.RoundTrip(r)
}

// Exact offline provider contract. Access must be verified before ingress
// can route, and partial DNS failures must not duplicate completed writes.
func TestProviderGoldenJournal(t *testing.T) {
	s := setup(t)
	j := &journalTransport{base: http.DefaultTransport}
	s.client.http.Transport = j
	snapshot := []string{
		"GET " + tunnelPath, "GET /zones/zone", "GET /accounts/account/access/organizations",
		"GET " + policiesPath, "GET " + appsPath, "GET " + dnsPath,
	}
	check := func(phase string, want ...[]string) {
		t.Helper()
		sequence := slices.Concat(want...)
		if !slices.Equal(j.calls, sequence) {
			t.Fatalf("%s journal:\n%s\nwant:\n%s", phase, strings.Join(j.calls, "\n"), strings.Join(sequence, "\n"))
		}
		j.calls = nil
	}
	queued := s.snapshot()
	check("review", snapshot)
	routes := []Route{protected, public}
	if _, err := s.client.Apply(t.Context(), queued, nil, routes, false); err == nil {
		t.Fatal("public route requires confirmation")
	}
	check("unconfirmed")
	s.mu.Lock()
	s.failHost = protected.Hostname
	s.mu.Unlock()
	result, err := s.client.Apply(t.Context(), queued, nil, routes, true)
	if err != nil || result[public.Hostname] != nil || result[protected.Hostname] == nil {
		t.Fatalf("expected isolated DNS failure: %v, %v", result, err)
	}
	check("partial run", snapshot, []string{"POST " + appsPath, "GET " + policiesPath, "GET " + appsPath},
		snapshot, []string{"GET " + tunnelPath, "PUT " + tunnelPath, "GET " + tunnelPath},
		snapshot, []string{"POST " + dnsPath, "POST " + dnsPath}, snapshot)
	s.mu.Lock()
	s.failHost = ""
	s.mu.Unlock()
	result, err = s.client.Apply(t.Context(), queued, nil, routes, true)
	if err != nil || len(result) != 2 || result[public.Hostname] != nil || result[protected.Hostname] != nil {
		t.Fatalf("retry did not reconcile the prior run: %v, %v", result, err)
	}
	check("retry", snapshot, []string{"GET " + tunnelPath}, snapshot, []string{"POST " + dnsPath}, snapshot)
	result, err = s.client.Apply(t.Context(), queued, nil, routes, true)
	if err != nil || len(result) != 2 || result[public.Hostname] != nil || result[protected.Hostname] != nil {
		t.Fatalf("completed run was not replay-safe: %v, %v", result, err)
	}
	check("completed retry", snapshot, []string{"GET " + tunnelPath}, snapshot, snapshot)
	var expected []string
	data, err := os.ReadFile("testdata/provider-writes.json")
	if err != nil || json.Unmarshal(data, &expected) != nil {
		t.Fatalf("invalid offline request fixture: %v", err)
	}
	if !slices.Equal(j.bodies, expected) {
		t.Fatalf("provider write payloads changed:\n%s", strings.Join(j.bodies, "\n"))
	}
}

// Cancel once the simulator has committed the selected HTTP write but before
// the caller can verify the result. A fresh caller must converge without
// writing the already committed step again.
func TestProviderInterruptedWriteConverges(t *testing.T) {
	for _, interrupted := range []string{"POST " + appsPath, "PUT " + tunnelPath, "POST " + dnsPath} {
		t.Run(interrupted, func(t *testing.T) {
			s := setup(t)
			reviewed := s.snapshot()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			intercept := &commitThenInterrupt{cancel: cancel, target: interrupted}
			s.client.http.Transport = intercept
			desired := []Route{protected}
			_, _ = s.client.Apply(ctx, reviewed, nil, desired, false)
			if !intercept.interrupted || ctx.Err() == nil {
				t.Fatal("fixture did not interrupt at the selected committed write")
			}
			s.client.http.Transport = http.DefaultTransport
			results, err := s.client.Apply(t.Context(), reviewed, nil, desired, false)
			if err != nil || len(results) != 1 || results[protected.Hostname] != nil {
				t.Fatalf("retry failed to converge: %v, %v", results, err)
			}
			s.expectWrites("POST "+appsPath, "PUT "+tunnelPath, "POST "+dnsPath)
		})
	}
}

type commitThenInterrupt struct {
	cancel      context.CancelFunc
	target      string
	interrupted bool
}

func (i *commitThenInterrupt) RoundTrip(r *http.Request) (*http.Response, error) {
	res, err := http.DefaultTransport.RoundTrip(r)
	if err == nil && res.StatusCode == http.StatusOK && r.Method+" "+r.URL.Path == i.target && !i.interrupted {
		i.interrupted = true
		res.Body.Close()
		i.cancel()
		return nil, context.Canceled
	}
	return res, err
}
