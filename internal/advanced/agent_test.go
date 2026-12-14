package advanced

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testKey = "synthetic-enrollment-key"

// Simulate the Docker endpoints on the same binary protocol as the agent.
type simulation struct {
	t                      *testing.T
	containers             map[string]*container
	volumes                map[string]map[string]any
	starts, stops, creates int
	loseCreate             bool
}

func (s *simulation) RoundTrip(req *http.Request) (*http.Response, error) {
	t := s.t
	t.Helper()
	path := strings.TrimPrefix(req.URL.Path, "/v1.47/")
	w := httptest.NewRecorder()
	out := json.NewEncoder(w)
	switch {
	case req.Method == "POST" && path == "volumes/create":
		var v map[string]any
		if err := json.NewDecoder(req.Body).Decode(&v); err != nil {
			t.Fatal(err)
		}
		s.volumes[v["Name"].(string)] = v
		out.Encode(v)
	case req.Method == "GET" && strings.HasPrefix(path, "volumes/"):
		if v := s.volumes[strings.TrimPrefix(path, "volumes/")]; v != nil {
			out.Encode(v)
		} else {
			w.WriteHeader(404)
		}
	case req.Method == "POST" && path == "containers/create":
		s.creates++
		b, err := io.ReadAll(req.Body)
		if err != nil || bytes.Contains(b, []byte(testKey)) {
			t.Fatal("invalid create or secret in Docker metadata")
		}
		c := &container{ID: fmt.Sprintf("%064x", s.creates), Name: "/" + req.URL.Query().Get("name")}
		if err := json.Unmarshal(b, c); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, &c.Config); err != nil {
			t.Fatal(err)
		}
		m := c.HostConfig.Mounts[0]
		c.Mounts = append(c.Mounts, struct {
			Type, Name, Destination string
			RW                      bool
		}{m.Type, m.Source, m.Target, true})
		s.containers[c.ID] = c
		if s.loseCreate {
			s.loseCreate = false
			return nil, io.ErrUnexpectedEOF
		}
		out.Encode(map[string]string{"Id": c.ID})
	case strings.HasPrefix(path, "containers/"):
		id, action, _ := strings.Cut(strings.TrimPrefix(path, "containers/"), "/")
		c := s.containers[id]
		if action == "json" && req.Method == "GET" {
			for _, other := range s.containers {
				if other.Name == "/"+id {
					c = other
				}
			}
			if c == nil {
				w.WriteHeader(404)
			} else {
				out.Encode(c)
			}
			break
		}
		if c == nil {
			t.Fatalf("operation on unknown container %s", id)
		}
		switch req.Method + " " + action {
		case "PUT archive":
			tr := tar.NewReader(req.Body)
			h, err := tr.Next()
			if err != nil || c.State.Running || h.Name != "launch.json" || h.Mode != 0600 || req.URL.Query().Get("path") != "/state" {
				t.Fatal("unsafe bootstrap")
			}
			var launch Launch
			if json.NewDecoder(tr).Decode(&launch) != nil || launch.AuthKey != testKey || !launch.Valid() {
				t.Fatal("invalid launch")
			}
		case "POST start":
			s.starts++
			c.State.Running = true
			c.State.Health.Status = "healthy"
		case "POST stop":
			s.stops++
			c.State.Running = false
		case "DELETE ":
			if c.State.Running {
				t.Fatal("deleting a running worker")
			}
			delete(s.containers, id)
		default:
			t.Fatal(req.Method, path)
		}
	default:
		t.Fatal(req.Method, path)
	}
	return w.Result(), nil
}

func fixture(t *testing.T) (*agent, *simulation) {
	s := &simulation{t: t, containers: map[string]*container{}, volumes: map[string]map[string]any{}}
	a := &agent{engine: engine{client: &http.Client{Transport: s}, api: "/v1.47"}, dir: t.TempDir(), installation: "local", network: "isolated", image: "sha256:" + strings.Repeat("a", 64)}
	return a, s
}

func TestLifecycle(t *testing.T) {
	a, s := fixture(t)
	q := Request{"a", Run, &Settings{Hostname: "alpha", AuthKey: testKey, SSH: true, Routes: []Route{{443, "app:80"}}}}
	set := func(q Request) {
		t.Helper()
		if err := a.set(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	load := func(id string) record {
		t.Helper()
		r, err := a.load(id)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	set(q)
	set(q)
	if s.starts != 1 {
		t.Fatal("non-idempotent start")
	}
	first := load("a")
	if len(first.limits().Devices) != 0 {
		t.Fatal("SSH worker granted TUN")
	}
	b, err := os.ReadFile(filepath.Join(a.dir, "a.json"))
	if err != nil || bytes.Contains(b, []byte(testKey)) {
		t.Fatal("secret in registry")
	}
	set(Request{"b", Run, &Settings{Hostname: "beta", AuthKey: testKey, ExitNode: true, AcceptRoutes: true, AcceptDNS: true, AdvertiseRoutes: "10.42.0.0/16"}})
	second := load("b")
	if first.Volume == second.Volume || second.Container == first.Container || len(second.limits().Devices) != 1 || second.limits().Sysctls["net.ipv4.ip_forward"] != "1" {
		t.Fatal("workers not isolated")
	}
	q.Operation = Restart
	set(q)
	if load("a") != first || s.stops != 1 || s.starts != 3 {
		t.Fatal("restart changed identity")
	}
	set(Request{"a", Stop, nil})
	if s.containers[first.Container].State.Running || load("a") != first {
		t.Fatal("stop lost state")
	}
	q.Operation = Run
	q.Settings.AcceptRoutes = true
	set(q)
	current := load("a")
	if current.Volume != first.Volume || current.Container == first.Container {
		t.Fatal("configuration did not replace container while retaining identity")
	}
	set(Request{"a", Remove, nil})
	set(Request{"a", Remove, nil})
	if len(s.containers) != 1 || !s.containers[second.Container].State.Running || len(s.volumes) != 2 {
		t.Fatal("deletion changed unrelated resources")
	}
	set(q)
	if load("a").Volume == first.Volume {
		t.Fatal("reused deleted identity")
	}
}

func TestInterruptedCreationAndOwnership(t *testing.T) {
	a, s := fixture(t)
	s.loseCreate = true
	q := Request{"a", Run, &Settings{Hostname: "alpha", AuthKey: testKey}}
	if a.set(t.Context(), q) == nil {
		t.Fatal("lost response should fail")
	}
	if err := a.set(t.Context(), q); err != nil || s.creates != 1 {
		t.Fatalf("recover: %v, creates %d", err, s.creates)
	}
	r, err := a.load("a")
	if err != nil {
		t.Fatal(err)
	}
	c := s.containers[r.Container]
	for _, change := range []func(*container){
		func(c *container) { c.ID = strings.Repeat("f", 64) },
		func(c *container) { c.HostConfig.Privileged = true },
		func(c *container) { c.HostConfig.Binds = []string{"/:/host"} },
		func(c *container) { c.Config.Entrypoint = []string{"/bin/sh"} },
		func(c *container) { c.HostConfig.NetworkMode = "host" },
		func(c *container) { c.HostConfig.CapAdd = []string{"SYS_ADMIN"} },
	} {
		bad := *c
		change(&bad)
		s.containers[r.Container] = &bad
		if err := a.set(t.Context(), Request{"a", Remove, nil}); !errors.Is(err, errOwnership) || s.stops != 0 {
			t.Fatalf("acted on foreign resource: %v", err)
		}
	}
	s.containers[r.Container] = c
	s.volumes[r.volume()]["Options"] = map[string]string{"device": "/"}
	if err := a.set(t.Context(), Request{"a", Stop, nil}); !errors.Is(err, errOwnership) || s.stops != 0 {
		t.Fatal("accepted changed volume")
	}
}

func TestControlBoundary(t *testing.T) {
	called := 0
	key := strings.Repeat("x", 40)
	h := handler(key, func(context.Context, Request) error { called++; return nil }, nil)
	for _, body := range []string{
		`{"ID":"../host","Operation":"remove"}`,
		`{"ID":"a","Operation":"exec"}`,
		`{"ID":"a","Operation":"stop","Binds":["/:/host"]}`,
		`{"ID":"a","Operation":"run","Settings":{"Hostname":"node","Image":"other"}}`,
		`{"ID":"a","Operation":"run","Settings":{"Hostname":"node","AdvertiseRoutes":"0.0.0.0/0"}}`,
		`{"ID":"a","Operation":"run","Settings":{"Hostname":"node","Routes":[{"Port":1,"Target":"unix:/host"}]}}`,
		`{"ID":"a","Operation":"run","Settings":{"Hostname":"node","Routes":[{"Port":1,"Target":"127.0.0.1:22"}]}}`,
		`{"ID":"a","Operation":"stop"}{}`,
	} {
		req := httptest.NewRequest("POST", "/v1/set", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+key)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != 400 || called != 0 {
			t.Fatalf("accepted %s", body)
		}
	}
	req := httptest.NewRequest("POST", "/v1/set", strings.NewReader(`{"ID":"a","Operation":"stop"}`))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 403 || called != 0 {
		t.Fatal("missing authorization accepted")
	}
}

func TestUnixSocket(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "agent.sock")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	key := strings.Repeat("k", 40)
	srv := http.Server{Handler: handler(key, func(_ context.Context, q Request) error {
		if q.ID == "known" {
			return nil
		}
		return errOwnership
	}, nil)}
	go srv.Serve(l)
	defer srv.Close()
	c := NewClient(path)
	q := Request{"known", Stop, nil}
	if err = c.Set(t.Context(), q); !errors.Is(err, unavailable) {
		t.Fatal("missing key accepted")
	}
	if err = os.WriteFile(c.keyPath, []byte(key), 0600); err != nil {
		t.Fatal(err)
	}
	if err = c.Set(t.Context(), q); err != nil {
		t.Fatal(err)
	}
	q.ID = "other"
	if err = c.Set(t.Context(), q); !errors.Is(err, errOwnership) {
		t.Fatal("missing ownership response")
	}
	q.Operation = "unknown"
	if err = c.Set(t.Context(), q); !errors.Is(err, ErrInvalidSettings) {
		t.Fatalf("bad request was not classified as invalid settings: %v", err)
	}
}
