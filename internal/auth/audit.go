package auth

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"time"
)

const (
	defaultAuditLimit = 50
	maxAuditLimit     = 100
	failureWindow     = 5 * time.Minute
	failureRetention  = 24 * time.Hour
)

type auditEvent struct {
	At     int64  `json:"at"`
	Event  string `json:"event"`
	Actor  string `json:"actor,omitempty"`
	Target string `json:"target,omitempty"`
}

func (a *Auth) recordLoginFailure(parent context.Context) {
	ctx, cancel := context.WithTimeout(parent, 500*time.Millisecond)
	defer cancel()
	if err := a.recordLoginFailureAt(ctx, time.Now()); err != nil && ctx.Err() == nil {
		slog.Warn("Could not store a failed sign-in audit event")
	}
}

func (a *Auth) recordLoginFailureAt(ctx context.Context, now time.Time) error {
	// Store presence of a failed sign-in, not a count or anything derived from
	// the request. One slot per five minutes and 288 slots total.
	bucket := now.Truncate(failureWindow).Unix()
	slot := (bucket / int64(failureWindow/time.Second)) % int64(failureRetention/failureWindow)
	_, err := a.db.ExecContext(ctx, `INSERT INTO auth_login_failures(slot,at) VALUES(?,?)
 ON CONFLICT(slot) DO UPDATE SET at=excluded.at WHERE auth_login_failures.at<excluded.at`, slot, bucket)
	return err
}

func (a *Auth) auditHistory(w http.ResponseWriter, r *http.Request, actor *User) {
	if actor.Role != "admin" {
		reject(w, 403, "Admin required")
		return
	}
	limit := defaultAuditLimit
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			reject(w, 400, "Invalid audit limit")
			return
		}
		limit = min(n, maxAuditLimit)
	}

	// The only exposed values are an allowlisted event, a timestamp, and the
	// names of existing accounts (or the literal Host for host actions).
	// Never return raw actor/target columns, identifiers, or arbitrary entries.
	rows, err := a.db.QueryContext(r.Context(), `
 WITH accounts AS (
  SELECT at, rowid AS seq, event, actor, target FROM auth_audit
  WHERE at BETWEEN 1 AND unixepoch() AND event IN (
   'login','setup','recover','enable-totp','recovery-code',
   'create-admin','create-operator','create-viewer','create-pending',
   'set-role-admin','set-role-operator','set-role-viewer','set-role-pending',
   'oidc-group-admin','oidc-group-operator','oidc-group-viewer','oidc-group-pending'
  )
  ORDER BY at DESC, seq DESC LIMIT ?
 ), recent AS (
  SELECT at, seq, event, actor, target FROM accounts
  UNION ALL
  SELECT at, 0, 'login-failed', '', '' FROM auth_login_failures WHERE at BETWEEN ? AND unixepoch()
 )
 SELECT recent.at, recent.event,
  CASE WHEN recent.actor='host' AND recent.event IN ('setup','recover') THEN 'Host'
       WHEN length(acting.username) BETWEEN 1 AND 64 THEN acting.username ELSE '' END,
  CASE WHEN length(affected.username) BETWEEN 1 AND 64 THEN affected.username ELSE '' END
 FROM recent
 LEFT JOIN auth_users AS acting ON acting.id=recent.actor
 LEFT JOIN auth_users AS affected ON affected.id=recent.target
 ORDER BY recent.at DESC, recent.seq DESC LIMIT ?`,
		limit, time.Now().Add(-failureRetention).Unix(), limit)
	if err != nil {
		unavailable(w)
		return
	}
	defer rows.Close()
	events := make([]auditEvent, 0, limit)
	for rows.Next() {
		var event auditEvent
		if err = rows.Scan(&event.At, &event.Event, &event.Actor, &event.Target); err != nil {
			unavailable(w)
			return
		}
		events = append(events, event)
	}
	if rows.Err() != nil {
		unavailable(w)
		return
	}
	respond(w, 200, struct {
		Events []auditEvent `json:"events"`
	}{events})
}
