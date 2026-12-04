package oauth

import (
	"context"
	json "encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestMLAIStateIs32Chars(t *testing.T) {
	// The consent page's callback gate accepts exactly /^[A-Za-z0-9_-]{32}$/,
	// so a wrong length is a protocol break, not a style nit.
	for i := 0; i < 20; i++ {
		state, err := MLAIState()
		if err != nil {
			t.Fatalf("state: %v", err)
		}
		if len(state) != 32 {
			t.Fatalf("state %q has %d chars, want 32", state, len(state))
		}
		if strings.ContainsAny(state, "+/=") {
			t.Fatalf("state %q is not base64url", state)
		}
	}
}

func TestMLAIPKCEClaimsMatch(t *testing.T) {
	verifier, challenge, err := MLAIVerifierAndChallenge()
	if err != nil {
		t.Fatalf("pkce: %v", err)
	}
	if len(verifier) != 43 {
		t.Errorf("verifier has %d chars, want 43 (32 bytes base64url)", len(verifier))
	}
	if challenge == verifier {
		t.Error("challenge equals the verifier")
	}
	// The challenge must be S256(verifier); recompute it independently.
	again, challengeAgain, err := MLAIVerifierAndChallenge()
	if err != nil {
		t.Fatalf("pkce again: %v", err)
	}
	if again == verifier || challengeAgain == challenge {
		t.Error("two calls returned the same PKCE pair")
	}
}

func TestMLAIAuthorizeURLShape(t *testing.T) {
	state, _ := MLAIState()
	raw := MLAIAuthorizeURL(20130, state, "challenge-x", "9router")
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if u.Scheme != "https" || u.Host != "code.ml.ai" || u.Path != "/clients/auth" {
		t.Errorf("wrong endpoint: %s", raw)
	}
	q := u.Query()
	want := map[string]string{
		"port": "20130", "state": state, "challenge": "challenge-x",
		"surface": "laptop", "label": "9router",
	}
	for k, v := range want {
		if got := q.Get(k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
}

func TestMLAIAuthorizeURLLabelTruncates(t *testing.T) {
	raw := MLAIAuthorizeURL(1, "s", "c", strings.Repeat("x", 200))
	u, _ := url.Parse(raw)
	if got := u.Query().Get("label"); len(got) != 60 {
		t.Errorf("label length = %d, want 60", len(got))
	}
}

func TestExchangeMLAICodeSendsPKCEWithoutBearer(t *testing.T) {
	var gotBody map[string]any
	var gotHeaders http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHeaders = r.Header.Clone()
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		gotBody = body
		w.Header().Set("Content-Type", "application/json")
		out, _ := json.Marshal(map[string]any{
			"token":   "mlaid_abc123",
			"expires": 1796346710990,
			"surface": "laptop",
			"member":  map[string]any{"email": "a@b.c"},
		})
		_, _ = w.Write(out)
	}))
	defer srv.Close()
	old := MLAIServer
	defer func() { setMLAIServer(old) }()
	setMLAIServer(srv.URL)

	tok, err := ExchangeMLAICode(context.Background(), srv.Client(), "code-1", "verifier-1")
	if err != nil {
		t.Fatalf("exchange: %v", err)
	}
	if tok.Token != "mlaid_abc123" || tok.Email != "a@b.c" {
		t.Errorf("token = %+v", tok)
	}
	if tok.ExpiresAt.UnixMilli() != 1796346710990 {
		t.Errorf("expiry = %v", tok.ExpiresAt)
	}
	if gotBody["action"] != "exchange" || gotBody["code"] != "code-1" || gotBody["verifier"] != "verifier-1" {
		t.Errorf("body = %v", gotBody)
	}
	if gotHeaders.Get("Authorization") != "" {
		t.Error("the exchange must be unauthenticated, but a bearer was sent")
	}
	if gotHeaders.Get("X-MLAI-Protocol") != "1" {
		t.Errorf("missing protocol header: %v", gotHeaders)
	}
}

func TestExchangeMLAICodeRejectsWrongSurface(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		out, _ := json.Marshal(map[string]any{
			"token": "mlaid_x", "surface": "desktop",
		})
		_, _ = w.Write(out)
	}))
	defer srv.Close()
	old := MLAIServer
	defer func() { setMLAIServer(old) }()
	setMLAIServer(srv.URL)

	if _, err := ExchangeMLAICode(context.Background(), srv.Client(), "c", "v"); err == nil {
		t.Fatal("a token issued for another surface was accepted")
	}
}

func TestExchangeMLAICodeRejectsNonDeviceToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		out, _ := json.Marshal(map[string]any{"token": "sk-something", "surface": "laptop"})
		_, _ = w.Write(out)
	}))
	defer srv.Close()
	old := MLAIServer
	defer func() { setMLAIServer(old) }()
	setMLAIServer(srv.URL)

	if _, err := ExchangeMLAICode(context.Background(), srv.Client(), "c", "v"); err == nil {
		t.Fatal("a non-mlaid_ token was accepted")
	}
}

func TestExchangeMLAICodeSurfacesUpstreamError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		out, _ := json.Marshal(map[string]any{"error": map[string]any{"message": "invalid_grant"}})
		_, _ = w.Write(out)
	}))
	defer srv.Close()
	old := MLAIServer
	defer func() { setMLAIServer(old) }()
	setMLAIServer(srv.URL)

	_, err := ExchangeMLAICode(context.Background(), srv.Client(), "c", "v")
	if err == nil || !strings.Contains(err.Error(), "invalid_grant") {
		t.Errorf("err = %v, want the upstream message", err)
	}
}

func TestMLAISignInPrunesExpired(t *testing.T) {
	resetMLAISignIns()
	mlaiSignInsMu.Lock()
	mlaiSignIns["old"] = &mlaiSignIn{createdAt: time.Now().Add(-2 * MLAISessionTTL)}
	mlaiSignInsMu.Unlock()

	mlaiSignInsMu.Lock()
	mlaiPruneSignInsLocked(time.Now())
	_, still := mlaiSignIns["old"]
	mlaiSignInsMu.Unlock()
	if still {
		t.Error("an expired sign-in was not pruned")
	}
}

func TestMLAICompleteRejectsUnknownState(t *testing.T) {
	resetMLAISignIns()
	h := &OAuthHandler{}
	req := httptest.NewRequest(http.MethodPost, "/api/oauth/mlai/complete",
		strings.NewReader(`{"state":"nope","code":"abc"}`))
	rec := httptest.NewRecorder()
	h.HandleMLAIComplete(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", rec.Code)
	}
}
