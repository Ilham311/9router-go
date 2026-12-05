package oauth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// freemilkStubFS is a minimal account-API stand-in: it answers one identity
// exchange the way api.milq.ai does, so the handler path is exercised without a
// network or a real IdP token.
func freemilkStub(t *testing.T, status int, body string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The gate header is mandatory: without it the real API answers 403, and
		// a stub that ignored that would let a regression through.
		if r.Header.Get("X-Client-Type") == "" {
			http.Error(w, `{"detail":"This client is not supported."}`, http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	orig := freemilkAccountAPIBase
	freemilkAccountAPIBase = srv.URL
	t.Cleanup(func() { freemilkAccountAPIBase = orig })
}

func TestFreeMilkExchangeRejectsMissingProvider(t *testing.T) {
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/api/oauth/freemilk/exchange",
		strings.NewReader(`{"identity_token":"x"}`))
	(&OAuthHandler{}).HandleFreeMilkExchange(rec, r)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}

func TestFreeMilkExchangeRejectsUnknownProvider(t *testing.T) {
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/api/oauth/freemilk/exchange",
		strings.NewReader(`{"provider":"github","identity_token":"x"}`))
	(&OAuthHandler{}).HandleFreeMilkExchange(rec, r)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}

func TestFreeMilkExchangeRefusalIsReportedAsUpstreamError(t *testing.T) {
	freemilkStub(t, http.StatusUnauthorized,
		`{"detail":"Invalid Google identity token"}`)
	_, err := freemilkExchangeIdentityToken(t.Context(), "google", "forged", nil)
	if err == nil {
		t.Fatal("a refused identity token was accepted")
	}
	// The upstream's own words are what the person needs; a generic wrapper
	// would not tell them to retry the sign-in.
	if !strings.Contains(err.Error(), "Invalid Google identity token") {
		t.Errorf("error dropped the upstream detail: %v", err)
	}
}

func TestFreeMilkExchangeReturnsThePair(t *testing.T) {
	freemilkStub(t, http.StatusOK,
		`{"access_token":"eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiIxIn0.c2ln","refresh_token":"rt","expires_in":3600}`)
	out, err := freemilkExchangeIdentityToken(t.Context(), "google", "good", nil)
	if err != nil {
		t.Fatalf("exchange: %v", err)
	}
	if out.AccessToken == "" || out.RefreshToken != "rt" || out.ExpiresIn != 3600 {
		t.Errorf("unexpected token pair: %+v", out)
	}
}

func TestFreeMilkExchangeRejectsAnEmptyAccessToken(t *testing.T) {
	// A 200 with no access_token must not be treated as a successful sign-in:
	// saving an empty credential would show a connection that can never serve.
	freemilkStub(t, http.StatusOK, `{"refresh_token":"rt"}`)
	if _, err := freemilkExchangeIdentityToken(t.Context(), "apple", "good", nil); err == nil {
		t.Fatal("an empty access token was accepted")
	}
}

func TestFreeMilkTokenRefusesGateValue(t *testing.T) {
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/api/oauth/freemilk/token",
		strings.NewReader(`{"token":"phone_code"}`))
	(&OAuthHandler{}).HandleFreeMilkToken(rec, r)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (pasting the header value must be refused)", rec.Code)
	}
}

func TestFreeMilkTokenClassifiesJWTAsAccount(t *testing.T) {
	if !freemilkTokenLooksLikeJWT("aaa.bbb.ccc") {
		t.Error("a three-segment value must classify as the account bearer")
	}
	for _, notJWT := range []string{"aaa.bbb", "aaa.bbb.", "opaque_key"} {
		if freemilkTokenLooksLikeJWT(notJWT) {
			t.Errorf("%q was classified as a JWT", notJWT)
		}
	}
}
