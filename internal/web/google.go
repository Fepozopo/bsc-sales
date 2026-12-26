package web

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/Fepozopo/bsc-sales/internal/access"
	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

// GoogleLocalCallback is the Web redirect URI for the loopback development server.
const GoogleLocalCallback = "http://localhost:8080/auth/google/callback"

const (
	googleIssuer   = "https://accounts.google.com"
	flowCookie     = "bsc_google_flow"
	sessionCookie  = "bsc_session"
	attemptTimeout = 10 * time.Minute
	sessionTimeout = 8 * time.Hour
	googleTimeout  = 10 * time.Second
)

// googleSignIn gates reporting on current approvals and handles the Google OAuth flow.
type googleSignIn struct {
	store    *access.Store
	oauth    oauth2.Config
	verifier *oidc.IDTokenVerifier
}

// signedInEmailKey identifies the current account in a protected request context.
type signedInEmailKey struct{}

// WithGoogleSignIn wraps reports with Google sign-in and the operator allowlist.
// This configuration is for the localhost server; its cookies use loopback HTTP.
func WithGoogleSignIn(ctx context.Context, reports http.Handler, store *access.Store, clientID, secret string) (http.Handler, error) {
	ctx, cancel := context.WithTimeout(ctx, googleTimeout)
	defer cancel()
	// Discover Google's OAuth endpoints and public signing keys from its fixed issuer.
	// The HTTP client also bounds later background signing-key refreshes.
	ctx = oidc.ClientContext(ctx, &http.Client{Timeout: googleTimeout})
	provider, err := oidc.NewProvider(ctx, googleIssuer)
	if err != nil {
		return nil, err
	}
	auth := googleSignIn{
		store: store,
		oauth: oauth2.Config{
			ClientID: clientID, ClientSecret: secret, RedirectURL: GoogleLocalCallback,
			Endpoint: provider.Endpoint(), Scopes: []string{oidc.ScopeOpenID, "email"},
		},
		// The verifier checks the token signature, issuer, audience, and expiration.
		verifier: provider.Verifier(&oidc.Config{ClientID: clientID}),
	}
	return auth.routes(reports), nil
}

// routes exposes only the login endpoints and public stylesheet without a session.
func (a googleSignIn) routes(reports http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /login", func(w http.ResponseWriter, r *http.Request) {
		render(w, "login.html", nil)
	})
	mux.HandleFunc("POST /auth/google", a.start)
	mux.HandleFunc("GET /auth/google/callback", a.callback)
	mux.HandleFunc("POST /logout", a.logout)
	mux.Handle("GET /style.css", reports)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if cookie, err := r.Cookie(sessionCookie); err == nil {
			email, err := a.store.SessionEmail(r.Context(), cookie.Value)
			switch {
			case err == nil:
				ctx := context.WithValue(r.Context(), signedInEmailKey{}, email)
				reports.ServeHTTP(w, r.WithContext(ctx))
				return
			case !errors.Is(err, sql.ErrNoRows):
				serverError(w, err)
				return
			}
		}
		http.Redirect(w, r, "/login", http.StatusSeeOther)
	})

	protected := http.NewCrossOriginProtection().Handler(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		protected.ServeHTTP(w, r)
	})
}

// authCookie writes an opaque, HTTP-only localhost cookie or clears it when maxAge is negative.
func authCookie(w http.ResponseWriter, name, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name: name, Value: value, Path: "/", MaxAge: maxAge,
		HttpOnly: true, SameSite: http.SameSiteLaxMode,
	})
}

// start stores a short-lived attempt and redirects the browser to Google, using
// state to bind the callback and PKCE to protect the authorization code.
func (a googleSignIn) start(w http.ResponseWriter, r *http.Request) {
	attempt := access.Attempt{State: rand.Text(), Nonce: rand.Text(), Verifier: oauth2.GenerateVerifier()}
	token, err := a.store.StartAttempt(r.Context(), attempt, time.Now().Add(attemptTimeout))
	if err != nil {
		serverError(w, err)
		return
	}
	authCookie(w, flowCookie, token, int(attemptTimeout.Seconds()))
	target := a.oauth.AuthCodeURL(attempt.State, oauth2.S256ChallengeOption(attempt.Verifier),
		oidc.Nonce(attempt.Nonce), oauth2.SetAuthURLParam("prompt", "select_account"))
	http.Redirect(w, r, target, http.StatusSeeOther)
}

// callback consumes the browser's attempt, validates the Google identity, and
// creates an app session only for an approved account.
func (a googleSignIn) callback(w http.ResponseWriter, r *http.Request) {
	cookie, err := r.Cookie(flowCookie)
	query := r.URL.Query()
	if err != nil || query.Get("state") == "" {
		http.Error(w, "Sign-in did not complete. Start again at /login.", http.StatusBadRequest)
		return
	}
	attempt, err := a.store.TakeAttempt(r.Context(), cookie.Value, query.Get("state"))
	if errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "Sign-in expired or did not match this browser. Start again at /login.", http.StatusBadRequest)
		return
	}
	if err != nil {
		serverError(w, err)
		return
	}
	authCookie(w, flowCookie, "", -1)
	if query.Get("error") != "" || query.Get("code") == "" {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), googleTimeout)
	defer cancel()
	// Exchange sends the code and its original PKCE verifier to Google's token endpoint.
	token, err := a.oauth.Exchange(ctx, query.Get("code"), oauth2.VerifierOption(attempt.Verifier))
	if err != nil {
		http.Error(w, "Google sign-in could not be completed. Start again at /login.", http.StatusBadGateway)
		return
	}
	raw, _ := token.Extra("id_token").(string)
	identity, err := a.verifier.Verify(ctx, raw)
	if err != nil || identity.Nonce != attempt.Nonce || identity.Subject == "" {
		http.Error(w, "Google sign-in could not be verified.", http.StatusUnauthorized)
		return
	}
	var claims struct {
		Email         string `json:"email"`
		EmailVerified bool   `json:"email_verified"`
		Party         string `json:"azp"`
		HostedDomain  string `json:"hd"`
	}
	if err := identity.Claims(&claims); err != nil || !claims.EmailVerified || claims.Email == "" ||
		((len(identity.Audience) > 1 || claims.Party != "") && claims.Party != a.oauth.ClientID) {
		http.Error(w, "Google sign-in could not be verified.", http.StatusUnauthorized)
		return
	}
	// Google is authoritative for Gmail and Workspace addresses. An externally
	// hosted mailbox may have changed owners since Google first verified it.
	authoritativeEmail := claims.HostedDomain != "" || strings.HasSuffix(strings.ToLower(claims.Email), "@gmail.com")
	session, err := a.store.CreateSession(r.Context(), claims.Email, identity.Subject, authoritativeEmail, time.Now().Add(sessionTimeout))
	if errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "This Google account has not been approved. Contact the Sales Explorer operator or try another account at /login.\n\nGoogle account ID: "+identity.Subject, http.StatusForbidden)
		return
	}
	if err != nil {
		serverError(w, err)
		return
	}
	authCookie(w, sessionCookie, session, int(sessionTimeout.Seconds()))
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// logout invalidates the browser's app session without signing it out of Google.
func (a googleSignIn) logout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(sessionCookie); err == nil {
		if err := a.store.EndSession(r.Context(), cookie.Value); err != nil {
			serverError(w, err)
			return
		}
	}
	authCookie(w, sessionCookie, "", -1)
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}
