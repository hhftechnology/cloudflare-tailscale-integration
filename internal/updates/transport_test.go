package updates

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestFetchReleaseMetadata(t *testing.T) {
	next := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("unexpected redirect destination request")
	}))
	defer next.Close()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/latest":
			_, _ = w.Write([]byte(`{"manager":"1.2.3"}`))
		case "/bad-json":
			_, _ = w.Write([]byte("{"))
		case "/redirect":
			http.Redirect(w, r, next.URL, http.StatusFound)
		case "/rate":
			w.Header().Set("Retry-After", "3600")
			w.WriteHeader(http.StatusTooManyRequests)
		case "/missing":
			w.WriteHeader(http.StatusNotFound)
		default:
			t.Error("unexpected request")
		}
	}))
	defer s.Close()

	var result Versions
	if err := fetch(t.Context(), s.URL+"/latest", &result); err != nil || result.Manager != "1.2.3" {
		t.Fatalf("valid release: %+v, %v", result, err)
	}
	for _, tc := range []struct{ url, want string }{
		{s.URL + "/bad-json", "unexpected end"},
		{s.URL + "/redirect", "unexpected release redirect"},
		{s.URL + "/missing", "release metadata unavailable"},
		{"http://invalid.example/%", "invalid URL escape"},
	} {
		if err := fetch(t.Context(), tc.url, &result); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("fetch %q = %v, want %q", tc.url, err, tc.want)
		}
	}
	var limit rateLimit
	err := fetch(t.Context(), s.URL+"/rate", &result)
	if !errors.As(err, &limit) || err.Error() != "GitHub rate limit" || time.Until(limit.retry) < 59*time.Minute {
		t.Fatalf("rate-limited fetch: %v, %v", err, limit.retry)
	}
}

func TestReleaseAssetMustMatchPublishedVersionAndDigests(t *testing.T) {
	for _, mode := range []string{"missing", "mismatch", "no-worker"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("CTI_UPDATE_CHECKS", "on")
			c := New()
			c.get = func(_ context.Context, url string, out any) error {
				if strings.HasSuffix(url, "release.json") {
					d := "sha256:" + strings.Repeat("a", 64)
					v := out.(*Versions)
					*v = Versions{Manager: "1.0.0", Cloudflared: "1.0.0", Tailscale: "1.0.0", Revision: strings.Repeat("a", 40), Digests: map[string]string{"agent": d, "manager": d, "worker": d}}
					switch mode {
					case "missing":
						return errors.New("missing release asset")
					case "mismatch":
						v.Manager = "1.9.0"
					case "no-worker":
						delete(v.Digests, "worker")
					}
					return nil
				}
				tag := `{"tag_name":"v1.0.0"}`
				if strings.Contains(url, "cloudflare/cloudflared") {
					tag = `{"tag_name":"1.0.0"}`
				}
				return json.Unmarshal([]byte(tag), out)
			}
			c.Check(t.Context(), false)
			s := c.Status()
			want := "invalid_metadata"
			if mode == "missing" {
				want = "unavailable"
			}
			if s.Verified || s.Latest != nil || s.Failure != want {
				t.Fatalf("unexpected status: %+v", s)
			}
		})
	}
}

func TestCancelledUpdaterDoesNotFetch(t *testing.T) {
	c := New()
	c.get = func(context.Context, string, any) error {
		t.Fatal("cancelled refresh contacted a provider")
		return nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	c.Run(ctx)
	if c.Status().RetryAt != nil {
		t.Fatal("cancelled run consumed retry budget")
	}
}
