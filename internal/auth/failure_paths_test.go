package auth

import (
	"bytes"
	"encoding/base32"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func (b *browser) execSQL(q string) {
	b.t.Helper()
	if _, err := b.db.Exec(q); err != nil {
		b.t.Fatal(err)
	}
}

func TestSetupRollbackOnStorageFailure(t *testing.T) {
	for _, tc := range []struct{ table, operation string }{
		{"auth_users", "INSERT"}, {"auth_audit", "INSERT"}, {"auth_sessions", "INSERT"},
	} {
		t.Run(tc.table, func(t *testing.T) {
			b := testBrowser(t)
			b.execSQL("CREATE TRIGGER unavailable BEFORE " + tc.operation + " ON " + tc.table + " BEGIN SELECT RAISE(ABORT, 'internal fixture failure'); END")
			w := b.request("setup", owner, http.StatusServiceUnavailable)
			if len(w.Result().Cookies()) != 0 || strings.Contains(w.Body.String(), "fixture") {
				t.Fatal("setup exposed its failed transaction")
			}
			if !read[session](t, b.request("session", nil, 200)).Setup {
				t.Fatal("failed setup did not roll back")
			}
			b.execSQL("DROP TRIGGER unavailable")
			b.signIn("setup", owner)
		})
	}
}

func TestAuthStorageUnavailable(t *testing.T) {
	t.Run("session and authorization", func(t *testing.T) {
		b := testBrowser(t)
		b.signIn("setup", owner)
		if err := b.db.Close(); err != nil {
			t.Fatal(err)
		}
		b.request("session", nil, 503)
		b.request("users", nil, 503)
		b.request("login", owner, 503)
		if err := b.auth.Recover(owner.Username, owner.Password); err == nil {
			t.Fatal("recovery reported success against closed storage")
		}
	})
	t.Run("initial session and setup", func(t *testing.T) {
		b := testBrowser(t)
		if err := b.db.Close(); err != nil {
			t.Fatal(err)
		}
		b.request("session", nil, 503)
		b.request("setup", owner, 503)
		if _, err := New(b.db, make([]byte, 32)); err == nil {
			t.Fatal("startup accepted closed storage")
		}
	})
	t.Run("list grants and audit", func(t *testing.T) {
		b := testBrowser(t)
		actor := b.signIn("setup", owner)
		b.execSQL("DROP TABLE auth_audit")
		b.request("audit", nil, 503)
		b.execSQL("DROP VIEW auth_grants")
		// Current-user lookups also need the grant view; invoke list with
		// the previously authorized actor to isolate the failing query.
		w := httptest.NewRecorder()
		b.auth.users(w, httptest.NewRequest("GET", "http://localhost/api/v1/users", nil), actor)
		if w.Code != 503 || strings.Contains(w.Body.String(), "auth_grants") {
			t.Fatal("storage error leaked schema details")
		}
	})
}

func TestAccountWriteTransactions(t *testing.T) {
	b := testBrowser(t)
	admin := b.signIn("setup", owner)
	b.request("users", map[string]string{"role": "viewer", "username": "bad name", "password": owner.Password}, 400)
	b.request("users", map[string]string{"role": "viewer", "username": "reader", "password": "short"}, 400)
	b.request("users", map[string]string{"role": "viewer", "id": "missing"}, 400)
	change := map[string]string{"role": "viewer", "username": "reader", "password": "reader-fixture-password"}
	b.execSQL("CREATE TRIGGER unavailable BEFORE INSERT ON auth_users BEGIN SELECT RAISE(ABORT, 'fixture write refused'); END")
	b.request("users", change, 503)
	b.execSQL("DROP TRIGGER unavailable")
	b.execSQL("CREATE TRIGGER unavailable BEFORE INSERT ON auth_audit BEGIN SELECT RAISE(ABORT, 'fixture write refused'); END")
	b.request("users", change, 503)
	b.execSQL("DROP TRIGGER unavailable")
	b.request("users", change, 200)

	reset := map[string]string{"role": "admin", "id": admin.ID, "password": "new-fixture-password"}
	storedHash := func() []byte {
		t.Helper()
		var hash []byte
		if err := b.db.QueryRow("SELECT password FROM auth_users WHERE id=?", admin.ID).Scan(&hash); err != nil {
			t.Fatal(err)
		}
		return hash
	}
	for _, q := range []string{
		"CREATE TRIGGER unavailable BEFORE UPDATE ON auth_users BEGIN SELECT RAISE(ABORT, 'fixture write refused'); END",
		"CREATE TRIGGER unavailable BEFORE DELETE ON auth_sessions BEGIN SELECT RAISE(ABORT, 'fixture write refused'); END",
	} {
		before := storedHash()
		b.execSQL(q)
		b.request("users", reset, 503)
		b.execSQL("DROP TRIGGER unavailable")
		if !bytes.Equal(before, storedHash()) {
			t.Error("failed password reset changed the stored password hash")
		}
		s := read[session](t, b.request("session", nil, 200))
		if s.User == nil || s.User.ID != admin.ID {
			t.Error("failed password reset did not preserve the administrator session")
		}
	}
	b.execSQL("CREATE TRIGGER unavailable BEFORE DELETE ON auth_sessions BEGIN SELECT RAISE(ABORT, 'fixture write refused'); END")
	b.request("logout", struct{}{}, 503)
	b.execSQL("DROP TRIGGER unavailable")
	b.request("users", reset, 200)
	b.request("users", nil, 401)
	b.signIn("login", credentials{Username: owner.Username, Password: reset["password"]})
}

func TestRecoveryRollsBackIfStorageRefusesWrite(t *testing.T) {
	b := testBrowser(t)
	b.signIn("setup", owner)
	for _, q := range []string{"UPDATE ON auth_users", "DELETE ON auth_sessions", "DELETE ON auth_codes", "INSERT ON auth_audit"} {
		t.Run(q, func(t *testing.T) {
			b.execSQL("CREATE TRIGGER unavailable BEFORE " + q + " BEGIN SELECT RAISE(ABORT, 'fixture write refused'); END")
			// Install a synthetic recovery row, so SQLite executes DELETE trigger.
			b.execSQL("INSERT OR IGNORE INTO auth_codes SELECT id, x'01' FROM auth_users")
			if err := b.auth.Recover(owner.Username, "replacement-fixture-password"); err == nil {
				t.Fatal("failed recovery reported success")
			}
			b.execSQL("DROP TRIGGER unavailable")
			b.request("users", nil, 200)
		})
	}
	b.signIn("login", owner)
}

func TestTOTPEnrollmentRollsBackOnStorageFailure(t *testing.T) {
	b := testBrowser(t)
	b.signIn("setup", owner)
	b.execSQL("CREATE TRIGGER unavailable BEFORE UPDATE ON auth_sessions BEGIN SELECT RAISE(ABORT, 'fixture write refused'); END")
	b.request("totp/start", struct{}{}, 503)
	b.execSQL("DROP TRIGGER unavailable")
	enrollment := read[map[string]string](t, b.request("totp/start", struct{}{}, 200))
	key, err := base32.StdEncoding.DecodeString(enrollment["secret"])
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"UPDATE ON auth_users", "DELETE ON auth_sessions", "UPDATE ON auth_sessions", "INSERT ON auth_codes", "INSERT ON auth_audit"} {
		t.Run(q, func(t *testing.T) {
			// Ensure the session revocation path has another session to delete.
			b.execSQL("INSERT OR IGNORE INTO auth_sessions SELECT x'01',id,unixepoch()+1000,NULL,NULL FROM auth_users")
			b.execSQL("CREATE TRIGGER unavailable BEFORE " + q + " BEGIN SELECT RAISE(ABORT, 'fixture write refused'); END")
			code := map[string]string{"code": otp(key, time.Now().Unix()/30)}
			w := b.request("totp/confirm", code, 503)
			if strings.Contains(w.Body.String(), "codes") {
				t.Fatal("recovery codes returned for a failed enrollment")
			}
			b.execSQL("DROP TRIGGER unavailable")
			if read[session](t, b.request("session", nil, 200)).User.TOTP {
				t.Fatal("failed enrollment changed user's account")
			}
		})
	}
	b.execSQL("UPDATE auth_sessions SET enrollment=x'01' WHERE enrollment IS NOT NULL")
	b.request("totp/confirm", map[string]string{"code": "unused"}, 503)
	enrollment = read[map[string]string](t, b.request("totp/start", struct{}{}, 200))
	key, err = base32.StdEncoding.DecodeString(enrollment["secret"])
	if err != nil {
		t.Fatal(err)
	}
	b.request("totp/confirm", map[string]string{"code": otp(key, time.Now().Unix()/30)}, 200)
	b.request("totp/confirm", map[string]string{"code": "unused"}, 409)
	b.execSQL("UPDATE auth_users SET totp=x'01'")
	invalid := owner
	invalid.Code = otp(key, time.Now().Unix()/30)
	b.request("login", invalid, 401)
}

func TestSetupSecretSources(t *testing.T) {
	b := testBrowser(t)
	t.Setenv("CTI_SETUP_TOKEN_FILE", filepath.Join(t.TempDir(), "setup"))
	if _, err := New(b.db, make([]byte, 32)); err == nil || !strings.Contains(err.Error(), "only one") {
		t.Fatalf("ambiguous secret sources: %v", err)
	}
	t.Setenv("CTI_SETUP_TOKEN", "")
	if _, err := New(b.db, make([]byte, 32)); err == nil {
		t.Fatal("accepted missing token file")
	}
	if err := os.WriteFile(os.Getenv("CTI_SETUP_TOKEN_FILE"), []byte(testToken+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	b.restart()
	b.signIn("setup", owner)
}

func TestOIDCFlowStorageFailures(t *testing.T) {
	b := testBrowser(t)
	p := testIssuer(t, b)
	b.signIn("setup", owner)
	b.request("oidc/login", nil, 400, "Host", "other.invalid")
	b.execSQL("INSERT INTO auth_flows(state,expires) VALUES(x'01',unixepoch()-10)")
	for _, op := range []string{"DELETE", "INSERT"} {
		b.execSQL("CREATE TRIGGER unavailable BEFORE " + op + " ON auth_flows BEGIN SELECT RAISE(ABORT, 'fixture write refused'); END")
		w := b.request("oidc/login", nil, 503)
		if len(w.Result().Cookies()) != 0 || w.Header().Get("Location") != "" {
			t.Fatal("failed flow was issued to the browser")
		}
		b.execSQL("DROP TRIGGER unavailable")
	}
	for _, table := range []string{"auth_flows", "auth_users", "auth_audit"} {
		t.Run(table, func(t *testing.T) {
			remote := *b
			remote.cookie = nil
			path := p.start(t, &remote, "fixture-"+table, "", "ops")
			op := "INSERT"
			if table == "auth_flows" {
				op = "DELETE"
			}
			b.execSQL("CREATE TRIGGER unavailable BEFORE " + op + " ON " + table + " BEGIN SELECT RAISE(ABORT, 'fixture write refused'); END")
			w := remote.request(path, nil, 503)
			for _, cookie := range w.Result().Cookies() {
				if cookie.Name == "cti_session" {
					t.Fatal("session issued for failed grant")
				}
			}
			b.execSQL("DROP TRIGGER unavailable")
			remote.cookie = nil
			p.signIn(t, &remote, 303, "fixture-"+table, "ops")
		})
	}
	b.signIn("login", owner)
}

func TestStartupRejectsBadConfiguration(t *testing.T) {
	b := testBrowser(t)
	if _, err := New(b.db, []byte("short")); err == nil {
		t.Fatal("invalid encryption key accepted")
	}
	t.Run("proxy", func(t *testing.T) {
		t.Setenv("CTI_TRUSTED_PROXIES", "not-a-cidr")
		if _, err := New(b.db, make([]byte, 32)); err == nil || !strings.Contains(err.Error(), "CIDR") {
			t.Fatalf("invalid proxy result: %v", err)
		}
	})
	t.Run("oidc", func(t *testing.T) {
		t.Setenv("CTI_OIDC_ISSUER", "https://issuer.invalid")
		t.Setenv("CTI_OIDC_CLIENT_ID", "test-manager")
		t.Setenv("CTI_OIDC_REDIRECT_URL", "http://localhost/api/v1/oidc/callback")
		for _, groups := range []string{"not-json", `{"viewers":"reader"}`} {
			t.Setenv("CTI_OIDC_GROUPS", groups)
			if _, err := New(b.db, make([]byte, 32)); err == nil || !strings.Contains(err.Error(), "OIDC") {
				t.Fatalf("invalid group result: %v", err)
			}
		}
	})
	b.request("oidc/login", nil, 404)
	b.signIn("setup", owner)
}

func TestBoundedLimiterReclaimsExpiredSlots(t *testing.T) {
	now := time.Now()
	l := limiter{buckets: make(map[string]attempts)}
	for i := 0; i < 4096; i++ {
		l.buckets[fmt.Sprint(i)] = attempts{n: 1, until: now.Add(time.Hour)}
	}
	if l.allow("new") {
		t.Fatal("full limiter admitted an unknown client")
	}
	l.buckets["0"] = attempts{n: 1, until: now.Add(-time.Second)}
	if !l.allow("new") || len(l.buckets) != 4096 {
		t.Fatal("expired slot was not reclaimed within the bound")
	}
}

func TestMalformedAccountRequestsReturnClientErrors(t *testing.T) {
	b := testBrowser(t)
	short := owner
	short.Password = "short"
	b.request("setup", short, 400)
	b.request("setup", map[string]any{"unknown": true}, 400)
	b.request("login", map[string]any{"unknown": true}, 400)
	b.signIn("setup", owner)
	b.request("users", map[string]any{"unknown": true}, 400)
	b.request("totp/confirm", map[string]any{"unknown": true}, 400)
	b.execSQL("DROP TABLE auth_login_failures")
	invalid := owner
	invalid.Password = "incorrect-fixture-password"
	b.request("login", invalid, 401)
}

func TestStartupPropagatesSchemaAndCleanupErrors(t *testing.T) {
	t.Run("schema", func(t *testing.T) {
		b := testBrowser(t)
		b.execSQL("DROP INDEX auth_sessions_user")
		b.execSQL("DROP TABLE auth_sessions")
		b.execSQL("CREATE TABLE auth_sessions(incompatible integer)")
		if _, err := New(b.db, make([]byte, 32)); err == nil {
			t.Fatal("startup accepted an incompatible session schema")
		}
	})
	t.Run("startup cleanup", func(t *testing.T) {
		b := testBrowser(t)
		b.execSQL("INSERT INTO auth_flows(state,expires) VALUES(x'01',unixepoch()+100)")
		b.execSQL("CREATE TRIGGER unavailable BEFORE DELETE ON auth_flows BEGIN SELECT RAISE(ABORT, 'fixture write refused'); END")
		if _, err := New(b.db, make([]byte, 32)); err == nil {
			t.Fatal("startup ignored a failed flow cleanup")
		}
	})
}
