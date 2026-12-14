package auth

import (
	"bytes"
	"crypto/hmac"
	"database/sql"
	"errors"
	"net"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/argon2"
)

type limiter struct {
	mu      sync.Mutex
	buckets map[string]attempts
}
type attempts struct {
	n     int
	until time.Time
}

// Bound both the number of attempt buckets and concurrent memory-hard hashes.
func (l *limiter) allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.buckets == nil {
		l.buckets = make(map[string]attempts)
	}
	now := time.Now()
	b := l.buckets[key]
	if now.After(b.until) {
		if len(l.buckets) >= 4096 {
			for k, old := range l.buckets {
				if now.After(old.until) {
					delete(l.buckets, k)
				}
			}
			if len(l.buckets) >= 4096 {
				return false
			}
		}
		b = attempts{until: now.Add(time.Minute)}
	}
	if b.n >= 10 {
		return false
	}
	b.n++
	l.buckets[key] = b
	return true
}

func (a *Auth) allow(w http.ResponseWriter, r *http.Request) bool {
	ip, _, _ := net.SplitHostPort(r.RemoteAddr)
	if a.trusted(r) {
		// Use only the address appended by the immediate trusted hop.
		chain := strings.Split(r.Header.Get("X-Forwarded-For"), ",")
		if client := net.ParseIP(strings.TrimSpace(chain[len(chain)-1])); client != nil {
			ip = client.String()
		}
	}
	if a.throttles.allow(ip + " " + r.URL.Path) {
		return true
	}
	w.Header().Set("Retry-After", "60")
	reject(w, 429, "Too many attempts. Try again in one minute.")
	return false
}

type credentials struct {
	Username   string `json:"username"`
	Password   string `json:"password"`
	Code       string `json:"code"`
	SetupToken string `json:"setupToken"`
}

var usernamePattern = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,64}$`)

func passwordOK(s string) bool { return len(s) >= 12 && len(s) <= 128 && strings.TrimSpace(s) != "" }

const passwordMessage = "Use a password of 12 to 128 bytes"

// v1 stores a version byte, 128-bit random salt and 256-bit Argon2id tag.
func (a *Auth) derive(password string, salt []byte) []byte {
	a.hashSlots <- struct{}{}
	defer func() { <-a.hashSlots }()
	return argon2.IDKey([]byte(password), salt, 2, 64*1024, 2, 32)
}
func (a *Auth) hash(password string) []byte {
	salt := randomBytes(16)
	return bytes.Join([][]byte{{1}, salt, a.derive(password, salt)}, nil)
}
func (a *Auth) verify(password string, encoded []byte) bool {
	if len(encoded) != 49 || encoded[0] != 1 {
		a.derive(password, randomBytes(16))
		return false
	}
	return hmac.Equal(encoded[17:], a.derive(password, encoded[1:17]))
}

func (a *Auth) setup(w http.ResponseWriter, r *http.Request) {
	if !a.checkWrite(w, r) || !a.allow(w, r) {
		return
	}
	var in credentials
	if !decode(w, r, &in) {
		return
	}
	if !local(r.Host) || !hmac.Equal(a.mac("setup", in.SetupToken), a.setupDigest) {
		reject(w, 403, "Use localhost and the host setup token")
		return
	}
	if !usernamePattern.MatchString(in.Username) {
		reject(w, 400, "Invalid username")
		return
	}
	if !passwordOK(in.Password) {
		reject(w, 400, passwordMessage)
		return
	}
	hash := a.hash(in.Password)
	u := &User{ID: token(), Username: in.Username, Role: "admin"}
	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		unavailable(w)
		return
	}
	defer tx.Rollback()
	result, err := tx.Exec(`INSERT INTO auth_users(id,username,password,manual)
 SELECT ?,?,?,'admin' WHERE NOT EXISTS(SELECT 1 FROM auth_users)`, u.ID, u.Username, hash)
	if err != nil {
		unavailable(w)
		return
	}
	if n, _ := result.RowsAffected(); n != 1 {
		reject(w, 409, "Setup already complete")
		return
	}
	if audit(tx, "host", "setup", u.ID) != nil {
		unavailable(w)
		return
	}
	a.signIn(w, r, tx, u, time.Now().Add(12*time.Hour))
}

func (a *Auth) login(w http.ResponseWriter, r *http.Request) {
	if !a.checkWrite(w, r) || !a.allow(w, r) {
		return
	}
	var in credentials
	if !decode(w, r, &in) {
		return
	}
	failed := false
	badLogin := func() {
		failed = true
		reject(w, 401, "Check your username, password and verification code")
	}
	// The login transaction must roll back before recording a rejected login:
	// this database pool has one connection.
	defer func() {
		if failed {
			a.recordLoginFailure(r.Context())
		}
	}()
	var hash []byte
	err := a.db.QueryRowContext(r.Context(), "SELECT password FROM auth_users WHERE username=? AND issuer IS NULL", in.Username).Scan(&hash)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		unavailable(w)
		return
	}
	if !a.verify(in.Password, hash) {
		badLogin()
		return
	}
	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		unavailable(w)
		return
	}
	defer tx.Rollback()
	// Check the same password and current role again after hashing. A
	// simultaneous recovery, demotion or enrollment must take effect here.
	var u User
	var sealed []byte
	var last int64
	err = tx.QueryRow(`SELECT id,username,manual,totp,last_step FROM auth_users
 WHERE username=? AND password=? AND issuer IS NULL AND manual<>'pending'`, in.Username, hash).
		Scan(&u.ID, &u.Username, &u.Role, &sealed, &last)
	if errors.Is(err, sql.ErrNoRows) {
		badLogin()
		return
	}
	if err != nil {
		unavailable(w)
		return
	}
	if sealed != nil {
		u.TOTP = true
		if !a.secondFactor(tx, u.ID, sealed, last, in.Code) {
			badLogin()
			return
		}
	}
	a.signIn(w, r, tx, &u, time.Now().Add(12*time.Hour))
}

func (a *Auth) users(w http.ResponseWriter, r *http.Request, actor *User) {
	if actor.Role != "admin" {
		reject(w, 403, "Admin required")
		return
	}
	rows, err := a.db.QueryContext(r.Context(), `SELECT id,username,role,enrolled,oidc,manual,mapped,
 coalesce(issuer,''),coalesce(subject,'') FROM auth_grants ORDER BY username`)
	if err != nil {
		unavailable(w)
		return
	}
	defer rows.Close()
	users := []User{}
	for rows.Next() {
		var u User
		if err := rows.Scan(&u.ID, &u.Username, &u.Role, &u.TOTP, &u.OIDC, &u.Manual, &u.Mapped, &u.Issuer, &u.Subject); err != nil {
			unavailable(w)
			return
		}
		users = append(users, u)
	}
	if rows.Err() != nil {
		unavailable(w)
		return
	}
	respond(w, 200, map[string][]User{"users": users})
}

func validRole(role string) bool { return role == "admin" || role == "operator" || role == "viewer" }

func (a *Auth) updateUser(w http.ResponseWriter, r *http.Request, actor *User) {
	if actor.Role != "admin" {
		reject(w, 403, "Admin required")
		return
	}
	var in struct{ ID, Username, Password, Role string }
	if !decode(w, r, &in) {
		return
	}
	if !validRole(in.Role) && in.Role != "pending" {
		reject(w, 400, "Invalid role")
		return
	}
	if in.ID == "" && !usernamePattern.MatchString(in.Username) {
		reject(w, 400, "Invalid username")
		return
	}
	var hash []byte
	if in.ID == "" || in.Password != "" {
		if !passwordOK(in.Password) {
			reject(w, 400, passwordMessage)
			return
		}
		hash = a.hash(in.Password)
	}
	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		unavailable(w)
		return
	}
	defer tx.Rollback()
	var current bool
	if err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM auth_grants JOIN auth_sessions ON user_id=id
 WHERE id=? AND role='admin' AND digest=? AND expires>unixepoch())`, actor.ID, a.mac("session", a.sessionKey(r))).Scan(&current); err != nil {
		unavailable(w)
		return
	}
	if !current {
		reject(w, 403, "Admin required")
		return
	}
	event := "set-role"
	if in.ID == "" {
		event = "create"
		in.ID = token()
		res, err := tx.Exec(`INSERT INTO auth_users(id,username,password,manual) VALUES(?,?,?,?) ON CONFLICT(username) DO NOTHING`, in.ID, in.Username, hash, in.Role)
		if err != nil {
			unavailable(w)
			return
		}
		if n, _ := res.RowsAffected(); n == 0 {
			reject(w, 409, "Username already exists")
			return
		}
	} else {
		if hash != nil {
			event = "reset-password"
		}
		res, err := tx.Exec(`UPDATE auth_users SET manual=?, password=coalesce(?,password)
   WHERE id=? AND (issuer IS NULL OR ? IS NULL)`, in.Role, hash, in.ID, hash)
		if err != nil {
			unavailable(w)
			return
		}
		if n, _ := res.RowsAffected(); n == 0 {
			reject(w, 400, "Account not found or externally managed password")
			return
		}
		var admins int
		if tx.QueryRow("SELECT count(*) FROM auth_users WHERE manual='admin' AND issuer IS NULL").Scan(&admins) != nil {
			unavailable(w)
			return
		}
		if admins == 0 {
			reject(w, 409, "Keep at least one local Admin")
			return
		}
		if _, err = tx.Exec("DELETE FROM auth_sessions WHERE user_id=?", in.ID); err != nil {
			unavailable(w)
			return
		}
	}
	if audit(tx, actor.ID, event+"-"+in.Role, in.ID) != nil || tx.Commit() != nil {
		unavailable(w)
		return
	}
	respond(w, 200, struct{}{})
}

// Recover is exclusively for the local CLI. It is deliberately absent from
// Register. A host operator can recover an existing local administrator.
func (a *Auth) Recover(username, password string) error {
	if !passwordOK(password) {
		return errors.New(passwordMessage)
	}
	hash := a.hash(password)
	tx, err := a.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var id string
	err = tx.QueryRow(`UPDATE auth_users SET password=?,totp=NULL,last_step=0
 WHERE username=? AND issuer IS NULL AND manual='admin' RETURNING id`, hash, username).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("local Admin not found")
	}
	if err != nil {
		return err
	}
	if _, err = tx.Exec("DELETE FROM auth_sessions WHERE user_id=?", id); err != nil {
		return err
	}
	if _, err = tx.Exec("DELETE FROM auth_codes WHERE user_id=?", id); err != nil {
		return err
	}
	if err = audit(tx, "host", "recover", id); err != nil {
		return err
	}
	return tx.Commit()
}
