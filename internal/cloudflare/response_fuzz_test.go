package cloudflare

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"testing"
)

type responseTransport func(*http.Request) (*http.Response, error)

func (f responseTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func FuzzProviderJSONEnvelope(f *testing.F) {
	for _, seed := range []string{
		`{"success":true,"result":[1]}`, `{"success":true,"result":[]}`,
		`{"success":false,"result":[]}`, `{"success":true,"result":null}`,
		`{"success":true,"result":{"name":"fixture"}}`, `{"success":true,"result":[`, `[]`,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, body []byte) {
		if len(body) > 64<<10 {
			t.Skip()
		}
		c := New("account", "tunnel", "zone", "fixture")
		c.http.Transport = responseTransport(func(r *http.Request) (*http.Response, error) {
			if r.Method != http.MethodGet {
				t.Fatalf("unexpected provider write %q", r.Method)
			}
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(body))}, nil
		})
		var result []int
		if _, err := c.request(t.Context(), http.MethodGet, "/fixture", nil, &result); err == nil {
			var want struct {
				Success bool
				Result  []int
			}
			if json.Unmarshal(body, &want) != nil || !want.Success || want.Result == nil {
				t.Fatal("accepted malformed or unsuccessful provider envelope")
			}
		}
	})
}
