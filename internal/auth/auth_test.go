package auth

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/base32"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

const testToken = "synthetic-setup-token-for-local-tests"

var owner = credentials{Username: "owner", Password: "local-test-password", SetupToken: testToken}

type browser struct {
	t      *testing.T
	db     *sql.DB
	auth   *Auth
	mux    *http.ServeMux
	cookie *http.Cookie
	csrf   string
}

func testBrowser(t *testing.T) *browser {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	for _, key := range []string{"CTI_OIDC_ISSUER", "CTI_OIDC_CLIENT_SECRET", "CTI_OIDC_CLIENT_SECRET_FILE", "CTI_OIDC_GROUPS", "CTI_TRUSTED_PROXIES", "CTI_SETUP_TOKEN_FILE"} {
		t.Setenv(key, "")
	}
	t.Setenv("CTI_SETUP_TOKEN", testToken)
	b := &browser{t: t, db: db}
	b.restart()
	return b
}

func (b *browser) restart() {
	b.t.Helper()
	key := sha256.Sum256([]byte("test only"))
	a, err := New(b.db, key[:])
	if err != nil {
		b.t.Fatal(err)
	}
	b.auth = a
	b.mux = http.NewServeMux()
	a.Register(b.mux)
}

func (b *browser) request(path string, data any, want int, headers ...string) *httptest.ResponseRecorder {
	b.t.Helper()
	method := "GET"
	body := bytes.NewBuffer(nil)
	if data != nil {
		method = "POST"
		if err := json.NewEncoder(body).Encode(data); err != nil {
			b.t.Fatal(err)
		}
	}
	r := httptest.NewRequest(method, "http://localhost/api/v1/"+path, body)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-CSRF-Token", b.csrf)
	if b.cookie != nil {
		r.AddCookie(b.cookie)
	}
	for i := 0; i < len(headers); i += 2 {
		if headers[i] == "Host" {
			r.Host = headers[i+1]
		} else {
			r.Header.Set(headers[i], headers[i+1])
		}
	}
	w := httptest.NewRecorder()
	b.mux.ServeHTTP(w, r)
	if w.Code != want {
		b.t.Fatalf("%s %s got %d, want %d: %s", method, path, w.Code, want, w.Body.String())
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		b.t.Fatal("response must not be cached")
	}
	return w
}

func read[T any](t *testing.T, w *httptest.ResponseRecorder) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}
func (b *browser) signIn(path string, in credentials) *User {
	b.t.Helper()
	w := b.request(path, in, 200)
	s := read[session](b.t, w)
	b.csrf = s.CSRF
	b.cookie = w.Result().Cookies()[0]
	if s.User == nil || b.csrf == "" || !b.cookie.HttpOnly || b.cookie.SameSite != http.SameSiteLaxMode || b.cookie.Secure {
		b.t.Fatal("invalid sign-in")
	}
	return s.User
}

func TestLocalSetupSessionCSRFAndLogout(t *testing.T) {
	b := testBrowser(t)
	if !read[session](t, b.request("session", nil, 200)).Setup {
		t.Fatal("setup missing")
	}
	b.request("users", nil, 401)
	b.request("setup", owner, 403, "Host", "gateway.invalid")
	b.request("setup", owner, 403, "Origin", "https://wrong.invalid")
	b.request("setup", owner, 415, "Content-Type", "text/plain")
	in := owner
	in.SetupToken = ""
	b.request("setup", in, 403)
	in = owner
	in.Password = "short"
	b.request("setup", in, 400)
	u := b.signIn("setup", owner)
	if u.Role != "admin" {
		t.Fatal(u)
	}
	var stored []byte
	if err := b.db.QueryRow("SELECT password FROM auth_users").Scan(&stored); err != nil || bytes.Contains(stored, []byte(owner.Password)) {
		t.Fatal("invalid stored password")
	}
	b.request("setup", owner, 409)
	b.restart()
	s := read[session](t, b.request("session", nil, 200))
	if s.Setup || s.User == nil || s.User.ID != u.ID || s.CSRF != b.csrf {
		t.Fatal("session lost")
	}
	b.request("logout", struct{}{}, 403, "X-CSRF-Token", "wrong")
	b.request("logout", struct{}{}, 403, "Origin", "http://other.invalid")
	b.request("logout", struct{}{}, 200)
	b.request("users", nil, 401)
	if read[session](t, b.request("session", nil, 200)).User != nil {
		t.Fatal("still signed in")
	}
	b.request("login", in, 401)
	b.signIn("login", owner)
	if _, err := b.db.Exec("UPDATE auth_sessions SET expires=0"); err != nil {
		t.Fatal(err)
	}
	b.request("users", nil, 401)
}

func TestRolesAndRevocation(t *testing.T) {
	b := testBrowser(t)
	admin := b.signIn("setup", owner)
	b.request("users", map[string]string{"id": admin.ID, "role": "operator"}, 409)
	b.request("users", map[string]string{"role": "root", "username": "test", "password": "test-password"}, 400)
	for _, role := range []string{"operator", "viewer"} {
		other := *b
		other.cookie = nil
		in := credentials{Username: role, Password: "another-test-password"}
		body := map[string]string{"role": role, "username": in.Username, "password": in.Password}
		b.request("users", body, 200)
		b.request("users", body, 409)
		u := other.signIn("login", in)
		if u.Role != role {
			t.Fatal(u)
		}
		other.request("users", nil, 403)
		other.request("users", body, 403)
		b.request("users", map[string]string{"id": u.ID, "role": "pending"}, 200)
		if read[session](t, other.request("session", nil, 200)).User != nil {
			t.Fatal("session not revoked")
		}
		other.request("login", in, 401)
		if b.auth.Recover(in.Username, "reset-password") == nil {
			t.Fatal("unexpected recovery")
		}
	}
}

func TestTOTPAndHostRecovery(t *testing.T) {
	b := testBrowser(t)
	b.signIn("setup", owner)
	other := *b
	other.cookie = nil
	other.signIn("login", owner)
	enrollment := read[map[string]string](t, b.request("totp/start", struct{}{}, 200))
	secret, err := base32.StdEncoding.DecodeString(enrollment["secret"])
	if err != nil {
		t.Fatal(err)
	}
	uri, err := url.Parse(enrollment["url"])
	if err != nil || uri.Query().Get("secret") != enrollment["secret"] {
		t.Fatal("invalid enrollment URI")
	}
	other.request("totp/confirm", map[string]string{"code": "123456"}, 409)
	b.request("totp/confirm", map[string]string{"code": "invalid"}, 400)
	step := time.Now().Unix() / 30
	confirm := map[string]string{"code": otp(secret, step)}
	codes := read[map[string][]string](t, b.request("totp/confirm", confirm, 200))["codes"]
	if len(codes) != 10 {
		t.Fatal("missing recovery codes")
	}
	b.request("totp/start", struct{}{}, 409)
	other.request("users", nil, 401)
	var stored []byte
	if err = b.db.QueryRow("SELECT totp FROM auth_users").Scan(&stored); err != nil || bytes.Contains(stored, secret) {
		t.Fatal("unencrypted TOTP")
	}
	b.restart()
	in := owner
	b.request("login", in, 401)
	in.Code = confirm["code"]
	b.request("login", in, 401)
	in.Code = otp(secret, step+1)
	if !other.signIn("login", in).TOTP {
		t.Fatal("TOTP required")
	}
	other.request("login", in, 401)
	in.Code = codes[0]
	b.signIn("login", in)
	b.request("login", in, 401)
	other.request("users", nil, 401)
	if err = b.auth.Recover("owner", "updated-password"); err != nil {
		t.Fatal(err)
	}
	b.request("users", nil, 401)
	b.request("login", owner, 401)
	in.Password = "updated-password"
	in.Code = ""
	if b.signIn("login", in).TOTP {
		t.Fatal("TOTP retained")
	}
	var count int
	if err = b.db.QueryRow("SELECT count(*) FROM auth_audit WHERE event IN ('recover','recovery-code')").Scan(&count); err != nil || count != 2 {
		t.Fatal("incomplete audit log")
	}
}

func TestRFC6238Vector(t *testing.T) {
	if otp([]byte("12345678901234567890"), 59/30) != "287082" {
		t.Fatal("wrong OTP")
	}
}

func TestThrottleAndForwardingHeaders(t *testing.T) {
	b := testBrowser(t)
	for i := 0; i < 10; i++ {
		b.request("setup", credentials{}, 403, "X-Forwarded-For", "192.0.2."+string(rune('0'+i)))
	}
	b.request("setup", owner, 429)
	b.restart()
	w := b.request("setup", owner, 200, "X-Forwarded-Proto", "https")
	if w.Result().Cookies()[0].Secure {
		t.Fatal("trusted spoofed forwarding header")
	}
	t.Setenv("CTI_TRUSTED_PROXIES", "192.0.2.0/24")
	b.restart()
	w = b.request("login", owner, 200, "X-Forwarded-Proto", "https", "Origin", "https://localhost")
	c := w.Result().Cookies()[0]
	if !c.Secure || !strings.HasPrefix(c.Name, "__Host-") {
		t.Fatal("insecure proxy cookie")
	}
}
