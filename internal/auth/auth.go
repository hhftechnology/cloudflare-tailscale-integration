// Package auth implements the manager's local and OpenID Connect sessions.
package auth

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"time"
)

// The manager supplies a SQLite pool with a single connection. No external
// provider requests or password hashing take place inside a transaction.
const schema = `
CREATE TABLE IF NOT EXISTS auth_users (
 id TEXT PRIMARY KEY, username TEXT NOT NULL UNIQUE COLLATE NOCASE,
 issuer TEXT, subject TEXT, password BLOB, totp BLOB, last_step INTEGER DEFAULT 0,
 manual TEXT NOT NULL DEFAULT 'pending', mapped TEXT NOT NULL DEFAULT 'pending',
 UNIQUE(issuer, subject)
);
CREATE VIEW IF NOT EXISTS auth_grants AS
 SELECT id, username, issuer IS NOT NULL AS oidc, totp IS NOT NULL AS enrolled,
 CASE WHEN 'admin' IN (manual,mapped) THEN 'admin'
      WHEN 'operator' IN (manual,mapped) THEN 'operator'
      WHEN 'viewer' IN (manual,mapped) THEN 'viewer'
      ELSE 'pending' END AS role, manual, mapped, issuer, subject
 FROM auth_users;
CREATE TABLE IF NOT EXISTS auth_sessions (
 digest BLOB PRIMARY KEY, user_id TEXT NOT NULL REFERENCES auth_users(id),
 expires INTEGER NOT NULL, enrollment BLOB, enrollment_expiry INTEGER
);
CREATE INDEX IF NOT EXISTS auth_sessions_user ON auth_sessions(user_id);
CREATE TABLE IF NOT EXISTS auth_codes (
 user_id TEXT NOT NULL REFERENCES auth_users(id), digest BLOB NOT NULL,
 PRIMARY KEY(user_id,digest)
);
CREATE TABLE IF NOT EXISTS auth_flows (state BLOB PRIMARY KEY, expires INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS auth_audit (
 at INTEGER DEFAULT (unixepoch()), actor TEXT NOT NULL, event TEXT NOT NULL, target TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS auth_audit_recent ON auth_audit(at DESC);
CREATE TABLE IF NOT EXISTS auth_login_failures (slot INTEGER PRIMARY KEY, at INTEGER NOT NULL);
`

type Auth struct {
	db          *sql.DB
	key         []byte
	cipher      cipher.AEAD
	setupDigest []byte
	proxies     []netip.Prefix
	oidc        *provider
	throttles   limiter
	hashSlots   chan struct{}
}

type User struct {
	ID       string `json:"id"`
	Username string `json:"username"`
	Role     string `json:"role"`
	TOTP     bool   `json:"totp"`
	OIDC     bool   `json:"oidc"`
	Manual   string `json:"manualRole,omitempty"`
	Mapped   string `json:"groupRole,omitempty"`
	Issuer   string `json:"issuer,omitempty"`
	Subject  string `json:"subject,omitempty"`
}

type session struct {
	Setup bool   `json:"setup"`
	OIDC  bool   `json:"oidc"`
	User  *User  `json:"user,omitempty"`
	CSRF  string `json:"csrf,omitempty"`
}

func secret(name string) (string, error) {
	value := os.Getenv(name)
	if file := os.Getenv(name + "_FILE"); file != "" {
		if value != "" {
			return "", errors.New("configure only one of " + name + " or " + name + "_FILE")
		}
		data, err := os.ReadFile(file)
		if err != nil {
			return "", err
		}
		value = strings.TrimSpace(string(data))
	}
	return value, nil
}

func New(db *sql.DB, key []byte) (*Auth, error) {
	if len(key) != 32 {
		return nil, errors.New("auth requires a 32-byte key")
	}
	a := &Auth{db: db, key: append([]byte(nil), key...), hashSlots: make(chan struct{}, 2)}
	block, err := aes.NewCipher(a.mac("totp-key-v1", ""))
	if err != nil {
		return nil, err
	}
	if a.cipher, err = cipher.NewGCMWithRandomNonce(block); err != nil {
		return nil, err
	}
	for _, s := range strings.Split(os.Getenv("CTI_TRUSTED_PROXIES"), ",") {
		if strings.TrimSpace(s) == "" {
			continue
		}
		p, err := netip.ParsePrefix(strings.TrimSpace(s))
		if err != nil {
			return nil, errors.New("invalid CTI_TRUSTED_PROXIES CIDR")
		}
		a.proxies = append(a.proxies, p)
	}
	if a.oidc, err = loadProvider(); err != nil {
		return nil, err
	}
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err = tx.Exec(schema); err != nil {
		return nil, err
	}
	// Force a fresh grant on the next OIDC sign-in after a configuration change.
	if _, err = tx.Exec(`DELETE FROM auth_sessions WHERE expires<=unixepoch() OR user_id IN (SELECT id FROM auth_users WHERE issuer IS NOT NULL);
 DELETE FROM auth_flows; UPDATE auth_users SET mapped='pending' WHERE mapped<>'pending'`); err != nil {
		return nil, err
	}
	var empty bool
	if err = tx.QueryRow("SELECT NOT EXISTS(SELECT 1 FROM auth_users)").Scan(&empty); err != nil {
		return nil, err
	}
	if empty {
		setup, err := secret("CTI_SETUP_TOKEN")
		if err != nil {
			return nil, err
		}
		if len(setup) < 32 {
			return nil, errors.New("CTI_SETUP_TOKEN must be at least 32 characters for initial setup")
		}
		a.setupDigest = a.mac("setup", setup)
	}
	return a, tx.Commit()
}

func (a *Auth) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/session", a.session)
	mux.HandleFunc("POST /api/v1/setup", a.setup)
	mux.HandleFunc("POST /api/v1/login", a.login)
	mux.HandleFunc("GET /api/v1/oidc/login", a.beginOIDC)
	mux.HandleFunc("GET /api/v1/oidc/callback", a.finishOIDC)
	for path, handler := range map[string]func(http.ResponseWriter, *http.Request, *User){
		"POST /api/v1/logout":       a.logout,
		"POST /api/v1/totp/start":   a.startTOTP,
		"POST /api/v1/totp/confirm": a.confirmTOTP,
		"GET /api/v1/users":         a.users,
		"GET /api/v1/audit":         a.auditHistory,
		"POST /api/v1/users":        a.updateUser,
	} {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			u, ok := a.Authorize(w, r)
			if ok {
				handler(w, r, u)
			}
		})
	}
}

func respond(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}
func reject(w http.ResponseWriter, status int, message string) {
	respond(w, status, map[string]string{"error": message})
}
func unavailable(w http.ResponseWriter) { reject(w, 503, "Account storage unavailable") }
func decode(w http.ResponseWriter, r *http.Request, to any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	decoder.DisallowUnknownFields()
	if decoder.Decode(to) != nil || decoder.Decode(new(any)) != io.EOF {
		reject(w, 400, "Invalid request")
		return false
	}
	return true
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	rand.Read(b)
	return b
}
func token() string { return base64.RawURLEncoding.EncodeToString(randomBytes(32)) }
func (a *Auth) mac(purpose, value string) []byte {
	m := hmac.New(sha256.New, a.key)
	m.Write([]byte("cti-auth/v1/" + purpose + "\x00" + value))
	return m.Sum(nil)
}
func (a *Auth) csrf(s string) string { return base64.RawURLEncoding.EncodeToString(a.mac("csrf", s)) }

func local(host string) bool {
	host = (&url.URL{Host: host}).Hostname()
	return strings.EqualFold(host, "localhost") || net.ParseIP(host).IsLoopback()
}
func (a *Auth) trusted(r *http.Request) bool {
	addr, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	for _, p := range a.proxies {
		if p.Contains(addr.Addr().Unmap()) {
			return true
		}
	}
	return false
}
func (a *Auth) secure(r *http.Request) bool {
	return r.TLS != nil || (a.trusted(r) && r.Header.Get("X-Forwarded-Proto") == "https")
}
func (a *Auth) cookie(r *http.Request, name string) *http.Cookie {
	secure := a.secure(r)
	if secure {
		name = "__Host-" + name
	}
	return &http.Cookie{Name: name, Path: "/", HttpOnly: true, Secure: secure, SameSite: http.SameSiteLaxMode}
}
func (a *Auth) checkWrite(w http.ResponseWriter, r *http.Request) bool {
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if media != "application/json" {
		reject(w, 415, "Use application/json")
		return false
	}
	scheme := "http"
	if a.secure(r) {
		scheme = "https"
	}
	if origin := r.Header.Get("Origin"); origin != "" && !strings.EqualFold(origin, scheme+"://"+r.Host) {
		reject(w, 403, "Origin mismatch")
		return false
	}
	return true
}

func (a *Auth) sessionKey(r *http.Request) string {
	c, err := r.Cookie(a.cookie(r, "cti_session").Name)
	if err != nil {
		return ""
	}
	return c.Value
}

func (a *Auth) current(r *http.Request) (*User, error) {
	s := a.sessionKey(r)
	if s == "" {
		return nil, sql.ErrNoRows
	}
	var u User
	err := a.db.QueryRowContext(r.Context(), `SELECT id,username,role,enrolled,oidc FROM auth_grants
 JOIN auth_sessions ON user_id=id WHERE digest=? AND expires>unixepoch() AND role<>'pending'`,
		a.mac("session", s)).Scan(&u.ID, &u.Username, &u.Role, &u.TOTP, &u.OIDC)
	if err != nil {
		return nil, err
	}
	return &u, nil
}

// Authorize authenticates the session and verifies CSRF for writes. The
// resource handler remains responsible for checking the effect of an action.
func (a *Auth) Authorize(w http.ResponseWriter, r *http.Request) (*User, bool) {
	w.Header().Set("Cache-Control", "no-store")
	u, err := a.current(r)
	if errors.Is(err, sql.ErrNoRows) {
		reject(w, 401, "Sign in required")
		return nil, false
	}
	if err != nil {
		unavailable(w)
		return nil, false
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		if !a.checkWrite(w, r) {
			return nil, false
		}
		if !hmac.Equal([]byte(a.csrf(a.sessionKey(r))), []byte(r.Header.Get("X-CSRF-Token"))) {
			reject(w, 403, "Invalid CSRF token")
			return nil, false
		}
	}
	return u, true
}

func (a *Auth) session(w http.ResponseWriter, r *http.Request) {
	u, err := a.current(r)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		unavailable(w)
		return
	}
	s := session{User: u, OIDC: a.oidc != nil}
	if u != nil {
		s.CSRF = a.csrf(a.sessionKey(r))
	} else if err = a.db.QueryRow("SELECT NOT EXISTS(SELECT 1 FROM auth_users)").Scan(&s.Setup); err != nil {
		unavailable(w)
		return
	}
	respond(w, 200, s)
}

func audit(tx *sql.Tx, actor, event, target string) error {
	_, err := tx.Exec("INSERT INTO auth_audit(actor,event,target) VALUES(?,?,?)", actor, event, target)
	return err
}

// Sign-in and its security effects (code consumption, grant changes, etc.)
// commit together. Only the browser receives the raw session identifier.
func (a *Auth) signIn(w http.ResponseWriter, r *http.Request, tx *sql.Tx, u *User, expires time.Time) {
	c := a.cookie(r, "cti_session")
	c.Value = token()
	c.Expires = expires
	_, err := tx.Exec("DELETE FROM auth_sessions WHERE expires<=unixepoch() OR digest=?", a.mac("session", a.sessionKey(r)))
	if err == nil {
		_, err = tx.Exec("INSERT INTO auth_sessions(digest,user_id,expires) VALUES(?,?,?)", a.mac("session", c.Value), u.ID, expires.Unix())
	}
	if err != nil || audit(tx, u.ID, "login", u.ID) != nil || tx.Commit() != nil {
		unavailable(w)
		return
	}
	http.SetCookie(w, c)
	if u.OIDC {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	respond(w, 200, session{User: u, OIDC: a.oidc != nil, CSRF: a.csrf(c.Value)})
}

func (a *Auth) logout(w http.ResponseWriter, r *http.Request, u *User) {
	if _, err := a.db.Exec("DELETE FROM auth_sessions WHERE digest=?", a.mac("session", a.sessionKey(r))); err != nil {
		unavailable(w)
		return
	}
	c := a.cookie(r, "cti_session")
	c.MaxAge = -1
	http.SetCookie(w, c)
	respond(w, 200, struct{}{})
}
