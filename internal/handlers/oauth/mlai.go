package oauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ML AI Code browser sign-in.
//
// ML AI Code has no API-key console: an account is connected by a browser
// consent that ends in a device token (mlaid_…). The CLI does this with a
// loopback PKCE flow (vendor/client-sdk/login.cjs in the official CLI), and the
// gateway reproduces the same protocol so the dashboard can offer the identical
// one-click sign-in:
//
//  1. gateway makes a verifier + challenge and a state nonce;
//  2. the browser opens
//     https://code.ml.ai/clients/auth?port&state&challenge&surface&label;
//  3. after consent the site redirects to http://127.0.0.1:<port>/callback?state=…&code=…
//  4. the gateway verifies the state, then POSTs
//     {"action":"exchange","code":…,"verifier":…} to /api/clients (unauthenticated)
//     and stores the returned `mlaid_…` device token on a connection row.
//
// There is no client secret and no refresh token: the device token is the
// credential the CLI itself persists, and its expiry travels with it.

const (
	// MLAISurface selects the client kind the site issues a token for; the CLI
	// uses "laptop", and the exchange response echoes the surface it was asked
	// for.
	MLAISurface = "laptop"
	// MLAISessionTTL bounds how long a started sign-in stays claimable.
	MLAISessionTTL = 15 * time.Minute
	// MLAIMaxSessions caps concurrent pending sign-ins.
	MLAIMaxSessions = 32
)

// MLAIServer is the origin that serves the consent page and the exchange. It is
// a variable only so tests can point the exchange at a local server; nothing in
// production reassigns it.
var MLAIServer = "https://code.ml.ai"

func setMLAIServer(origin string) { MLAIServer = origin }

// MLAIAuthorizeURL builds the consent URL for a pending sign-in.
func MLAIAuthorizeURL(port int, state, challenge, label string) string {
	q := url.Values{}
	q.Set("port", fmt.Sprintf("%d", port))
	q.Set("state", state)
	q.Set("challenge", challenge)
	q.Set("surface", MLAISurface)
	if strings.TrimSpace(label) == "" {
		label = "9router"
	}
	if len(label) > 60 {
		label = label[:60]
	}
	q.Set("label", label)
	return MLAIServer + "/clients/auth?" + q.Encode()
}

// MLAIVerifierAndChallenge returns the PKCE pair: a 32-byte base64url verifier
// and its S256 challenge, matching the CLI's encoding.
func MLAIVerifierAndChallenge() (verifier, challenge string, err error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", "", fmt.Errorf("mlai pkce: %w", err)
	}
	verifier = base64.RawURLEncoding.EncodeToString(raw)
	sum := sha256.Sum256([]byte(verifier))
	return verifier, base64.RawURLEncoding.EncodeToString(sum[:]), nil
}

// MLAIState returns the state nonce. The consent callback validates exactly
// /^[A-Za-z0-9_-]{32}$/ (the CLI builds it from 24 random bytes, which base64url
// renders as 32 characters), so the size is part of the protocol, not a style
// choice: 32 bytes would render as 43 characters and be refused.
func MLAIState() (string, error) {
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("mlai state: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

// MLAIDeviceToken is the credential the consent hands back.
type MLAIDeviceToken struct {
	Token     string
	ExpiresAt time.Time
	Email     string
	DeviceID  string
}

// ExchangeMLAICode redeems the callback code for a device token. The exchange
// is unauthenticated: the PKCE verifier is what proves the caller started the
// sign-in, so no bearer is sent.
func ExchangeMLAICode(ctx context.Context, client *http.Client, code, verifier string) (MLAIDeviceToken, error) {
	if client == nil {
		client = http.DefaultClient
	}
	payload, err := json.Marshal(map[string]string{
		"action":   "exchange",
		"code":     code,
		"verifier": verifier,
	})
	if err != nil {
		return MLAIDeviceToken{}, fmt.Errorf("mlai exchange: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, MLAIServer+"/api/clients", strings.NewReader(string(payload)))
	if err != nil {
		return MLAIDeviceToken{}, fmt.Errorf("mlai exchange: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	// The API is version-gated: without these the server answers "protocol_mismatch".
	req.Header.Set("X-MLAI-Client", MLAISurface)
	req.Header.Set("X-MLAI-Protocol", "1")
	req.Header.Set("X-MLAI-Version", "0.3.48")

	resp, err := client.Do(req)
	if err != nil {
		return MLAIDeviceToken{}, fmt.Errorf("mlai exchange: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return MLAIDeviceToken{}, fmt.Errorf("mlai exchange: read: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return MLAIDeviceToken{}, fmt.Errorf("mlai exchange: %d %s", resp.StatusCode, mlaiErrorText(raw))
	}

	var out struct {
		Token   string  `json:"token"`
		Expires float64 `json:"expires"`
		Surface string  `json:"surface"`
		Member  struct {
			Email string `json:"email"`
		} `json:"member"`
		DeviceID string `json:"deviceId"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return MLAIDeviceToken{}, fmt.Errorf("mlai exchange: non-JSON response")
	}
	if !strings.HasPrefix(out.Token, "mlaid_") {
		return MLAIDeviceToken{}, fmt.Errorf("mlai exchange: response carried no mlaid_ token")
	}
	if out.Surface != "" && out.Surface != MLAISurface {
		return MLAIDeviceToken{}, fmt.Errorf("mlai exchange: token was issued for surface %q, not %q", out.Surface, MLAISurface)
	}
	tok := MLAIDeviceToken{
		Token:    out.Token,
		Email:    out.Member.Email,
		DeviceID: out.DeviceID,
	}
	switch {
	case out.Expires > 1e12: // milliseconds
		tok.ExpiresAt = time.UnixMilli(int64(out.Expires))
	case out.Expires > 1e9: // seconds
		tok.ExpiresAt = time.Unix(int64(out.Expires), 0)
	}
	return tok, nil
}

// mlaiErrorText pulls a readable message out of an upstream error body.
func mlaiErrorText(body []byte) string {
	var out struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(body, &out)
	msg := out.Error.Message
	if msg == "" {
		msg = out.Message
	}
	if msg == "" {
		msg = string(body)
	}
	if len(msg) > 200 {
		msg = msg[:200] + "…"
	}
	return msg
}
