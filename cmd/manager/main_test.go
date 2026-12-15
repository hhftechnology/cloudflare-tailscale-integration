package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hhftechnology/cloudflare-tailscale-integration/internal/manager"
)

func TestSecretSources(t *testing.T) {
	const name = "CTI_TEST_SECRET"
	t.Setenv(name, "synthetic-inline")
	t.Setenv(name+"_FILE", "")
	if secretValue, err := secret(name); secretValue != "synthetic-inline" || err != nil {
		t.Fatalf("inline secret was not read: %v", err)
	}
	path := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(path, []byte(" synthetic-file\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(name+"_FILE", path)
	if _, err := secret(name); err == nil {
		t.Fatal("accepted conflicting secret sources")
	}
	t.Setenv(name, "")
	if secretValue, err := secret(name); secretValue != "synthetic-file" || err != nil {
		t.Fatalf("file secret was not read and trimmed: %v", err)
	}
	t.Setenv(name+"_FILE", path+".missing")
	if _, err := secret(name); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected missing file error: %v", err)
	}
}

func TestHealthCommand(t *testing.T) {
	probeErr := errors.New("synthetic probe failure")
	for _, tt := range []struct {
		status int
		err    error
		want   string
	}{{200, nil, ""}, {503, nil, "unhealthy"}, {0, probeErr, probeErr.Error()}} {
		err := run(t.Context(), []string{"health"}, nil, commandIO{health: func(url string) (*http.Response, error) {
			if url != "http://127.0.0.1:8080/healthz" {
				t.Fatalf("incorrect health URL: %s", url)
			}
			if tt.err != nil {
				return nil, tt.err
			}
			return &http.Response{StatusCode: tt.status, Body: io.NopCloser(strings.NewReader(""))}, nil
		}})
		checkError(t, err, tt.want)
	}
}

func setCommandEnvironment(t *testing.T) {
	t.Helper()
	for _, name := range []string{"CTI_MASTER_KEY_FILE", "CTI_SETUP_TOKEN_FILE", "CTI_MANAGEMENT_AUTH_KEY", "CTI_MANAGEMENT_AUTH_KEY_FILE", "CTI_AGENT_SOCKET", "CTI_OIDC_ISSUER", "ENABLE_CLOUDFLARE", "ENABLE_TAILSCALE"} {
		t.Setenv(name, "")
	}
	t.Setenv("CTI_DATA_DIR", t.TempDir())
	t.Setenv("CTI_MASTER_KEY", strings.Repeat("01", 32))
	t.Setenv("CTI_SETUP_TOKEN", strings.Repeat("a", 32))
	t.Setenv("CTI_UPDATE_CHECKS", "off")
}

func checkError(t *testing.T, err error, want string) {
	t.Helper()
	if want == "" {
		if err != nil {
			t.Fatal(err)
		}
	} else if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("expected error containing %q, got %v", want, err)
	}
}

func TestStartupErrorsAreSafe(t *testing.T) {
	setCommandEnvironment(t)
	t.Setenv("CTI_DATA_DIR", "")
	t.Setenv("CTI_MASTER_KEY_FILE", "/private/synthetic")
	err := run(t.Context(), nil, nil, commandIO{})
	checkError(t, err, "set only one source")
	if got := startupFailure(err); got != "Check configuration, permissions, and port availability." {
		t.Fatalf("unexpected operator message %q", got)
	}
	t.Setenv("CTI_MASTER_KEY_FILE", "")
	t.Setenv("CTI_MASTER_KEY", "")
	t.Setenv("ENABLE_TAILSCALE", "true")
	err = run(t.Context(), nil, nil, commandIO{})
	checkError(t, err, "migration required:")
	if got := startupFailure(err); !strings.Contains(got, "separate manager") {
		t.Fatalf("unexpected migration message: %q", got)
	}
	t.Setenv("ENABLE_TAILSCALE", "")
	t.Setenv("CTI_MASTER_KEY", "wrong")
	err = run(t.Context(), nil, nil, commandIO{})
	checkError(t, err, "must contain a 32-byte hex key")
	if startupFailure(err) != err.Error() {
		t.Fatal("lost actionable key error")
	}
	t.Setenv("CTI_MASTER_KEY", strings.Repeat("01", 32))
	badDir := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(badDir, nil, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CTI_DATA_DIR", badDir)
	checkError(t, run(t.Context(), nil, nil, commandIO{}), "mkdir")
	if got := startupFailure(errors.New("unhealthy")); got != "unhealthy" {
		t.Fatalf("incorrect health diagnostic %q", got)
	}
}

func TestRecoveryCommand(t *testing.T) {
	setCommandEnvironment(t)
	err := run(t.Context(), []string{"recover"}, nil, commandIO{})
	checkError(t, err, "usage:")
	if startupFailure(err) != err.Error() {
		t.Fatal("lost recovery usage")
	}
	args := []string{"recover", "owner"}
	if err := run(t.Context(), args, strings.NewReader(""), commandIO{}); !errors.Is(err, io.EOF) {
		t.Fatalf("empty stdin should fail with EOF: %v", err)
	}
	checkError(t, run(t.Context(), args, strings.NewReader("synthetic-long-pass\n"), commandIO{}), "local Admin not found")
}

func TestServedDashboardAndManagementBoundary(t *testing.T) {
	setCommandEnvironment(t)
	t.Setenv("CTI_MANAGEMENT_AUTH_KEY", "synthetic-identity-key")
	remote := make(chan http.Handler, 1)
	command := commandIO{
		shutdown: shutdownContext,
		serveManagement: func(_ *manager.Runtime, _ context.Context, h http.Handler, key string) error {
			if key != "synthetic-identity-key" {
				t.Error("unexpected management identity input")
			}
			remote <- h
			return errors.New("synthetic unavailable identity")
		},
		listen: func(srv *http.Server) error {
			probe := func(h http.Handler, path string) *httptest.ResponseRecorder {
				w := httptest.NewRecorder()
				h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
				return w
			}
			require := func(path string, code int, cache string) {
				t.Helper()
				w := probe(srv.Handler, path)
				if (code != 0 && w.Code != code) || w.Header().Get("Cache-Control") != cache {
					t.Errorf("unexpected response for %s: %d %q", path, w.Code, w.Header().Get("Cache-Control"))
				}
				if !strings.Contains(w.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") || w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("Referrer-Policy") != "no-referrer" {
					t.Errorf("missing protection headers for %s", path)
				}
			}
			require("/healthz", 200, "")
			require("/private/file", 404, "")
			if _, err := static.ReadFile("public/favicon.svg"); err == nil {
				require("/favicon.svg", 200, "no-store")
			} else {
				require("/favicon.svg", 404, "")
			}
			assets, err := static.ReadDir("public/assets")
			if err == nil && len(assets) > 0 {
				require("/assets/"+assets[0].Name(), 200, "public, max-age=31536000, immutable")
			} else {
				require("/assets/missing.js", 404, "")
			}
			setup := func(h http.Handler) int {
				body := `{"username":"owner","password":"synthetic-long-password","setupToken":"` + strings.Repeat("a", 32) + `"}`
				req := httptest.NewRequest(http.MethodPost, "http://localhost/api/v1/setup", strings.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				w := httptest.NewRecorder()
				h.ServeHTTP(w, req)
				return w.Code
			}
			h := <-remote
			if setup(h) != http.StatusNotFound || probe(h, "/healthz").Code != http.StatusOK {
				t.Error("remote handler must hide first-run setup but serve the dashboard")
			}
			if code := setup(srv.Handler); code != http.StatusOK {
				t.Errorf("local first-run setup failed: HTTP %d", code)
			}
			return http.ErrServerClosed
		},
	}
	checkError(t, run(t.Context(), nil, nil, command), "")
	checkError(t, run(t.Context(), []string{"recover", "owner"}, strings.NewReader("synthetic-new-password\n"), commandIO{}), "")

	t.Setenv("CTI_MANAGEMENT_AUTH_KEY_FILE", "synthetic-conflict")
	checkError(t, run(t.Context(), nil, nil, command), "set only one source")
	t.Setenv("CTI_MANAGEMENT_AUTH_KEY_FILE", "")
	t.Setenv("CTI_MANAGEMENT_AUTH_KEY", "")
	listenErr := errors.New("synthetic listen failure")
	if err := run(t.Context(), nil, nil, commandIO{listen: func(*http.Server) error { return listenErr }}); !errors.Is(err, listenErr) {
		t.Fatalf("lost listener failure: %v", err)
	}
}
