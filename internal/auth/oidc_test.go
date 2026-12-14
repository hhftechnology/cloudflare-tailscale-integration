package auth

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"
)

type issuer struct {
	mu         sync.Mutex
	key        *rsa.PrivateKey
	invalidKey *rsa.PrivateKey
	endpoint   *httptest.Server
	code       string
	nonce      string
	challenge  string
	subject    string
	groups     []string
	invalid    string
}

func testKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func testIssuer(t *testing.T, b *browser) *issuer {
	t.Helper()
	p := &issuer{key: testKey(t), invalidKey: testKey(t)}
	p.endpoint = httptest.NewServer(p)
	t.Cleanup(p.endpoint.Close)
	t.Setenv("CTI_OIDC_ISSUER", p.endpoint.URL)
	t.Setenv("CTI_OIDC_CLIENT_ID", "manager")
	t.Setenv("CTI_OIDC_CLIENT_SECRET", "test-client-secret")
	t.Setenv("CTI_OIDC_REDIRECT_URL", "http://localhost/api/v1/oidc/callback")
	t.Setenv("CTI_OIDC_GROUPS", `{"ops":"operator","readers":"viewer"}`)
	b.restart()
	return p
}

func (p *issuer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	origin := "http://" + r.Host
	enc := base64.RawURLEncoding.EncodeToString
	switch r.URL.Path {
	case "/.well-known/openid-configuration":
		respond(w, 200, map[string]string{"issuer": origin, "authorization_endpoint": origin + "/authorize", "token_endpoint": origin + "/token", "jwks_uri": origin + "/keys"})
	case "/keys":
		key := map[string]string{"kty": "RSA", "use": "sig", "kid": "rsa", "alg": "RS256", "n": enc(p.key.N.Bytes()), "e": enc([]byte{1, 0, 1})}
		respond(w, 200, map[string]any{"keys": []any{key}})
	case "/token":
		id, secret, ok := r.BasicAuth()
		verifier := r.FormValue("code_verifier")
		challenge := sha256.Sum256([]byte(verifier))
		if !ok || id != "manager" || secret != "test-client-secret" || verifier == "" || enc(challenge[:]) != p.challenge || p.code == "" || p.code != r.FormValue("code") {
			reject(w, 400, "Invalid code exchange")
			return
		}
		p.code = ""
		claims := map[string]any{"iss": origin, "aud": "manager", "sub": p.subject, "groups": p.groups, "email": "owner@example.invalid", "preferred_username": "owner", "nonce": p.nonce, "iat": time.Now().Unix(), "exp": time.Now().Add(2 * time.Hour).Unix()}
		key := p.key
		switch p.invalid {
		case "signature":
			key = p.invalidKey
		case "exp":
			claims["exp"] = time.Now().Add(-time.Hour).Unix()
		case "sub":
			claims["sub"] = ""
		case "": // unmodified claims
		default:
			claims[p.invalid] = "incorrect"
		}
		payload, _ := json.Marshal(claims)
		jwt := enc([]byte(`{"alg":"RS256","kid":"rsa"}`)) + "." + enc(payload)
		digest := sha256.Sum256([]byte(jwt))
		signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
		if err != nil {
			w.WriteHeader(500)
			return
		}
		respond(w, 200, map[string]string{"token_type": "Bearer", "access_token": "test-access", "id_token": jwt + "." + enc(signature)})
	default:
		w.WriteHeader(404)
	}
}

// Act as a browser after successful consent without navigating off loopback.
func (p *issuer) start(t *testing.T, b *browser, subject, invalid string, groups ...string) string {
	t.Helper()
	w := b.request("oidc/login", nil, 302)
	dest, err := url.Parse(w.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	q := dest.Query()
	if dest.Path != "/authorize" || q.Get("response_type") != "code" || q.Get("nonce") == "" || q.Get("state") == "" ||
		q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" {
		t.Fatal("incomplete request")
	}
	b.cookie = w.Result().Cookies()[0]
	p.mu.Lock()
	defer p.mu.Unlock()
	p.code = token()
	p.challenge = q.Get("code_challenge")
	p.nonce = q.Get("nonce")
	p.subject = subject
	p.invalid = invalid
	p.groups = groups
	return "oidc/callback?code=" + p.code + "&state=" + q.Get("state")
}

func (p *issuer) signIn(t *testing.T, b *browser, want int, subject string, groups ...string) {
	t.Helper()
	path := p.start(t, b, subject, "", groups...)
	w := b.request(path, nil, want)
	if want != 303 {
		return
	}
	for _, cookie := range w.Result().Cookies() {
		if cookie.Name == "cti_session" {
			b.cookie = cookie
		}
	}
	if b.cookie.Name != "cti_session" || time.Until(b.cookie.Expires) > time.Hour {
		t.Fatal("invalid OIDC session lifetime")
	}
}

func TestOIDCGrantLifecycleAndOutage(t *testing.T) {
	admin := testBrowser(t)
	p := testIssuer(t, admin)
	admin.request("oidc/login", nil, 403)
	admin.signIn("setup", owner)
	remote := *admin
	remote.cookie = nil
	p.signIn(t, &remote, 403, "one", "unmapped")
	list := read[map[string][]User](t, admin.request("users", nil, 200))["users"]
	if len(list) != 2 {
		t.Fatal(list)
	}
	var pending User
	for _, u := range list {
		if u.OIDC {
			pending = u
		}
	}
	if pending.Subject != "one" || pending.Issuer != p.endpoint.URL || pending.Role != "pending" || pending.Username == "owner" {
		t.Fatal(pending)
	}
	admin.request("users", map[string]string{"id": pending.ID, "role": "viewer", "password": "invalid-change"}, 400)
	admin.request("users", map[string]string{"id": pending.ID, "role": "viewer"}, 200)
	p.signIn(t, &remote, 303, "one")
	s := read[session](t, remote.request("session", nil, 200))
	if s.User == nil || s.User.ID != pending.ID || s.User.Role != "viewer" {
		t.Fatal("manual approval not applied")
	}
	p.signIn(t, &remote, 303, "one", "ops", "readers")
	s = read[session](t, remote.request("session", nil, 200))
	if s.User == nil || s.User.Role != "operator" {
		t.Fatal("missing group mapping")
	}
	old := remote
	replacement := testKey(t)
	p.mu.Lock()
	p.key = replacement
	p.mu.Unlock()
	p.signIn(t, &remote, 303, "one")
	if read[session](t, old.request("session", nil, 200)).User != nil {
		t.Fatal("stale group session")
	}
	s = read[session](t, remote.request("session", nil, 200))
	if s.User == nil || s.User.Role != "viewer" {
		t.Fatal("manual grant lost after rotation")
	}
	p.signIn(t, &remote, 403, "two") // same provider and email, different subject
	p.signIn(t, &remote, 303, "two", "ops")
	old = remote
	p.signIn(t, &remote, 403, "two")
	if read[session](t, old.request("session", nil, 200)).User != nil {
		t.Fatal("unmapped user kept access")
	}
	p.endpoint.Close()
	admin.restart()
	admin.request("oidc/login", nil, 503)
	admin.signIn("login", owner)
}

func TestOIDCValidation(t *testing.T) {
	b := testBrowser(t)
	p := testIssuer(t, b)
	b.signIn("setup", owner)
	path := p.start(t, b, "test", "", "ops")
	b.request(path+"wrong", nil, 401)
	b.request(path, nil, 303)
	b.request(path, nil, 401)
	for _, field := range []string{"nonce", "iss", "aud", "signature", "exp", "sub", "azp"} {
		t.Run(field, func(t *testing.T) {
			other := *b
			other.t = t
			path := p.start(t, &other, "other", field, "ops")
			other.request(path, nil, 401)
		})
	}
	var count int
	if err := b.db.QueryRow("SELECT count(*) FROM auth_users WHERE issuer IS NOT NULL").Scan(&count); err != nil || count != 1 {
		t.Fatal("invalid token created user")
	}
}
