package advanced

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestNegotiateDockerAPIRange(t *testing.T) {
	for _, tc := range []struct{ max, min, want string }{
		{"1.44", "1.24", "/v1.44"},
		{"1.46", "1.24", "/v1.46"},
		{"1.54", "1.44", "/v1.47"},
		{"1.43", "1.24", ""},
		{"1.54", "1.48", ""},
		{"2.1", "", ""},
		{"1.47/unsafe", "", ""},
	} {
		t.Run(tc.max+"_"+tc.min, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if requests.Add(1) == 1 && r.Method == http.MethodGet && r.URL.Path == "/version" {
					if err := json.NewEncoder(w).Encode(map[string]string{"ApiVersion": tc.max, "MinAPIVersion": tc.min}); err != nil {
						t.Error(err)
					}
					return
				}
				if r.URL.Path != tc.want+"/containers/test/json" {
					t.Errorf("unexpected daemon request: %s %s", r.Method, r.URL.Path)
				}
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, "private daemon detail")
			}))
			defer server.Close()
			client := &http.Client{Transport: dockerTestTransport{server.URL, server.Client().Transport}}
			e, err := negotiateEngine(t.Context(), client)
			if tc.want == "" {
				if err == nil || !strings.Contains(err.Error(), "incompatible Docker Engine API") {
					t.Fatalf("unexpected compatibility result: %v", err)
				}
				return
			}
			if err != nil || e.api != tc.want {
				t.Fatalf("got %q, %v", e.api, err)
			}
			err = e.call(t.Context(), http.MethodGet, "/containers/test/json", nil, nil)
			if err == nil || !strings.Contains(err.Error(), "using API ") || strings.Contains(err.Error(), "private daemon") {
				t.Fatalf("unexpected daemon error: %v", err)
			}
		})
	}
}

type dockerTestTransport struct {
	url   string
	inner http.RoundTripper
}

func (d dockerTestTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	req, err := http.NewRequestWithContext(r.Context(), r.Method, d.url+r.URL.Path, r.Body)
	if err != nil {
		return nil, err
	}
	return d.inner.RoundTrip(req)
}
