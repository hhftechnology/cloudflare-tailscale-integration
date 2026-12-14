package auth

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestAuditHistoryRestrictedAndRedacted(t *testing.T) {
	b := testBrowser(t)
	b.request("audit", nil, http.StatusUnauthorized)
	admin := b.signIn("setup", owner)
	for _, role := range []string{"operator", "viewer", "pending"} {
		in := credentials{Username: role, Password: "fixture-password"}
		b.request("users", map[string]string{"role": role, "username": in.Username, "password": in.Password}, http.StatusOK)
		other := *b
		other.cookie = nil
		if role == "pending" {
			other.request("login", in, http.StatusUnauthorized)
		} else {
			other.signIn("login", in)
			other.request("audit", nil, http.StatusForbidden)
		}
	}

	anon := *b
	anon.cookie = nil
	anon.request("login", credentials{Username: "private-untrusted-name", Password: "untrusted-password", Code: "private-code"}, http.StatusUnauthorized)
	if _, err := b.db.Exec("INSERT INTO auth_audit(actor,event,target) VALUES(?,?,?),(?,?,?)",
		"raw-actor-value", "unlisted-event-should-not-leak", "raw-target-value",
		"raw-actor-value", "login", "raw-target-value"); err != nil {
		t.Fatal(err)
	}

	r := b.request("audit", nil, http.StatusOK)
	for _, raw := range []string{
		"private-untrusted-name", "untrusted-password", "private-code", "192.0.2.1",
		"raw-actor-value", "raw-target-value", "unlisted-event", admin.ID,
	} {
		if strings.Contains(r.Body.String(), raw) {
			t.Fatalf("disclosed %q", raw)
		}
	}
	events := read[struct{ Events []auditEvent }](t, r).Events
	var sawFailure, sawSetup bool
	for _, event := range events {
		switch event.Event {
		case "login-failed":
			sawFailure = true
			if event.Actor != "" || event.Target != "" {
				t.Fatal("failed sign-in disclosed an actor or target")
			}
		case "setup":
			sawSetup = event.Actor == "Host" && event.Target == owner.Username
		}
	}
	if !sawFailure || !sawSetup {
		t.Fatal("missing safe audit events")
	}

	if _, err := b.db.Exec("UPDATE auth_sessions SET expires=0 WHERE user_id=?", admin.ID); err != nil {
		t.Fatal(err)
	}
	b.request("audit", nil, http.StatusUnauthorized)
}

func TestAuditHistoryLimitAndDeterministicOrder(t *testing.T) {
	b := testBrowser(t)
	b.signIn("setup", owner)
	if _, err := b.db.Exec(`WITH RECURSIVE sample(i) AS (
  SELECT 1 UNION ALL SELECT i+1 FROM sample WHERE i<120
 ) INSERT INTO auth_audit(at,actor,event,target)
 SELECT unixepoch()-121+i,'host','recover','' FROM sample`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		path string
		want int
	}{{"audit", 50}, {"audit?limit=1", 1}, {"audit?limit=200", 100}} {
		r := b.request(tc.path, nil, http.StatusOK)
		events := read[struct{ Events []auditEvent }](t, r).Events
		if len(events) != tc.want {
			t.Fatalf("%s: got %d events, want %d", tc.path, len(events), tc.want)
		}
		for i := 1; i < len(events); i++ {
			if events[i-1].At < events[i].At {
				t.Fatal("not newest-first")
			}
		}
	}
	for _, query := range []string{"0", "-1", "oops"} {
		b.request("audit?limit="+query, nil, http.StatusBadRequest)
	}
}

func TestFailedSignInBucketsAreDeduplicatedAndBounded(t *testing.T) {
	b := testBrowser(t)
	now := time.Unix(1_800_000_000, 0)
	for i := range 300 {
		at := now.Add(time.Duration(i) * failureWindow)
		for _, offset := range []time.Duration{0, 2 * time.Minute} {
			if err := b.auth.recordLoginFailureAt(context.Background(), at.Add(offset)); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Retries in old buckets cannot replace a newer bucket with the same slot.
	if err := b.auth.recordLoginFailureAt(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	var count int
	var earliest, latest int64
	err := b.db.QueryRow("SELECT count(*), min(at), max(at) FROM auth_login_failures").Scan(&count, &earliest, &latest)
	if err != nil || count != 288 || earliest != now.Add(12*failureWindow).Unix() || latest != now.Add(299*failureWindow).Unix() {
		t.Fatalf("unexpected bounded history: count=%d min=%d max=%d err=%v", count, earliest, latest, err)
	}
}
