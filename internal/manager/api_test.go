package manager

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hhftechnology/cloudflare-tailscale-integration/internal/auth"
)

func TestDashboardFlow(t *testing.T) {
	t.Setenv("CTI_SETUP_TOKEN", strings.Repeat("z", 36))
	t.Setenv("CTI_DATA_DIR", t.TempDir())
	s, err := Open(t.TempDir(), make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var cookie *http.Cookie
	var csrf string
	call := func(method, path string, data any, want int) map[string]any {
		t.Helper()
		b, _ := json.Marshal(data)
		req := httptest.NewRequest(method, "http://localhost/api/v1/"+path, strings.NewReader(string(b)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CSRF-Token", csrf)
		if cookie != nil {
			req.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		s.Handler.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s: expected %d got %d %s", path, want, w.Code, w.Body.String())
		}
		if cs := w.Result().Cookies(); len(cs) > 0 {
			cookie = cs[0]
		}
		v := map[string]any{}
		if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(w.Body.String(), "synthetic-secret") {
			t.Fatal("exposed private credential")
		}
		return v
	}
	call("GET", "state", nil, 401)
	ses := call("POST", "setup", map[string]string{"username": "owner", "password": "password123456", "setupToken": strings.Repeat("z", 36)}, 200)
	c := sample()
	c.Version = 0
	c.Connectors[0].Enabled = false
	c.Connectors[1].Enabled = false
	c.Connectors[0].AuthKey = "synthetic-secret"
	call("POST", "draft", c, 403)
	csrf = ses["csrf"].(string)
	id := call("POST", "draft", c, 200)["id"].(string)
	if len(call("GET", "state", nil, 200)["services"].([]any)) != 0 {
		t.Fatal("draft is live")
	}
	path := "drafts/" + id + "/"
	preview := call("POST", path+"preview", nil, 200)
	call("POST", path+"apply", map[string]any{"reviewId": "invalid"}, 409)
	operation := map[string]any{"reviewId": preview["reviewId"]}
	res := call("POST", path+"apply", operation, 200)
	for i := 0; i < 50; i++ {
		st := call("GET", "state", nil, 200)
		if st["version"] == float64(1) && len(st["routes"].([]any)) == 2 && st["operations"].([]any)[0].(map[string]any)["status"] == "success" {
			break
		}
		if i == 49 {
			t.Fatal("apply lost")
		}
		time.Sleep(time.Millisecond * 10)
	}
	if dup := call("POST", path+"apply", operation, 200); dup["id"] != res["id"] {
		t.Fatal("not idempotent")
	}
	call("POST", "draft", c, 409)
}

func TestStopConnectorWithLegacyNilPausedMap(t *testing.T) {
	t.Setenv("CTI_SETUP_TOKEN", strings.Repeat("z", 36))
	s, err := Open(t.TempDir(), make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	c := empty()
	c.Connectors = []Connector{{ID: "test", Name: "Test", Kind: "tailscale", Hostname: "test"}}
	if err := s.save(&system{Current: c}); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "http://localhost/api/v1/connectors/test/stop", nil)
	req.SetPathValue("id", "test")
	if _, err := s.dispatch(req, &auth.User{Role: "admin"}, "stop"); err != nil {
		t.Fatal(err)
	}
	var st system
	if err := s.get("state", &st); err != nil || !st.Paused["test"] {
		t.Fatalf("pause was not saved: %v", err)
	}
}

func TestDraftOwnershipAndConnectorActionConflicts(t *testing.T) {
	t.Setenv("CTI_SETUP_TOKEN", strings.Repeat("z", 36))
	s, err := Open(t.TempDir(), make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	current := sample()
	current.Version = 1
	current.Connectors[0].Enabled = false
	draft := current
	draft.ID = "draft"
	st := system{Current: current, Draft: &draft, Owner: "owner"}
	if err := s.save(&st); err != nil {
		t.Fatal(err)
	}
	admin := &auth.User{ID: "admin", Role: "admin"}
	owner := &auth.User{ID: "owner", Role: "operator"}
	viewer := &auth.User{ID: "reader", Role: "viewer"}
	call := func(u *auth.User, id, action string) (any, error) {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/"+action, nil)
		r.SetPathValue("id", id)
		return s.dispatch(r, u, action)
	}
	for _, u := range []*auth.User{owner, viewer, admin} {
		got, err := call(u, "", "state")
		if err != nil {
			t.Fatal(err)
		}
		_, hasDraft := got.(reply)["draft"]
		if hasDraft != (u != viewer) {
			t.Fatalf("%s: draft visibility %t", u.Role, hasDraft)
		}
	}
	id := current.Connectors[0].ID
	for _, tc := range []struct {
		u      *auth.User
		id     string
		action string
		want   string
	}{
		{viewer, id, "stop", denied.Error()},
		{admin, id, "start", "Enable this connector"},
		{admin, id, "restart", "Start the connector"},
		{admin, "stale", "discard", "Draft expired"},
		{admin, id, "retry", "Only the latest incomplete operation"},
		{admin, "missing", "logs", missing.Error()},
	} {
		if _, err := call(tc.u, tc.id, tc.action); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s %s: got %v, want %q", tc.u.Role, tc.action, err, tc.want)
		}
	}
	if _, err := call(admin, draft.ID, "discard"); err != nil {
		t.Fatal(err)
	}
	got, err := call(owner, "", "state")
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := got.(reply)["draft"]; exists {
		t.Fatal("discarded draft returned as active")
	}
}
