package advanced

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWorkerHealthRequiresAgentAuthAndExactOwnership(t *testing.T) {
	a, simulator := fixture(t)
	q := Request{"owned", Run, &Settings{Hostname: "owned", AuthKey: testKey}}
	if err := a.set(t.Context(), q); err != nil {
		t.Fatal(err)
	}
	saved, err := a.load(q.ID)
	if err != nil {
		t.Fatal(err)
	}
	key := strings.Repeat("synthetic-agent-key-", 3)
	h := handler(key, a.set, a.health)
	get := func(path, token string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	for _, tc := range []struct {
		path, token string
		code        int
		body        string
	}{
		{"/v1/health/owned", "", 403, ""},
		{"/v1/health/owned?tail=500", key, 400, ""},
		{"/v1/health/absent", key, 200, "{\"status\":\"missing\"}\n"},
		{"/v1/health/owned", key, 200, "{\"status\":\"healthy\"}\n"},
	} {
		if w := get(tc.path, tc.token); w.Code != tc.code || w.Body.String() != tc.body {
			t.Fatalf("health %s: status %d body %q", tc.path, w.Code, w.Body.String())
		}
	}
	// The Docker metadata must match the nonce-bound local ownership record.
	simulator.containers[saved.Container].Config.Labels["cti.worker"] = "other"
	if w := get("/v1/health/owned", key); w.Code != 503 || w.Body.Len() != 0 {
		t.Fatalf("read health without ownership: status %d", w.Code)
	}
}

func TestAgentHealthUsesContainerState(t *testing.T) {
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
	for _, tc := range []struct {
		running      bool
		health, want string
	}{
		{false, "", "stopped"},
		{true, "", "running"},
		{true, "starting", "starting"},
		{true, "unhealthy", "unhealthy"},
		{true, "unknown", "unavailable"},
	} {
		c.State.Running, c.State.Health.Status = tc.running, tc.health
		got, err := a.health(t.Context(), q.ID)
		if err != nil || got.Status != tc.want {
			t.Fatalf("got %+v, %v; want %s", got, err, tc.want)
		}
	}
	delete(simulator.containers, r.Container)
	if got, err := a.health(t.Context(), q.ID); err != nil || got.Status != "missing" {
		t.Fatalf("missing container: %+v, %v", got, err)
	}
}
