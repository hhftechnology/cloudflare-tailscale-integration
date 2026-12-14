package advanced

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

type responseFunc func(*http.Request) (*http.Response, error)

func (f responseFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func response(status int, body string) (*http.Response, error) {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
}

type closedListener struct{ cause error }

func (l closedListener) Accept() (net.Conn, error) { return nil, l.cause }
func (l closedListener) Close() error              { return nil }
func (l closedListener) Addr() net.Addr            { return &net.UnixAddr{Name: "agent.sock", Net: "unix"} }

func TestAgentStartup(t *testing.T) {
	t.Setenv("CTI_WORKER_IMAGE", "sha256:"+strings.Repeat("1", 64))
	t.Setenv("CTI_WORKER_NETWORK", "cti-test")
	cause := errors.New("test listener closed")
	for _, tc := range []string{"serve", "invalid-installation", "missing-storage", "docker-failure", "listen-failure", "key-storage-failure"} {
		t.Run(tc, func(t *testing.T) {
			dir, control := t.TempDir(), t.TempDir()
			if tc == "missing-storage" {
				dir = filepath.Join(dir, "missing")
			}
			if tc == "key-storage-failure" {
				control = filepath.Join(control, "missing")
			}
			if tc == "invalid-installation" {
				if err := os.WriteFile(filepath.Join(dir, "installation"), []byte("invalid identity"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			socket := filepath.Join(control, "agent.sock")
			client := &http.Client{Transport: responseFunc(func(r *http.Request) (*http.Response, error) {
				if r.Method != http.MethodGet || r.URL.Path != "/version" {
					t.Errorf("unexpected Docker request: %s %s", r.Method, r.URL.Path)
				}
				if tc == "docker-failure" {
					return nil, cause
				}
				return response(200, `{"APIVersion":"1.47","MinAPIVersion":"1.44"}`)
			})}
			called := false
			err := serve(dir, socket, client, func(network, address string) (net.Listener, error) {
				called = true
				if network != "unix" || address != socket {
					t.Fatalf("unexpected listener: %s %s", network, address)
				}
				if tc == "listen-failure" {
					return nil, cause
				}
				if err := os.WriteFile(socket, nil, 0644); err != nil {
					return nil, err
				}
				return closedListener{cause}, nil
			})
			if err == nil || called != (tc == "serve" || tc == "listen-failure") {
				t.Fatalf("unexpected startup result: called=%v, err=%v", called, err)
			}
			switch tc {
			case "serve":
				for _, path := range []string{socket, filepath.Join(control, "agent.key"), filepath.Join(dir, "installation")} {
					info, err := os.Stat(path)
					if err != nil {
						t.Fatal(err)
					}
					if info.Mode().Perm() != 0600 {
						t.Fatalf("startup artifact mode: %o", info.Mode().Perm())
					}
				}
			case "invalid-installation":
				if !errors.Is(err, errOwnership) {
					t.Fatalf("invalid installation: %v", err)
				}
			case "docker-failure", "listen-failure":
				if !errors.Is(err, cause) {
					t.Fatalf("startup lost failure cause: %v", err)
				}
			case "missing-storage", "key-storage-failure":
				if !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("startup lost storage failure: %v", err)
				}
			}
		})
	}
}

func TestClientSetStatusContract(t *testing.T) {
	cause := errors.New("fixture transport closed")
	for _, tc := range []struct {
		status int
		want   error
	}{
		{204, nil}, {400, ErrInvalidSettings}, {409, errOwnership}, {403, unavailable}, {0, unavailable},
	} {
		keyPath := filepath.Join(t.TempDir(), "agent.key")
		key := strings.Repeat("x", 32)
		c := &Client{keyPath: keyPath, client: &http.Client{Transport: responseFunc(func(r *http.Request) (*http.Response, error) {
			if r.Method != http.MethodPost || r.URL.Path != "/v1/set" || r.Header.Get("Authorization") != "Bearer "+key {
				t.Errorf("unexpected Set request")
			}
			if tc.status == 0 {
				return nil, cause
			}
			return response(tc.status, "")
		})}}
		q := Request{ID: "fixture", Operation: Stop}
		if err := c.Set(t.Context(), q); !errors.Is(err, unavailable) {
			t.Fatalf("missing key returned %v", err)
		}
		if err := os.WriteFile(keyPath, []byte(key), 0600); err != nil {
			t.Fatal(err)
		}
		if err := c.Set(t.Context(), q); !errors.Is(err, tc.want) {
			t.Fatalf("HTTP %d: got %v, want %v", tc.status, err, tc.want)
		}
	}
}

func TestClientHealthResponseContract(t *testing.T) {
	keyPath := filepath.Join(t.TempDir(), "agent.key")
	key := strings.Repeat("x", 32)
	if err := os.WriteFile(keyPath, []byte(key), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		status int
		body   string
		want   string
	}{
		{200, `{"status":"healthy"}`, "healthy"},
		{200, `{"status":"unknown"}`, "unavailable"},
		{200, `{"status":"healthy","extra":true}`, "unavailable"},
		{200, `{"status":"healthy"}{}`, "unavailable"},
		{503, `{"status":"healthy"}`, "unavailable"},
		{0, "", "unavailable"},
	} {
		c := &Client{keyPath: keyPath, client: &http.Client{Transport: responseFunc(func(r *http.Request) (*http.Response, error) {
			if r.Method != http.MethodGet || r.URL.Path != "/v1/health/fixture" || r.Header.Get("Authorization") != "Bearer "+key {
				t.Errorf("unexpected Health request")
			}
			if tc.status == 0 {
				return nil, errors.New("fixture transport closed")
			}
			return response(tc.status, tc.body)
		})}}
		if got := c.Health(t.Context(), "fixture"); got.Status != tc.want {
			t.Fatalf("HTTP %d, %q: got %v, want %v", tc.status, tc.body, got, tc.want)
		}
	}
	c := &Client{keyPath: keyPath + ".missing"}
	for _, id := range []string{"", "fixture"} {
		if got := c.Health(t.Context(), id); got.Status != "unavailable" {
			t.Fatalf("missing identity or key returned %v", got)
		}
	}
}

func TestServeRejectsUnsafeRuntimeConfiguration(t *testing.T) {
	t.Setenv("CTI_WORKER_IMAGE", "sha256:"+strings.Repeat("1", 64))
	for _, n := range []string{"", "bridge", "host", "none", "default"} {
		t.Setenv("CTI_WORKER_NETWORK", n)
		err := Serve()
		if err == nil || !strings.Contains(err.Error(), "dedicated bridge") {
			t.Fatalf("expected configuration error for network %q, got %v", n, err)
		}
	}
}

func TestAgentStopsAfterDockerErrors(t *testing.T) {
	for _, tc := range []struct {
		name, method, endpoint, operation string
		fresh                             bool
	}{
		{"volume", "GET", "/volumes/", Run, true},
		{"create", "POST", "/containers/create", Run, true},
		{"bootstrap", "PUT", "/archive", Run, true},
		{"start", "POST", "/start", Run, true},
		{"stop", "POST", "/stop", Stop, false},
		{"remove", "DELETE", "/containers/", Remove, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, simulator := fixture(t)
			q := Request{ID: "fixture", Operation: Run, Settings: &Settings{Hostname: "fixture", AuthKey: testKey}}
			if !tc.fresh {
				if err := a.set(t.Context(), q); err != nil {
					t.Fatal(err)
				}
				q.Operation, q.Settings = tc.operation, nil
			}
			cause := errors.New("Docker fixture request interrupted")
			failed := false
			a.client.Transport = responseFunc(func(r *http.Request) (*http.Response, error) {
				if failed {
					t.Fatalf("Docker received another call after failure: %s %s", r.Method, r.URL.Path)
				}
				if r.Method == tc.method && strings.Contains(r.URL.Path, tc.endpoint) {
					failed = true
					return nil, cause
				}
				return simulator.RoundTrip(r)
			})
			if err := a.set(t.Context(), q); !failed || !errors.Is(err, cause) {
				t.Fatalf("failed=%v, got error %v", failed, err)
			}
		})
	}
}

func TestAgentStartupDoesNotReconcileWhenAlreadyRunning(t *testing.T) {
	t.Setenv("CTI_WORKER_IMAGE", "sha256:"+strings.Repeat("1", 64))
	t.Setenv("CTI_WORKER_NETWORK", "cti-test")
	dir := t.TempDir()
	lock, err := os.Create(filepath.Join(dir, "lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	err = serve(dir, filepath.Join(t.TempDir(), "agent.sock"), nil, nil)
	if !errors.Is(err, syscall.EWOULDBLOCK) {
		t.Fatalf("duplicate startup got %v", err)
	}
}

func TestHandlerSetResponses(t *testing.T) {
	key := strings.Repeat("p", 32)
	for _, tc := range []struct {
		err    error
		status int
	}{
		{nil, 204},
		{errOwnership, 409},
		{errors.New("fixture failure"), 503},
	} {
		h := handler(key, func(ctx context.Context, q Request) error {
			if _, ok := ctx.Deadline(); !ok || q.Operation != Stop || q.ID != "fixture" {
				t.Error("invalid request passed to Set")
			}
			return tc.err
		}, nil)
		r := httptest.NewRequest(http.MethodPost, "/v1/set", strings.NewReader(`{"ID":"fixture","Operation":"stop"}`))
		r.Header.Set("Authorization", "Bearer "+key)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.status || w.Body.Len() != 0 {
			t.Fatalf("Set response got %d with body, want %d without body", w.Code, tc.status)
		}
	}
}

func TestAgentReadinessFailures(t *testing.T) {
	a, simulator := fixture(t)
	q := Request{"owned", Run, &Settings{Hostname: "owned", AuthKey: testKey}}
	if err := a.set(t.Context(), q); err != nil {
		t.Fatal(err)
	}
	r, err := a.load(q.ID)
	if err != nil {
		t.Fatal(err)
	}
	c := simulator.containers[r.Container]
	c.State.Health.Status = "unhealthy"
	if err := a.ready(t.Context(), r); err == nil || err.Error() != "worker failed to start" {
		t.Fatalf("unhealthy worker got %v", err)
	}
	c.State.Health.Status = "starting"
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := a.ready(ctx, r); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled readiness got %v", err)
	}
	if err := a.set(ctx, q); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled Set got %v", err)
	}
	delete(simulator.containers, r.Container)
	if err := a.ready(t.Context(), r); !errors.Is(err, errMissing) {
		t.Fatalf("missing container got %v", err)
	}
}

func TestAgentClientUsesAdjacentKey(t *testing.T) {
	dir := t.TempDir()
	c := NewClient(filepath.Join(dir, "agent.sock"))
	if c.keyPath != filepath.Join(dir, "agent.key") {
		t.Fatal("control key path does not match the agent socket directory")
	}
	if !errors.Is(c.client.CheckRedirect(nil, nil), http.ErrUseLastResponse) {
		t.Fatal("agent client must not follow redirects")
	}
	if err := c.Set(t.Context(), Request{ID: "fixture", Operation: Stop}); !errors.Is(err, unavailable) {
		t.Fatalf("missing control key returned %v", err)
	}
}

func TestClientWorkerUnavailableIsActionable(t *testing.T) {
	keyPath := filepath.Join(t.TempDir(), "agent.key")
	if err := os.WriteFile(keyPath, []byte(strings.Repeat("m", 32)), 0600); err != nil {
		t.Fatal(err)
	}
	client := &Client{keyPath: keyPath, client: &http.Client{Transport: responseFunc(func(*http.Request) (*http.Response, error) {
		return response(503, "private diagnostic body")
	})}}
	err := client.Set(t.Context(), Request{ID: "fixture", Operation: Stop})
	if err == nil || !strings.Contains(err.Error(), "verify TUN support") || strings.Contains(err.Error(), "private diagnostic body") {
		t.Fatalf("worker failure not classified safely: %v", err)
	}
}
