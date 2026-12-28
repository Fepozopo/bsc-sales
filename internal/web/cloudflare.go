package web

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/Fepozopo/bsc-sales/internal/access"
	"github.com/coreos/go-oidc/v3/oidc"
)

const (
	accessAssertion  = "Cf-Access-Jwt-Assertion"
	accessCertPath   = "/cdn-cgi/access/certs"
	accessKeyTimeout = 10 * time.Second
)

var accessTeamDomain = regexp.MustCompile(`^https://[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.cloudflareaccess\.com$`)

// WithCloudflareAccess requires a signed assertion from the configured HTTPS
// team domain and application audience, then applies the current local grant.
func WithCloudflareAccess(ctx context.Context, reports http.Handler, store *access.Store, issuer, audience string) (http.Handler, error) {
	if !accessTeamDomain.MatchString(issuer) {
		return nil, errors.New("set CF_ACCESS_TEAM_DOMAIN to https://<team>.cloudflareaccess.com")
	}
	if audience == "" || strings.TrimSpace(audience) != audience {
		return nil, errors.New("set CF_ACCESS_AUD to the Access application's AUD tag")
	}
	// go-oidc caches Cloudflare's JWKs and refreshes them on a key miss.
	// Bound refreshes and only fetch from the configured team endpoint.
	client := &http.Client{
		Timeout: accessKeyTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	keys := oidc.NewRemoteKeySet(oidc.ClientContext(ctx, client), issuer+accessCertPath)
	return cloudflareAccess(reports, store, keys, issuer, audience, time.Now), nil
}

// cloudflareAccess checks the assertion on every request before reading the
// approval database. The clock and key set also support offline verification tests.
func cloudflareAccess(reports http.Handler, store *access.Store, keys oidc.KeySet, issuer, audience string, now func() time.Time) http.Handler {
	// The verifier checks the signature, issuer, audience and expiry.
	verifier := oidc.NewVerifier(issuer, keys, &oidc.Config{
		ClientID: audience, SupportedSigningAlgs: []string{oidc.RS256}, Now: now,
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		assertions := r.Header.Values(accessAssertion)
		if len(assertions) != 1 || assertions[0] == "" {
			recordSignInFailure(w, "missing_or_multiple_access_assertions")
			http.Error(w, "Cloudflare Access sign-in required.", http.StatusUnauthorized)
			return
		}
		identity, err := verifier.Verify(r.Context(), assertions[0])
		if err != nil {
			recordSignInFailure(w, "invalid_access_assertion")
			http.Error(w, "Cloudflare Access sign-in required.", http.StatusUnauthorized)
			return
		}
		var claims struct {
			Email      string `json:"email"`
			Type       string `json:"type"`
			CommonName string `json:"common_name"`
			NotBefore  int64  `json:"nbf"`
			IssuedAt   int64  `json:"iat"`
		}
		current := now()
		// Cloudflare documents app tokens with an email and subject for users.
		// Check nbf strictly because go-oidc allows clock skew there.
		if err := identity.Claims(&claims); err != nil || claims.Type != "app" || claims.CommonName != "" ||
			strings.TrimSpace(identity.Subject) == "" || strings.TrimSpace(claims.Email) == "" ||
			!identity.Expiry.After(current) || claims.NotBefore > current.Unix() || claims.IssuedAt > current.Unix() {
			recordSignInFailure(w, "invalid_access_identity")
			http.Error(w, "Cloudflare Access user sign-in required.", http.StatusUnauthorized)
			return
		}

		account, err := store.ApprovedAccount(r.Context(), claims.Email, identity.Subject)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			recordSignInFailure(w, "account_not_approved")
			http.Error(w, fmt.Sprintf("This Cloudflare Access identity is not approved for Sales Explorer. Contact the Sales Explorer operator.\n\nEmail: %s\nCloudflare subject: %s",
				claims.Email, identity.Subject), http.StatusForbidden)
		case err != nil:
			serverError(w, "get_approved_account", err)
		default:
			serveAccountReports(w, r, reports, account)
		}
	})
}
