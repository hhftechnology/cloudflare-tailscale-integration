package updates

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestRefreshCacheAndFailure(t *testing.T) {
	t.Setenv("CTI_UPDATE_CHECKS", "on")
	c := New()
	calls := 0
	fail := false
	c.get = func(_ context.Context, url string, v any) error {
		calls++
		if fail {
			return errors.New("offline")
		}
		switch {
		case strings.HasSuffix(url, "release.json"):
			digest := "sha256:" + strings.Repeat("a", 64)
			b, _ := json.Marshal(Versions{Manager: "0.1.0", Cloudflared: "2026.12.0", Tailscale: "1.106.5", Revision: strings.Repeat("b", 40), Digests: map[string]string{"manager": digest, "agent": digest, "worker": digest}})
			return json.Unmarshal(b, v)
		case strings.Contains(url, "cloudflare/cloudflared/"):
			return json.Unmarshal([]byte(`{"tag_name":"2026.12.1"}`), v)
		case strings.Contains(url, "tailscale/tailscale/"):
			return json.Unmarshal([]byte(`{"tag_name":"v1.106.5"}`), v)
		default:
			return json.Unmarshal([]byte(`{"tag_name":"v0.1.0"}`), v)
		}
	}
	c.Check(t.Context(), false)
	c.Check(t.Context(), true)
	s := c.Status()
	if calls != 4 || !s.Verified || s.Latest.Cloudflared == s.Upstream.Cloudflared || s.LastSuccess == nil {
		t.Fatalf("bad cache %+v", s)
	}
	old := time.Now().Add(-14 * time.Hour)
	c.status.LastSuccess = &old
	if c.Status().Verified {
		t.Fatal("trusted stale data")
	}
	c.status.LastSuccess = s.LastSuccess
	c.attempted = time.Now().Add(-16 * time.Minute)
	fail = true
	c.Check(t.Context(), true)
	if !c.Status().Verified || c.Status().Failure != "unavailable" || c.Status().LastSuccess != s.LastSuccess || calls != 5 {
		t.Fatal("failed check lost or misrepresented the last verified result")
	}
}

func TestRejectPrereleaseAndInvalidMetadata(t *testing.T) {
	for _, body := range []string{`{"tag_name":"v0.1.0","prerelease":true}`, `{"tag_name":"v1.2.3/../../x"}`, `{"tag_name":"v0.1.0","draft":true}`} {
		c := New()
		c.get = func(_ context.Context, _ string, v any) error { return json.Unmarshal([]byte(body), v) }
		if _, _, err := c.read(t.Context()); err == nil {
			t.Fatal("unsafe version")
		}
	}
}

func TestRateLimitAndAsyncCheck(t *testing.T) {
	t.Setenv("CTI_UPDATE_CHECKS", "on")
	now := time.Now()
	h := make(http.Header)
	h.Set("X-RateLimit-Remaining", "0")
	h.Set("X-RateLimit-Reset", strconv.FormatInt(now.Add(time.Hour).Unix(), 10))
	until, limited := rateLimitUntil(&http.Response{StatusCode: http.StatusForbidden, Header: h}, now)
	if !limited || until.Before(now.Add(59*time.Minute)) {
		t.Fatalf("did not honor reset: %v %v", until, limited)
	}
	if _, limited = rateLimitUntil(&http.Response{StatusCode: http.StatusForbidden}, now); limited {
		t.Fatal("ordinary authorization failure was treated as a rate limit")
	}
	c := New()
	started, unblock, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
	defer close(unblock)
	c.get = func(ctx context.Context, _ string, _ any) error {
		close(started)
		defer close(finished)
		select {
		case <-unblock:
			return rateLimit{until}
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	c.Start(t.Context())
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("check was not started")
	}
	pending := c.Status()
	if !pending.Checking || pending.RetryAt == nil {
		t.Fatal("status did not report the pending check and its manual cooldown")
	}
	next := c.Status()
	if next.RetryAt == nil || !next.RetryAt.Equal(*pending.RetryAt) {
		t.Fatal("polling changed the deadline of the same attempt")
	}
	c.Start(t.Context()) // coalesced
	// Let the in-progress attempt complete independently of its initiating request.
	go func() { unblock <- struct{}{} }()
	<-finished
	deadline := time.Now().Add(time.Second)
	for c.Status().Checking && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	s := c.Status()
	if s.Checking || s.Failure != "rate_limited" || s.RetryAt == nil || !s.RetryAt.Equal(until) {
		t.Fatalf("unexpected status: %+v", s)
	}
	if c.begin(t.Context(), true) {
		t.Fatal("accepted a check before provider reset")
	}
}
