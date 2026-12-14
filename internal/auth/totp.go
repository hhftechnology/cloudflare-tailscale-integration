package auth

import (
	"crypto/hmac"
	"crypto/sha1"
	"database/sql"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

// RFC 6238 with the interoperable SHA-1, 30-second, six-digit defaults.
func otp(secret []byte, step int64) string {
	h := hmac.New(sha1.New, secret)
	h.Write(binary.BigEndian.AppendUint64(nil, uint64(step)))
	digest := h.Sum(nil)
	pos := digest[len(digest)-1] & 15
	v := binary.BigEndian.Uint32(digest[pos:]) & 0x7fffffff
	return fmt.Sprintf("%06d", v%1000000)
}

func validStep(secret []byte, code string, last int64) int64 {
	now := time.Now().Unix() / 30
	for step := now + 1; step >= now-1 && step > last; step-- {
		if hmac.Equal([]byte(otp(secret, step)), []byte(code)) {
			return step
		}
	}
	return 0
}

func (a *Auth) secondFactor(tx *sql.Tx, id string, sealed []byte, last int64, code string) bool {
	key, err := a.cipher.Open(nil, nil, sealed, []byte(id))
	if err != nil {
		return false
	}
	if step := validStep(key, code, last); step > 0 {
		res, err := tx.Exec("UPDATE auth_users SET last_step=? WHERE id=? AND last_step<?", step, id, step)
		if err != nil {
			return false
		}
		n, err := res.RowsAffected()
		return err == nil && n == 1
	}
	res, err := tx.Exec("DELETE FROM auth_codes WHERE user_id=? AND digest=?", id, a.mac("recovery", code))
	if err != nil {
		return false
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return false
	}
	if _, err = tx.Exec("DELETE FROM auth_sessions WHERE user_id=?", id); err != nil {
		return false
	}
	return audit(tx, id, "recovery-code", id) == nil
}

func (a *Auth) startTOTP(w http.ResponseWriter, r *http.Request, u *User) {
	if u.OIDC || u.TOTP {
		reject(w, 409, "Enrollment unavailable")
		return
	}
	key := randomBytes(20)
	sealed := a.cipher.Seal(nil, nil, key, []byte(u.ID))
	res, err := a.db.ExecContext(r.Context(), `UPDATE auth_sessions SET enrollment=?,enrollment_expiry=unixepoch()+600
 WHERE user_id=? AND digest=? AND expires>unixepoch()`, sealed, u.ID, a.mac("session", a.sessionKey(r)))
	if err != nil {
		unavailable(w)
		return
	}
	if n, _ := res.RowsAffected(); n != 1 {
		reject(w, 401, "Sign in required")
		return
	}
	secret := base32.StdEncoding.EncodeToString(key)
	uri := "otpauth://totp/CTI:" + url.PathEscape(u.Username) + "?issuer=CTI&secret=" + secret
	respond(w, 200, map[string]string{"secret": secret, "url": uri})
}

func (a *Auth) confirmTOTP(w http.ResponseWriter, r *http.Request, u *User) {
	if u.OIDC || u.TOTP {
		reject(w, 409, "Enrollment unavailable")
		return
	}
	if !a.allow(w, r) {
		return
	}
	var in struct{ Code string }
	if !decode(w, r, &in) {
		return
	}
	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		unavailable(w)
		return
	}
	defer tx.Rollback()
	digest := a.mac("session", a.sessionKey(r))
	var sealed []byte
	err = tx.QueryRow(`SELECT enrollment FROM auth_sessions WHERE user_id=? AND digest=? AND expires>unixepoch()
 AND enrollment_expiry>unixepoch()`, u.ID, digest).Scan(&sealed)
	if err != nil {
		reject(w, 409, "Start a new enrollment")
		return
	}
	key, err := a.cipher.Open(nil, nil, sealed, []byte(u.ID))
	if err != nil {
		unavailable(w)
		return
	}
	step := validStep(key, in.Code, 0)
	if step == 0 {
		reject(w, 400, "Invalid verification code")
		return
	}
	res, err := tx.Exec("UPDATE auth_users SET totp=?,last_step=? WHERE id=? AND totp IS NULL AND issuer IS NULL", sealed, step, u.ID)
	if err != nil {
		unavailable(w)
		return
	}
	if n, _ := res.RowsAffected(); n != 1 {
		reject(w, 409, "Enrollment unavailable")
		return
	}
	if _, err = tx.Exec("DELETE FROM auth_sessions WHERE user_id=? AND digest<>?", u.ID, digest); err != nil {
		unavailable(w)
		return
	}
	if _, err = tx.Exec("UPDATE auth_sessions SET enrollment=NULL,enrollment_expiry=NULL WHERE digest=?", digest); err != nil {
		unavailable(w)
		return
	}
	codes := make([]string, 10)
	for i := range codes {
		code := base32.StdEncoding.EncodeToString(randomBytes(10))
		if _, err = tx.Exec("INSERT INTO auth_codes(user_id,digest) VALUES(?,?)", u.ID, a.mac("recovery", code)); err != nil {
			unavailable(w)
			return
		}
		codes[i] = code
	}
	if audit(tx, u.ID, "enable-totp", u.ID) != nil || tx.Commit() != nil {
		unavailable(w)
		return
	}
	respond(w, 200, map[string][]string{"codes": codes})
}
