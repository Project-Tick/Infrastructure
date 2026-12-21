// Copyright (C) 2026 Project Tick.
// All Rights Reserved.
//
// Unless explicitly acquired and licensed from Licensor under another
// license, the contents of this file are subject to the Reciprocal Public
// License ("RPL") Version 1.5, or subsequent versions as allowed by the RPL,
// and You may not copy or use this file in either source code or executable
// form, except in compliance with the terms and conditions of the RPL.
//
// All software distributed under the RPL is provided strictly on an "AS
// IS" basis, WITHOUT WARRANTY OF ANY KIND, EITHER EXPRESS OR IMPLIED, AND
// LICENSOR HEREBY DISCLAIMS ALL SUCH WARRANTIES, INCLUDING WITHOUT
// LIMITATION, ANY WARRANTIES OF MERCHANTABILITY, FITNESS FOR A PARTICULAR
// PURPOSE, QUIET ENJOYMENT, OR NON-INFRINGEMENT. See the RPL for specific
// language governing rights and limitations under the RPL.

package oauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/config"
	"gitlab.projecttick.org/pt/infrastructure/foreman/internal/database"
	"golang.org/x/oauth2"
)

const sessionCookie = "foreman_session"
const stateCookie = "foreman_oauth"
const sessionLifetime = 24 * time.Hour

type GitLab struct {
	oauth        oauth2.Config
	pool         *pgxpool.Pool
	queries      *database.Queries
	baseURL      string
	gitlabURL    string
	secure       bool
	adminUserIDs []int64
	localPreview bool
}

func New(cfg config.Config, pool *pgxpool.Pool) *GitLab {
	return &GitLab{
		adminUserIDs: cfg.GitLab.AdminUserIDs,
		oauth: oauth2.Config{
			ClientID:     cfg.GitLab.OAuthClientID,
			ClientSecret: cfg.GitLab.OAuthClientSecret,
			RedirectURL:  cfg.HTTP.BaseURL + "/auth/gitlab/callback",
			Scopes:       []string{"read_user", "read_api"},
			Endpoint: oauth2.Endpoint{
				AuthURL:  cfg.GitLab.BaseURL + "/oauth/authorize",
				TokenURL: cfg.GitLab.BaseURL + "/oauth/token",
			},
		},
		pool:      pool,
		queries:   database.New(pool),
		baseURL:   cfg.HTTP.BaseURL,
		gitlabURL: cfg.GitLab.BaseURL,
		secure:    strings.HasPrefix(cfg.HTTP.BaseURL, "https://"),
	}
}

func (g *GitLab) Configured() bool {
	return g.oauth.ClientID != "" && g.oauth.ClientSecret != ""
}

func randomToken() string {
	var bytes [32]byte
	rand.Read(bytes[:])
	return base64.RawURLEncoding.EncodeToString(bytes[:])
}

func hashToken(token string) []byte {
	hash := sha256.Sum256([]byte(token))
	return hash[:]
}

func (g *GitLab) cookie(w http.ResponseWriter, name, value, path string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: path, MaxAge: maxAge,
		HttpOnly: true, Secure: g.secure, SameSite: http.SameSiteLaxMode})
}

func (g *GitLab) Login(w http.ResponseWriter, r *http.Request) {
	if !g.Configured() {
		http.Error(w, "GitLab OAuth is not configured", http.StatusServiceUnavailable)
		return
	}
	state, verifier := randomToken(), oauth2.GenerateVerifier()
	g.cookie(w, stateCookie, state+"."+verifier, "/auth/gitlab/callback", 600)
	http.Redirect(w, r, g.oauth.AuthCodeURL(state, oauth2.S256ChallengeOption(verifier)), http.StatusFound)
}

func (g *GitLab) Callback(w http.ResponseWriter, r *http.Request) {
	if !g.Configured() {
		http.Error(w, "GitLab OAuth is not configured", http.StatusServiceUnavailable)
		return
	}
	cookie, err := r.Cookie(stateCookie)
	g.cookie(w, stateCookie, "", "/auth/gitlab/callback", -1)
	if err != nil {
		http.Error(w, "Invalid OAuth state", http.StatusBadRequest)
		return
	}
	state, verifier, ok := strings.Cut(cookie.Value, ".")
	if !ok || r.URL.Query().Get("code") == "" || subtle.ConstantTimeCompare([]byte(state), []byte(r.URL.Query().Get("state"))) != 1 {
		http.Error(w, "Invalid OAuth response", http.StatusBadRequest)
		return
	}
	ctx := context.WithValue(r.Context(), oauth2.HTTPClient, &http.Client{Timeout: 15 * time.Second})
	token, err := g.oauth.Exchange(ctx, r.URL.Query().Get("code"), oauth2.VerifierOption(verifier))
	if err != nil {
		http.Error(w, "GitLab authentication failed", http.StatusBadGateway)
		return
	}

	response, err := g.oauth.Client(ctx, token).Get(g.gitlabURL + "/api/v4/user")
	if err != nil {
		http.Error(w, "GitLab profile unavailable", http.StatusBadGateway)
		return
	}
	defer response.Body.Close()
	var user struct {
		ID                 int64      `json:"id"`
		Username           string     `json:"username"`
		Name               string     `json:"name"`
		State              string     `json:"state"`
		Email              string     `json:"email"`
		ConfirmedAt        *time.Time `json:"confirmed_at"`
		PrivateCommitEmail string     `json:"private_commit_email"`
		PublicEmail        string     `json:"public_email"`
		CommitEmail        string     `json:"commit_email"`
	}
	if response.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&user) != nil || user.ID <= 0 || user.Username == "" || user.State != "active" {
		http.Error(w, "Unable to authenticate GitLab account", http.StatusUnauthorized)
		return
	}

	// Record addresses confirmed by GitLab itself, including the generated
	// private commit address. Never trust an address supplied by a form.
	addresses := map[string]bool{}
	addAddress := func(address string) {
		address = strings.ToLower(strings.TrimSpace(address))
		if strings.Contains(address, "@") {
			addresses[address] = true
		}
	}
	if user.ConfirmedAt != nil {
		addAddress(user.Email)
	}
	addAddress(user.PrivateCommitEmail)
	addAddress(user.PublicEmail)
	// GitLab validates the selected commit address against verified emails or its generated alias.
	if !strings.EqualFold(user.CommitEmail, user.Email) || user.ConfirmedAt != nil {
		addAddress(user.CommitEmail)
	}
	for page := 1; page <= 100; page++ {
		emailsResponse, err := g.oauth.Client(ctx, token).Get(g.gitlabURL + "/api/v4/user/emails?per_page=100&page=" + strconv.Itoa(page))
		if err != nil {
			break
		}
		var emails []struct {
			Email       string     `json:"email"`
			ConfirmedAt *time.Time `json:"confirmed_at"`
		}
		valid := emailsResponse.StatusCode == http.StatusOK && json.NewDecoder(io.LimitReader(emailsResponse.Body, 1<<20)).Decode(&emails) == nil
		next := emailsResponse.Header.Get("X-Next-Page")
		emailsResponse.Body.Close()
		if !valid {
			break
		}
		for _, address := range emails {
			if address.ConfirmedAt != nil {
				addAddress(address.Email)
			}
		}
		if next == "" {
			break
		}
	}

	session := randomToken()
	tx, err := g.pool.Begin(ctx)
	if err != nil {
		http.Error(w, "Unable to create session", http.StatusServiceUnavailable)
		return
	}
	defer tx.Rollback(ctx)
	q := g.queries.WithTx(tx)
	if old, err := r.Cookie(sessionCookie); err == nil {
		if err := q.DeleteSession(ctx, hashToken(old.Value)); err != nil {
			http.Error(w, "Unable to create session", http.StatusServiceUnavailable)
			return
		}
	}
	if err := q.DeleteExpiredSessions(ctx); err != nil {
		http.Error(w, "Unable to create session", http.StatusServiceUnavailable)
		return
	}
	if err := q.UpsertUser(ctx, database.UpsertUserParams{GitlabID: user.ID, Username: user.Username, DisplayName: user.Name}); err != nil {
		http.Error(w, "Unable to create session", http.StatusServiceUnavailable)
		return
	}
	if err := q.DeleteVerifiedEmails(ctx, user.ID); err != nil {
		http.Error(w, "Unable to create session", http.StatusServiceUnavailable)
		return
	}
	for address := range addresses {
		if err := q.AddVerifiedEmail(ctx, database.AddVerifiedEmailParams{GitlabID: user.ID, EmailHash: hashToken(address)}); err != nil {
			http.Error(w, "Unable to create session", http.StatusServiceUnavailable)
			return
		}
	}
	if err := q.CreateSession(ctx, database.CreateSessionParams{TokenHash: hashToken(session), GitlabID: user.ID, ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(sessionLifetime), Valid: true}}); err != nil {
		http.Error(w, "Unable to create session", http.StatusServiceUnavailable)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		http.Error(w, "Unable to create session", http.StatusServiceUnavailable)
		return
	}
	g.cookie(w, sessionCookie, session, "/", int(sessionLifetime.Seconds()))
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (g *GitLab) CurrentUser(r *http.Request) (*database.GetSessionUserRow, error) {
	cookie, err := r.Cookie(sessionCookie)
	if err != nil {
		return nil, nil
	}
	row, err := g.queries.GetSessionUser(r.Context(), hashToken(cookie.Value))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if row.GitlabID < 0 && !g.localPreview {
		return nil, nil
	}
	return &row, nil
}

func (g *GitLab) IsAdmin(user *database.GetSessionUserRow) bool {
	return user != nil && ((g.localPreview && user.GitlabID == -1) || slices.Contains(g.adminUserIDs, user.GitlabID))
}

func (g *GitLab) EnableLocalPreview() { g.localPreview = true }

func (g *GitLab) PreviewLogin(w http.ResponseWriter, r *http.Request) {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	base, _ := url.Parse(g.baseURL)
	if !g.localPreview || err != nil || net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback() || r.Host != base.Host ||
		r.Header.Get("Origin") != g.baseURL || r.Header.Get("X-Forwarded-For") != "" || r.Header.Get("Forwarded") != "" || r.Header.Get("X-Forwarded-Host") != "" {
		http.Error(w, "Local preview unavailable", http.StatusForbidden)
		return
	}
	ctx := r.Context()
	tx, err := g.pool.Begin(ctx)
	if err != nil {
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
		return
	}
	defer tx.Rollback(ctx)
	q := g.queries.WithTx(tx)
	if err := q.UpsertUser(ctx, database.UpsertUserParams{GitlabID: -1, Username: "local-preview", DisplayName: "Local preview"}); err != nil {
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
		return
	}
	session := randomToken()
	if err := q.CreateSession(ctx, database.CreateSessionParams{TokenHash: hashToken(session), GitlabID: -1, ExpiresAt: pgtype.Timestamptz{Time: time.Now().Add(sessionLifetime), Valid: true}}); err != nil {
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
		return
	}
	g.cookie(w, sessionCookie, session, "/", int(sessionLifetime.Seconds()))
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (g *GitLab) Session(w http.ResponseWriter, r *http.Request) {
	user, err := g.CurrentUser(r)
	if err != nil {
		http.Error(w, "Session unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(struct {
		User            *database.GetSessionUserRow `json:"user"`
		OAuthConfigured bool                        `json:"oauth_configured"`
		Admin           bool                        `json:"admin"`
		LocalPreview    bool                        `json:"local_preview"`
	}{user, g.Configured(), g.IsAdmin(user), g.localPreview})
}

func (g *GitLab) Logout(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Origin") != g.baseURL {
		http.Error(w, "Invalid request origin", http.StatusForbidden)
		return
	}
	if cookie, err := r.Cookie(sessionCookie); err == nil {
		if err := g.queries.DeleteSession(r.Context(), hashToken(cookie.Value)); err != nil {
			http.Error(w, "Unable to end session", http.StatusServiceUnavailable)
			return
		}
	}
	g.cookie(w, sessionCookie, "", "/", -1)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}
