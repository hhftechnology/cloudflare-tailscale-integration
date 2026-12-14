package manager

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
)

func FuzzManagerJSONBody(f *testing.F) {
	for _, seed := range []string{
		`{"version":4,"connectors":[],"services":[],"routes":[]}`,
		`{"version":4,"unrecognized":true}`, `{"version":"four"}`,
		`{"version":4} {"version":5}`, `{"connectors":[`, `[]`,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, body []byte) {
		if len(body) > 64<<10 {
			t.Skip()
		}
		decode := func(raw []byte) (Config, error) {
			req := httptest.NewRequest("POST", "/", bytes.NewReader(raw))
			var cfg Config
			err := jsonBody(req, &cfg)
			return cfg, err
		}
		cfg, err := decode(body)
		if err != nil {
			return
		}
		if !json.Valid(body) {
			t.Fatal("accepted input was not one complete JSON value")
		}
		var request json.RawMessage
		if err := json.Unmarshal(body, &request); err != nil {
			t.Fatal(err)
		}
		if _, err := decode(append(request, []byte(" {}")...)); err == nil {
			t.Fatal("accepted a trailing JSON value")
		}
		normalized, err := json.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := decode(normalized); err != nil {
			t.Fatalf("accepted configuration could not be decoded after serialization: %v", err)
		}
	})
}

func FuzzCleanConfig(f *testing.F) {
	f.Add([]byte(`{"version":4,"connectors":[],"services":[],"routes":[]}`))
	f.Add([]byte(`{"connectors":[{"id":"node","name":"Node","kind":"tailscale","hostname":"node","status":"fixture status","error":"fixture error"}],"services":[{"id":"app","name":"App","target":"http://app:8080"}],"routes":[{"id":"entry","connectorId":"node","serviceId":"app","port":8080,"status":"fixture status","error":"fixture error"}]}`))
	f.Add([]byte(`{"connectors":[],"services":[]}`))
	f.Fuzz(func(t *testing.T, raw []byte) {
		if len(raw) > 64<<10 {
			t.Skip()
		}
		var cfg Config
		if json.Unmarshal(raw, &cfg) != nil || clean(&cfg, empty()) != nil {
			return
		}
		first, err := json.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := clean(&cfg, empty()); err != nil {
			t.Fatalf("clean rejected its own output: %v", err)
		}
		last, err := json.Marshal(cfg)
		if err != nil || !bytes.Equal(first, last) {
			t.Fatal("clean is not idempotent")
		}
		for _, connector := range cfg.Connectors {
			if connector.Status != "" || connector.Error != "" {
				t.Fatal("clean retained runtime fields")
			}
		}
		for _, route := range cfg.Routes {
			if route.Status != "" || route.Error != "" || route.Hostname != strings.ToLower(route.Hostname) {
				t.Fatal("clean retained untrusted runtime fields or unnormalized hostname")
			}
		}
	})
}

func FuzzDestination(f *testing.F) {
	for _, input := range []string{"http://app:8080", "https://APP.local:443", "tcp://[2001:db8::1]:8443", "http://app", "http://app:0", "http://app:443/path"} {
		f.Add(input)
	}
	f.Fuzz(func(t *testing.T, input string) {
		if len(input) > 4096 {
			t.Skip()
		}
		out, err := destination(input)
		if err != nil {
			return
		}
		host, port, err := net.SplitHostPort(out)
		n, parseErr := strconv.Atoi(port)
		if err != nil || parseErr != nil || host == "" || host != strings.ToLower(host) || n < 1 || n > 65535 {
			t.Fatal("accepted destination was not a normalized host and port")
		}
		if repeated, err := destination((&url.URL{Scheme: "tcp", Host: out}).String()); err != nil || repeated != out {
			t.Fatal("canonical destination did not round-trip")
		}
	})
}
