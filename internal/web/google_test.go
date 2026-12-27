package web

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Fepozopo/bsc-sales/internal/access"
	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"golang.org/x/oauth2"
)

// TestGoogleSignIn verifies the browser flow with a local token endpoint,
// checks that sign-out is offered on reports, and verifies session revocation.
func TestGoogleSignIn(t *testing.T) {
	ctx := t.Context()
	store, err := access.Open(ctx, filepath.Join(t.TempDir(), "access.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	const email = "pilot@example.com"
	const subject = "12345"
	if err := store.SetApproval(ctx, email, "", true); err != nil {
		t.Fatal(err)
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	// Sign a fixture ID token so the app exercises the real OIDC verifier.
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, nil)
	if err != nil {
		t.Fatal(err)
	}

	const clientID = "local-client"
	var authRequest atomic.Value
	tokenEndpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := authRequest.Load().(url.Values)
		verifier := sha256.Sum256([]byte(r.FormValue("code_verifier")))
		if r.FormValue("code") != "google-code" || r.FormValue("redirect_uri") != GoogleLocalCallback ||
			base64.RawURLEncoding.EncodeToString(verifier[:]) != query.Get("code_challenge") {
			t.Error("token exchange did not send the code, redirect URI and matching PKCE verifier")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		raw, err := jwt.Signed(signer).Claims(jwt.Claims{
			Issuer: googleIssuer, Subject: subject, Audience: jwt.Audience{clientID},
			Expiry: jwt.NewNumericDate(time.Now().Add(time.Minute)),
		}).Claims(map[string]any{
			"email": email, "email_verified": true, "nonce": query.Get("nonce"),
		}).Serialize()
		if err != nil {
			t.Errorf("sign test token: %v", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if _, err := fmt.Fprintf(w, `{"access_token":"test-token","id_token":%q}`, raw); err != nil {
			t.Errorf("write test token response: %v", err)
		}
	}))
	t.Cleanup(tokenEndpoint.Close)
	a := googleSignIn{
		store: store,
		oauth: oauth2.Config{
			ClientID: clientID, ClientSecret: "test-secret", RedirectURL: GoogleLocalCallback,
			Endpoint: oauth2.Endpoint{
				AuthURL: "https://accounts.google.com/o/oauth2/v2/auth", TokenURL: tokenEndpoint.URL,
				AuthStyle: oauth2.AuthStyleInParams,
			},
		},
		verifier: oidc.NewVerifier(googleIssuer, &oidc.StaticKeySet{PublicKeys: []crypto.PublicKey{&key.PublicKey}}, &oidc.Config{ClientID: clientID}),
	}
	db := testDB(t)
	h := a.routes(NewHandler(db))

	request := func(method, path string, cookie *http.Cookie, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, nil)
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s: got %d, want %d: %s", path, w.Code, want, w.Body)
		}
		return w
	}
	begin := func() (*http.Cookie, string) {
		t.Helper()
		start := request(http.MethodPost, "/auth/google", nil, http.StatusSeeOther)
		location, err := url.Parse(start.Header().Get("Location"))
		if err != nil {
			t.Fatal(err)
		}
		query := location.Query()
		authRequest.Store(query)
		if query.Get("code_challenge_method") != "S256" || query.Get("nonce") == "" || query.Get("state") == "" {
			t.Fatal("Google redirect is missing PKCE, state or nonce")
		}
		return start.Result().Cookies()[0], "/auth/google/callback?code=google-code&state=" + query.Get("state")
	}

	request(http.MethodGet, "/invoices/123", nil, http.StatusSeeOther)
	flow, callback := begin()
	request(http.MethodGet, "/auth/google/callback?code=google-code&state=invalid", flow, http.StatusBadRequest)
	request(http.MethodGet, callback, flow, http.StatusForbidden)
	request(http.MethodGet, callback, flow, http.StatusBadRequest)
	if err := store.SetApproval(ctx, email, subject, true); err != nil {
		t.Fatal(err)
	}
	flow, callback = begin()
	signedIn := request(http.MethodGet, callback, flow, http.StatusSeeOther)
	var session *http.Cookie
	for _, c := range signedIn.Result().Cookies() {
		if c.Name == sessionCookie && c.Value != "" && c.HttpOnly && c.SameSite == http.SameSiteLaxMode {
			session = c
		}
	}
	if session == nil {
		t.Fatal("successful sign-in did not set an HTTP-only session cookie")
	}
	report := request(http.MethodGet, "/invoices", session, http.StatusOK)
	header, _, _ := strings.Cut(report.Body.String(), "</header>")
	requireText(t, header, email, `method="post" action="/logout"`, "Sign out")
	if strings.Contains(getPage(t, NewPreviewHandler(db), "/invoices", http.StatusOK), `action="/logout"`) {
		t.Error("local preview unexpectedly offers sign-out")
	}
	logout := request(http.MethodPost, "/logout", session, http.StatusSeeOther)
	if logout.Header().Get("Location") != "/login" {
		t.Errorf("sign-out redirects to %q, want /login", logout.Header().Get("Location"))
	}
	request(http.MethodGet, "/invoices", session, http.StatusSeeOther)

	// Keep a separate active session to exercise operator revocation.
	token, err := store.CreateSession(ctx, email, subject, false, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetApproval(ctx, email, "", false); err != nil {
		t.Fatal(err)
	}
	request(http.MethodGet, "/invoices", &http.Cookie{Name: sessionCookie, Value: token}, http.StatusSeeOther)
}
