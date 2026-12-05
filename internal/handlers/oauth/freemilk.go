package oauth

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	json "encoding/json/v2"

	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
	"9router/proxy/internal/providers"
)

// FreeMilk (freemilk.ai, the "Milq" Mac/iOS app) account sign-in.
//
// The account API issues its bearer only for an Apple or Google identity token
// it can verify at the IdP, so a headless exchange is possible in principle:
//
//	POST {api}/auth/google {"identity_token": <Google ID token>}
//	POST {api}/auth/apple  {"identity_token": <Apple ID token>, "user_info": {...} optional}
//	  -> {"access_token": ..., "refresh_token": ..., "expires_in": ...}
//
// What is NOT possible headlessly is producing that identity token: the app's
// Google client is a restricted web client whose only registered redirect URI is
// the portal's, and Apple Sign In is bound to the app/portal. So this handler
// offers the two paths a person can actually complete:
//
//	POST /api/oauth/freemilk/exchange   the dashboard obtained an identity token
//	                                    by having the user sign in at Google/Apple
//	                                    and pastes it here; this exchanges it
//	POST /api/oauth/freemilk/token      the user pastes the account access token
//	                                    (or a gateway API key) copied from a
//	                                    signed-in Mac/iPhone; this saves it
//
// Both paths end in the same sealed connection row, so the executor never has to
// know which one produced the credential.
const (
	freemilkMaxBodyBytes = 1 << 16
	// freemilkExchangeTimeout bounds the IdP-verified exchange. The account API
	// answers only after it has checked the token against the IdP's keys, so a
	// few seconds of headroom is normal and a hang is a broken upstream.
	freemilkExchangeTimeout = 20 * time.Second
)

// freemilkAccountAPIBase is the account API root; a var so tests can point it
// at a fake upstream.
var freemilkAccountAPIBase = providers.FreeMilkAPIOrigin

// freemilkTokenResponse is the pair the account API returns on a successful
// identity exchange. Field names follow the app's MilqMobile2User.TokenResponse
// coding keys (access_token / refresh_token / expires_in), which the app decodes
// with convertFromSnakeCase.
type freemilkTokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int64  `json:"expires_in"`
}

// HandleFreeMilkExchange trades an Apple or Google identity token for the
// FreeMilk account bearer and saves a connection.
//
// POST /api/oauth/freemilk/exchange
//
// Body: {"provider":"google"|"apple","identity_token":"...", "user_info":{...}?}
func (h *OAuthHandler) HandleFreeMilkExchange(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		handlerutil.WriteJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var body struct {
		Provider      string         `json:"provider"`
		IdentityToken string         `json:"identity_token"`
		UserInfo      map[string]any `json:"user_info,omitempty"`
	}
	if r.Body != nil {
		if err := freemilkDecodeBody(io.LimitReader(r.Body, freemilkMaxBodyBytes), &body); err != nil {
			handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
	}
	provider := strings.ToLower(strings.TrimSpace(body.Provider))
	if provider != "google" && provider != "apple" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, `provider must be "google" or "apple"`)
		return
	}
	if strings.TrimSpace(body.IdentityToken) == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "identity_token is required")
		return
	}

	out, err := freemilkExchangeIdentityToken(r.Context(), provider, body.IdentityToken, body.UserInfo)
	if err != nil {
		log.Warn("oauth", "freemilk identity exchange failed", "provider", provider, "error", err)
		handlerutil.WriteJSONError(w, http.StatusBadGateway, err.Error())
		return
	}
	h.saveFreeMilkConnection(w, r, out, provider)
}

// HandleFreeMilkToken saves a credential the user copied from a signed-in app.
//
// POST /api/oauth/freemilk/token
//
// Body: {"token":"...","kind":"account"|"gateway-key","name":"..."}
//
// This is the path that always works: the app only ever shows tokens to a person
// who is signed in, so pasting one needs no browser and no registered redirect.
func (h *OAuthHandler) HandleFreeMilkToken(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		handlerutil.WriteJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	var body struct {
		Token string `json:"token"`
		Kind  string `json:"kind"`
		Name  string `json:"name,omitempty"`
	}
	if r.Body != nil {
		if err := freemilkDecodeBody(io.LimitReader(r.Body, freemilkMaxBodyBytes), &body); err != nil {
			handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
	}
	token := strings.TrimSpace(body.Token)
	if token == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "token is required")
		return
	}
	if problem := providers.FreeMilkCredentialProblem(token); problem != "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, problem)
		return
	}
	kind := strings.ToLower(strings.TrimSpace(body.Kind))
	switch kind {
	case "":
		// Classify from shape when the caller did not say: the account bearer
		// is a JWT, anything else is treated as a gateway key.
		if freemilkTokenLooksLikeJWT(token) {
			kind = "account"
		} else {
			kind = "gateway-key"
		}
	case "account", "gateway-key":
	default:
		handlerutil.WriteJSONError(w, http.StatusBadRequest, `kind must be "account" or "gateway-key"`)
		return
	}

	out := &freemilkTokenResponse{AccessToken: token}
	h.saveFreeMilkConnectionNamed(w, r, out, kind, body.Name)
}

// freemilkExchangeIdentityToken performs the IdP-verified exchange. The account
// API rejects a forged or foreign-audience token itself, so the only thing to
// distinguish here is a transport failure from a refusal.
func freemilkExchangeIdentityToken(ctx context.Context, provider, identityToken string, userInfo map[string]any) (*freemilkTokenResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, freemilkExchangeTimeout)
	defer cancel()

	payload := map[string]any{"identity_token": identityToken}
	if provider == "apple" && len(userInfo) > 0 {
		// Apple returns name and email only on the first authorization, so the
		// portal forwards whatever it was given. The account API treats the
		// object as optional.
		payload["user_info"] = userInfo
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("encode exchange body: %w", err)
	}

	url := freemilkAccountAPIBase + "/auth/" + provider
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("build exchange request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(providers.FreeMilkClientTypeHeader, providers.FreeMilkClientType)
	req.Header.Set("Accept", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("exchange request: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("read exchange response: %w", err)
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		// The account API's own wording is the useful part ("Invalid Google
		// identity token"): it tells a real refusal apart from a network
		// problem, and the person needs to know to retry the sign-in.
		return nil, fmt.Errorf("FreeMilk rejected the identity token: %s", freemilkErrorDetail(raw))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("FreeMilk exchange failed (%d): %s", resp.StatusCode, freemilkErrorDetail(raw))
	}

	var out freemilkTokenResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("decode exchange response: %w", err)
	}
	if out.AccessToken == "" {
		return nil, errors.New("FreeMilk exchange returned no access token")
	}
	return &out, nil
}

// freemilkErrorDetail pulls the `detail` string out of an account API error so
// the message a person sees is the upstream's own, not a generic wrapper.
func freemilkErrorDetail(raw []byte) string {
	var env struct {
		Detail any `json:"detail"`
	}
	if err := json.Unmarshal(raw, &env); err == nil && env.Detail != nil {
		if s, ok := env.Detail.(string); ok && s != "" {
			return s
		}
	}
	trimmed := strings.TrimSpace(string(raw))
	if len(trimmed) > 300 {
		trimmed = trimmed[:300] + "…"
	}
	if trimmed == "" {
		return "no response body"
	}
	return trimmed
}

// saveFreeMilkConnection persists the pair a successful exchange produced.
func (h *OAuthHandler) saveFreeMilkConnection(w http.ResponseWriter, r *http.Request, out *freemilkTokenResponse, provider string) {
	name := ""
	if provider != "" {
		name = "FreeMilk (" + provider + ")"
	}
	h.saveFreeMilkConnectionNamed(w, r, out, "account", name)
}

// saveFreeMilkConnectionNamed is the one write path both sign-in routes share.
//
// The credential goes in under both apiKey and accessToken, as free-pi's flow
// does: a manually created connection may carry only one of the two, and the
// executor reads req.APIKey.
func (h *OAuthHandler) saveFreeMilkConnectionNamed(w http.ResponseWriter, r *http.Request, out *freemilkTokenResponse, kind, name string) {
	if out == nil || out.AccessToken == "" {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "no FreeMilk credential to save")
		return
	}
	connID := "fm-" + shortHash(out.AccessToken)
	providerSpecific := map[string]any{
		"authMethod":             "token_or_idp_exchange",
		"freemilkCredentialKind": kind,
	}
	if out.ExpiresIn > 0 {
		providerSpecific["expiresAt"] = time.Now().Add(time.Duration(out.ExpiresIn) * time.Second).UTC().Format(time.RFC3339)
	}
	providerSpecific["freemilkModels"] = providers.FreeMilkModels

	data := map[string]any{
		"apiKey":               out.AccessToken,
		"accessToken":          out.AccessToken,
		"providerSpecificData": providerSpecific,
	}
	if out.RefreshToken != "" {
		data["refreshToken"] = out.RefreshToken
	}
	dataBytes, err := json.Marshal(data)
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to marshal connection data")
		return
	}

	connName := connectionDisplayName(providers.FreeMilkProviderID, name, "", connID)

	ctx := r.Context()
	existing, getErr := h.Repo.GetProviderConnectionByID(connID)
	if getErr == nil && existing != nil {
		if err := h.Repo.ReplaceProviderConnectionPayload(ctx, connID, connName, string(dataBytes)); err != nil {
			log.Error("oauth", "update freemilk connection failed", "conn", connID, "error", err)
			handlerutil.WriteJSONError(w, http.StatusInternalServerError, fmt.Sprintf("failed to save connection: %v", err))
			return
		}
		if existing.IsActive == 0 {
			_, _ = h.Repo.RawDB().ExecContext(ctx,
				"UPDATE providerConnections SET isActive = 1 WHERE id = ?", connID)
		}
	} else if err := h.createSealedConnection(ctx, connID, providers.FreeMilkProviderID, "oauth", connName, dataBytes); err != nil {
		log.Error("oauth", "save freemilk connection failed", "conn", connID, "error", err)
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, fmt.Sprintf("failed to save connection: %v", err))
		return
	}

	log.Info("oauth", "saved freemilk connection", "conn", connID, "kind", kind)
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"status":       "connected",
		"connectionId": connID,
		"credential":   kind,
		"models":       providers.FreeMilkModels,
	})
}

// freemilkDecodeBody reads a bounded body and unmarshals it. encoding/json/v2
// has no streaming decoder for this shape, and the caller has already bounded
// the read, so reading it whole is safe (AGENTS.md §4.G).
func freemilkDecodeBody(r io.Reader, dst any) error {
	raw, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, dst)
}

// freemilkTokenLooksLikeJWT is the coarse shape check shared with the executor:
// three non-empty dot-separated segments. It is a classifier, not a verifier.
func freemilkTokenLooksLikeJWT(token string) bool {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return false
	}
	for _, p := range parts {
		if p == "" {
			return false
		}
	}
	return true
}
