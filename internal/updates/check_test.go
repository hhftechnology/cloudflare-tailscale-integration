package updates

import (
	"context"
	"encoding/json"
	"errors"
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
	c.attempted = time.Now().Add(-2 * time.Minute)
	fail = true
	c.Check(t.Context(), true)
	if c.Status().Verified || c.Status().LastSuccess != s.LastSuccess || calls != 5 {
		t.Fatal("failed check presented as current")
	}
}

func TestRejectPrereleaseAndInvalidMetadata(t *testing.T) {
	for _, body := range []string{`{"tag_name":"v0.1.0","prerelease":true}`, `{"tag_name":"v1.2.3/../../x"}`, `{"tag_name":"v0.1.0","draft":true}`} {
		c := New()
		c.get = func(_ context.Context, _ string, v any) error { return json.Unmarshal([]byte(body), v) }
		if _, _, ok := c.read(t.Context()); ok {
			t.Fatal("unsafe version")
		}
	}
}
