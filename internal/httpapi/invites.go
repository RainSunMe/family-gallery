package httpapi

import (
	"database/sql"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
)

// An invite is a shareable link that grants a family session without the
// passphrase. It exists because sending someone a link is far friendlier than
// sending them a password to type, and because it can be revoked on its own:
// rotating the family passphrase leaves every outstanding link untouched.
//
// The token itself is never stored (only its hash) and never appears in a
// server log or a Referrer header: the frontend puts it in the URL fragment,
// which browsers do not send to the server.
//
// Anyone holding a valid invite becomes a full family member. That is the point
// — uploads require membership — so invites are admin-only and expire.
const inviteExpiryMax = 365

func (a *API) createInvite(w http.ResponseWriter, r *http.Request) {
	var input struct {
		ExpiryDays int `json:"expiry_days"`
	}
	if !decodeJSON(w, r, &input) {
		return
	}
	if input.ExpiryDays < 0 || input.ExpiryDays > inviteExpiryMax {
		writeError(w, http.StatusBadRequest, "INVALID_EXPIRY", T(r)("expiry_too_long"))
		return
	}
	days := input.ExpiryDays
	if days == 0 {
		// Zero means "use the configured default" rather than "never expires":
		// a link that grants the whole library should not live forever.
		days = int(a.cfg.InviteTTL / (24 * time.Hour))
		if days < 1 {
			days = 30
		}
	}
	token := randomToken()
	expires := time.Now().Add(time.Duration(days) * 24 * time.Hour).UTC().Format(time.RFC3339)
	_, err := a.db.ExecContext(r.Context(), `INSERT INTO invites(id,token_hash,created_by,expires_at,created_at) VALUES(?,?,?,?,?)`,
		token, tokenHash(token), principal(r).Hash, expires, now())
	if err != nil {
		a.internal(w, err)
		return
	}
	// The token goes in the fragment so it never reaches the server in a request
	// line, a log, or another site's Referer.
	writeJSON(w, http.StatusCreated, map[string]any{"id": token, "expires_at": expires, "url": a.cfg.PublicURL + "/invite#" + token})
}

func (a *API) listInvites(w http.ResponseWriter, r *http.Request) {
	rows, err := a.db.QueryContext(r.Context(), `SELECT id,expires_at,revoked_at,use_count,created_at FROM invites ORDER BY created_at DESC LIMIT 100`)
	if err != nil {
		a.internal(w, err)
		return
	}
	defer rows.Close()
	items := make([]map[string]any, 0)
	for rows.Next() {
		var id, expires, created string
		var revoked sql.NullString
		var uses int
		if err := rows.Scan(&id, &expires, &revoked, &uses, &created); err != nil {
			a.internal(w, err)
			return
		}
		items = append(items, map[string]any{
			"id": id, "url": a.cfg.PublicURL + "/invite#" + id, "expires_at": expires,
			"revoked_at": revoked.String, "use_count": uses, "created_at": created,
			"valid": !revoked.Valid && !expired(sql.NullString{String: expires, Valid: true}),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (a *API) revokeInvite(w http.ResponseWriter, r *http.Request) {
	result, err := a.db.ExecContext(r.Context(), `UPDATE invites SET revoked_at=? WHERE id=? AND revoked_at IS NULL`, now(), chi.URLParam(r, "token"))
	if err != nil {
		a.internal(w, err)
		return
	}
	if n, _ := result.RowsAffected(); n == 0 {
		writeError(w, http.StatusNotFound, "INVITE_NOT_FOUND", T(r)("invite_invalid"))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// inviteInfo lets the invite page say "this link expired" before asking for a
// name. It deliberately returns nothing but validity and the end date.
func (a *API) inviteInfo(w http.ResponseWriter, r *http.Request) {
	var expires string
	var revoked sql.NullString
	err := a.db.QueryRowContext(r.Context(), `SELECT expires_at,revoked_at FROM invites WHERE token_hash=?`, tokenHash(chi.URLParam(r, "token"))).Scan(&expires, &revoked)
	if err != nil || revoked.Valid || expired(sql.NullString{String: expires, Valid: true}) {
		writeError(w, http.StatusNotFound, "INVITE_INVALID", T(r)("invite_invalid"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"valid": true, "expires_at": expires})
}

// acceptInvite trades a valid invite for a family session cookie, exactly the
// one a passphrase login would produce.
func (a *API) acceptInvite(w http.ResponseWriter, r *http.Request) {
	var expires string
	var revoked sql.NullString
	err := a.db.QueryRowContext(r.Context(), `SELECT expires_at,revoked_at FROM invites WHERE token_hash=?`, tokenHash(chi.URLParam(r, "token"))).Scan(&expires, &revoked)
	if err != nil || revoked.Valid || expired(sql.NullString{String: expires, Valid: true}) {
		writeError(w, http.StatusNotFound, "INVITE_INVALID", T(r)("invite_invalid"))
		return
	}
	token := randomToken()
	ttl := a.cfg.FamilySessionTTL
	_, err = a.db.ExecContext(r.Context(), `INSERT INTO sessions(token_hash,role,expires_at,created_at) VALUES(?,?,?,?)`,
		tokenHash(token), "family", time.Now().Add(ttl).UTC().Format(time.RFC3339), now())
	if err != nil {
		a.internal(w, err)
		return
	}
	_, _ = a.db.ExecContext(r.Context(), `UPDATE invites SET use_count=use_count+1 WHERE id=?`, chi.URLParam(r, "token"))
	http.SetCookie(w, &http.Cookie{Name: "cg_session", Value: token, Path: "/api", HttpOnly: true, Secure: a.cfg.Production, SameSite: http.SameSiteLaxMode, MaxAge: int(ttl.Seconds())})
	writeJSON(w, http.StatusOK, map[string]any{"role": "family", "expires_at": time.Now().Add(ttl).UTC()})
}
