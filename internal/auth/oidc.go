package auth

import (
	"context"
	"crypto/hmac"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

type provider struct {
	issuer string
	config oauth2.Config
	groups map[string]string
}

func allowedEndpoint(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Hostname() != "" && u.User == nil && u.Fragment == "" &&
		(u.Scheme == "https" || u.Scheme == "http" && local(u.Host))
}

func loadProvider() (*provider, error) {
	issuer := os.Getenv("CTI_OIDC_ISSUER")
	if issuer == "" {
		return nil, nil
	}
	client := os.Getenv("CTI_OIDC_CLIENT_ID")
	callback := os.Getenv("CTI_OIDC_REDIRECT_URL")
	u, err := url.Parse(callback)
	if err != nil || !allowedEndpoint(callback) || u.Path != "/api/v1/oidc/callback" || u.RawQuery != "" ||
		!allowedEndpoint(issuer) || strings.Contains(issuer, "?") || client == "" {
		return nil, errors.New("invalid OIDC client, issuer or redirect URL")
	}
	password, err := secret("CTI_OIDC_CLIENT_SECRET")
	if err != nil {
		return nil, err
	}
	p := &provider{issuer: issuer, config: oauth2.Config{ClientID: client, ClientSecret: password, RedirectURL: callback, Scopes: []string{oidc.ScopeOpenID}}}
	if raw := os.Getenv("CTI_OIDC_GROUPS"); raw != "" {
		if err = json.Unmarshal([]byte(raw), &p.groups); err != nil {
			return nil, errors.New("invalid CTI_OIDC_GROUPS JSON")
		}
		for name, role := range p.groups {
			if name == "" || !validRole(role) {
				return nil, errors.New("invalid OIDC group or role")
			}
		}
		p.config.Scopes = append(p.config.Scopes, "groups")
	}
	return p, nil
}

func (p *provider) role(groups []string) string {
	role := "pending"
	for _, group := range groups {
		switch p.groups[group] {
		case "admin":
			return "admin"
		case "operator":
			role = "operator"
		case "viewer":
			if role == "pending" {
				role = "viewer"
			}
		}
	}
	return role
}

// Lazy discovery keeps local sign-in usable when the identity provider is
// offline. Bound both the token request and the verifier's JWKS download.
func providerContext(ctx context.Context) context.Context {
	client := &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return oidc.ClientContext(ctx, client)
}

func (p *provider) discover(ctx context.Context) (oauth2.Config, *oidc.IDTokenVerifier, error) {
	config := p.config
	discovery, err := oidc.NewProvider(ctx, p.issuer)
	if err != nil {
		return config, nil, err
	}
	config.Endpoint = discovery.Endpoint()
	var fields struct {
		JWKS string `json:"jwks_uri"`
	}
	if discovery.Claims(&fields) != nil || !allowedEndpoint(config.Endpoint.AuthURL) || !allowedEndpoint(config.Endpoint.TokenURL) || !allowedEndpoint(fields.JWKS) {
		return config, nil, errors.New("invalid OIDC discovery document")
	}
	return config, discovery.VerifierContext(ctx, &oidc.Config{ClientID: config.ClientID}), nil
}

func (a *Auth) oidcRequest(w http.ResponseWriter, r *http.Request) bool {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if a.oidc == nil {
		reject(w, 404, "OIDC unavailable")
		return false
	}
	callback, _ := url.Parse(a.oidc.config.RedirectURL)
	if !strings.EqualFold(callback.Host, r.Host) || (callback.Scheme == "https") != a.secure(r) {
		reject(w, 400, "Sign in on the configured OIDC callback host")
		return false
	}
	return a.allow(w, r)
}

func (a *Auth) flowValue(label, cookie string) string {
	return base64.RawURLEncoding.EncodeToString(a.mac("oidc-"+label, cookie))
}

func (a *Auth) beginOIDC(w http.ResponseWriter, r *http.Request) {
	if !a.oidcRequest(w, r) {
		return
	}
	var initialized bool
	if err := a.db.QueryRow("SELECT EXISTS(SELECT 1 FROM auth_users WHERE issuer IS NULL AND manual='admin')").Scan(&initialized); err != nil {
		unavailable(w)
		return
	}
	if !initialized {
		reject(w, 403, "Complete local setup first")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	config, _, err := a.oidc.discover(providerContext(ctx))
	if err != nil {
		reject(w, 503, "Identity provider unavailable")
		return
	}
	c := a.cookie(r, "cti_oidc")
	c.Value = token()
	c.MaxAge = 300
	if _, err = a.db.Exec("DELETE FROM auth_flows WHERE expires<=unixepoch()"); err != nil {
		unavailable(w)
		return
	}
	if _, err = a.db.Exec("INSERT INTO auth_flows(state,expires) VALUES(?,unixepoch()+300)", a.mac("flow", c.Value)); err != nil {
		unavailable(w)
		return
	}
	http.SetCookie(w, c)
	dest := config.AuthCodeURL(a.flowValue("state", c.Value), oidc.Nonce(a.flowValue("nonce", c.Value)), oauth2.S256ChallengeOption(a.flowValue("verifier", c.Value)))
	http.Redirect(w, r, dest, http.StatusFound)
}

func invalidOIDC(w http.ResponseWriter) {
	reject(w, 401, "Identity provider sign-in failed. Start a new sign-in.")
}

func (a *Auth) finishOIDC(w http.ResponseWriter, r *http.Request) {
	if !a.oidcRequest(w, r) {
		return
	}
	c := a.cookie(r, "cti_oidc")
	flow, err := r.Cookie(c.Name)
	code := r.URL.Query().Get("code")
	if err != nil || code == "" || !hmac.Equal([]byte(r.URL.Query().Get("state")), []byte(a.flowValue("state", flow.Value))) {
		invalidOIDC(w)
		return
	}
	c.MaxAge = -1
	http.SetCookie(w, c)
	result, err := a.db.Exec("DELETE FROM auth_flows WHERE state=? AND expires>unixepoch()", a.mac("flow", flow.Value))
	if err != nil {
		unavailable(w)
		return
	}
	if n, _ := result.RowsAffected(); n != 1 {
		invalidOIDC(w)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	ctx = providerContext(ctx)
	config, verifier, err := a.oidc.discover(ctx)
	if err != nil {
		reject(w, 503, "Identity provider unavailable")
		return
	}
	response, err := config.Exchange(ctx, code, oauth2.VerifierOption(a.flowValue("verifier", flow.Value)))
	if err != nil {
		invalidOIDC(w)
		return
	}
	raw, _ := response.Extra("id_token").(string)
	id, err := verifier.Verify(ctx, raw)
	if err != nil || id.Subject == "" || len(id.Subject) > 255 || id.Issuer != a.oidc.issuer || id.Nonce != a.flowValue("nonce", flow.Value) {
		invalidOIDC(w)
		return
	}
	var claims struct {
		Groups []string `json:"groups"`
		Party  string   `json:"azp"`
	}
	if id.Claims(&claims) != nil || ((claims.Party != "" || len(id.Audience) > 1) && claims.Party != config.ClientID) {
		invalidOIDC(w)
		return
	}
	a.grantOIDC(w, r, id, a.oidc.role(claims.Groups))
}

func (a *Auth) grantOIDC(w http.ResponseWriter, r *http.Request, id *oidc.IDToken, mapped string) {
	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		unavailable(w)
		return
	}
	defer tx.Rollback()
	// A generated name cannot collide with a local login or suggest that
	// matching an email address proves ownership of an existing account.
	username := "oidc:" + token()[:12]
	var userID string
	err = tx.QueryRow(`INSERT INTO auth_users(id,username,issuer,subject,mapped) VALUES(?,?,?,?,?)
 ON CONFLICT(issuer,subject) DO UPDATE SET mapped=excluded.mapped RETURNING id`,
		token(), username, id.Issuer, id.Subject, mapped).Scan(&userID)
	if err != nil {
		unavailable(w)
		return
	}
	var u User
	if err = tx.QueryRow("SELECT id,username,role,oidc FROM auth_grants WHERE id=?", userID).Scan(&u.ID, &u.Username, &u.Role, &u.OIDC); err != nil {
		unavailable(w)
		return
	}
	// Remove stale grants, including in the browser that started this flow.
	if _, err = tx.Exec("DELETE FROM auth_sessions WHERE user_id=? OR digest=?", userID, a.mac("session", a.sessionKey(r))); err != nil {
		unavailable(w)
		return
	}
	if audit(tx, u.ID, "oidc-group-"+mapped, u.ID) != nil {
		unavailable(w)
		return
	}
	if u.Role == "pending" {
		if tx.Commit() != nil {
			unavailable(w)
			return
		}
		reject(w, 403, "Awaiting Admin approval")
		return
	}
	expires := time.Now().Add(time.Hour)
	if id.Expiry.Before(expires) {
		expires = id.Expiry
	}
	a.signIn(w, r, tx, &u, expires)
}
