package web

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/Fepozopo/bsc-sales/internal/access"
	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

const (
	testAccessIssuer = "https://pilot.cloudflareaccess.com"
	testAccessAUD    = "pilot-audience"
)

var testAccessNow = time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

// testAccess wraps reports with real JWT verification and a local HTTPS key server.
func testAccess(t *testing.T, reports http.Handler, store *access.Store) (http.Handler, jose.Signer) {
	t.Helper()
	signer, key := testAccessKey(t)
	certs := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != accessCertPath {
			http.NotFound(w, r)
			return
		}
		if err := json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{key}}); err != nil {
			t.Errorf("write public keys: %v", err)
		}
	}))
	t.Cleanup(certs.Close)
	keys := oidc.NewRemoteKeySet(oidc.ClientContext(t.Context(), certs.Client()), certs.URL+accessCertPath)
	return cloudflareAccess(reports, store, keys, testAccessIssuer, testAccessAUD, func() time.Time { return testAccessNow }), signer
}

// testAccessKey creates an ephemeral signer and its matching published JWK.
func testAccessKey(t *testing.T) (jose.Signer, jose.JSONWebKey) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	const keyID = "pilot-key"
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key},
		(&jose.SignerOptions{}).WithHeader("kid", keyID))
	if err != nil {
		t.Fatal(err)
	}
	return signer, jose.JSONWebKey{Key: &key.PublicKey, KeyID: keyID, Algorithm: string(jose.RS256), Use: "sig"}
}

// testAccessToken signs a synthetic human app token, replacing claims for negative cases.
func testAccessToken(t *testing.T, signer jose.Signer, email, subject string, overrides map[string]any) string {
	t.Helper()
	raw, err := jwt.Signed(signer).Claims(map[string]any{
		"iss": testAccessIssuer, "aud": []string{testAccessAUD}, "type": "app",
		"sub": subject, "email": email, "exp": testAccessNow.Add(time.Hour).Unix(),
		"nbf": testAccessNow.Unix(), "iat": testAccessNow.Unix(),
	}).Claims(overrides).Serialize()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// TestCloudflareAccess checks JWT validation and first-sign-in enrollment
// through HTTP, including immediate revocation and grant removal on rebinding.
func TestCloudflareAccess(t *testing.T) {
	ctx := t.Context()
	store, err := access.Open(ctx, filepath.Join(t.TempDir(), "pilot-access.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	const email, subject = "pilot@example.com", "pilot-subject"
	handler, signer := testAccess(t, NewHandler(testDB(t), HotSheetCache{}), store)
	unknownSigner, _ := testAccessKey(t)
	valid := testAccessToken(t, signer, email, subject, nil)
	request := func(path string, assertions []string, want int) string {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("Cf-Access-Authenticated-User-Email", email)
		r.AddCookie(&http.Cookie{Name: "CF_Authorization", Value: valid})
		for _, assertion := range assertions {
			r.Header.Add(accessAssertion, assertion)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != want || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: status %d, cache %q; want %d and no-store", path, w.Code, w.Header().Get("Cache-Control"), want)
		}
		return w.Body.String()
	}

	body := request("/", []string{valid}, http.StatusForbidden)
	requireText(t, body, email)
	excludeText(t, body, subject)
	if err := store.SetApproval(ctx, email, "", true); err != nil {
		t.Fatal(err)
	}
	if err := store.SetSalesScope(ctx, email, access.SalesScope{All: true}); err != nil {
		t.Fatal(err)
	}
	const invoice = "/invoices/000101"
	for _, tc := range []struct {
		name       string
		assertions []string
	}{
		{"missing header even with email header and cookie", nil},
		{"malformed", []string{"not-a-jwt"}},
		{"duplicate", []string{valid, valid}},
		{"untrusted signature", []string{testAccessToken(t, unknownSigner, email, subject, nil)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			excludeText(t, request(invoice, tc.assertions, http.StatusUnauthorized), email, subject, "Counter display box")
		})
	}
	for _, tc := range []struct {
		name, claim string
		value       any
	}{
		{"wrong issuer", "iss", "https://other.cloudflareaccess.com"},
		{"wrong audience", "aud", []string{"other-audience"}},
		{"expired", "exp", testAccessNow.Add(-time.Second).Unix()},
		{"expires now", "exp", testAccessNow.Unix()},
		{"missing expiry", "exp", nil},
		{"not yet valid", "nbf", testAccessNow.Add(time.Second).Unix()},
		{"issued in future", "iat", testAccessNow.Add(time.Second).Unix()},
		{"global session token", "type", "org"},
		{"service token", "common_name", "service.access"},
		{"missing subject", "sub", ""},
		{"missing email", "email", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			token := testAccessToken(t, signer, email, subject, map[string]any{tc.claim: tc.value})
			excludeText(t, request(invoice, []string{token}, http.StatusUnauthorized), email, subject, "Counter display box")
		})
	}

	accounts, err := store.ListAccounts(ctx)
	if err != nil || len(accounts) != 1 || !accounts[0].Pending {
		t.Fatalf("invalid assertions must leave the approval pending: accounts=%+v, err=%v", accounts, err)
	}
	requireText(t, request(invoice, []string{valid}, http.StatusOK), "Counter display box", `href="/cdn-cgi/access/logout"`)
	accounts, err = store.ListAccounts(ctx)
	if err != nil || len(accounts) != 1 || accounts[0].Pending {
		t.Fatalf("verified sign-in must bind the approval: accounts=%+v, err=%v", accounts, err)
	}
	if err := store.SetApproval(ctx, email, "", true); err != nil {
		t.Fatal(err)
	}
	const replacement = "replacement-subject"
	other := testAccessToken(t, signer, email, replacement, nil)
	body = request(invoice, []string{other}, http.StatusForbidden)
	requireText(t, body, email)
	excludeText(t, body, subject, replacement, "Counter display box")
	if err := store.SetApproval(ctx, email, replacement, true); err == nil {
		t.Fatal("replaced an existing subject without revocation")
	}
	request(invoice, []string{valid}, http.StatusOK)
	if err := store.SetApproval(ctx, email, "", false); err != nil {
		t.Fatal(err)
	}
	request(invoice, []string{valid}, http.StatusForbidden)
	if err := store.SetApproval(ctx, email, replacement, true); err != nil {
		t.Fatal(err)
	}
	request(invoice, []string{other}, http.StatusNotFound)
	request(invoice, []string{valid}, http.StatusForbidden)
}
