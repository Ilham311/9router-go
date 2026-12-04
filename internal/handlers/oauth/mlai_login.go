package oauth

import (
	"context"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
)

// mlaiSignIn is one pending browser sign-in: the PKCE verifier the exchange
// needs, the state it must be claimed with, and the result once the callback
// lands. The dashboard opens the consent URL, pastes (or redirects with) the
// code, and polls until this record carries a token.
type mlaiSignIn struct {
	verifier  string
	state     string
	createdAt time.Time
	done      bool
	failedAt  time.Time
	err       string
	token     MLAIDeviceToken
}

var (
	mlaiSignInsMu sync.Mutex
	mlaiSignIns   = map[string]*mlaiSignIn{} // state -> sign-in
)

// resetMLAISignIns clears pending sign-ins; tests use it.
func resetMLAISignIns() {
	mlaiSignInsMu.Lock()
	mlaiSignIns = map[string]*mlaiSignIn{}
	mlaiSignInsMu.Unlock()
}

func mlaiPruneSignInsLocked(now time.Time) {
	for state, s := range mlaiSignIns {
		if now.Sub(s.createdAt) > MLAISessionTTL {
			delete(mlaiSignIns, state)
		}
	}
}

// HandleMLAIAuthorize starts a sign-in and returns the consent URL.
// GET /api/oauth/mlai/authorize
func (h *OAuthHandler) HandleMLAIAuthorize(w http.ResponseWriter, r *http.Request) {
	verifier, challenge, err := MLAIVerifierAndChallenge()
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to start sign-in")
		return
	}
	state, err := MLAIState()
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to start sign-in")
		return
	}

	// The consent page redirects to a loopback port. The CLI's own listener
	// picks a free one; the gateway has none to offer (the dashboard is often
	// behind a proxy), so it names the port the operator is expected to have
	// free — the same listener the dashboard callback page uses. The redirect
	// is informational: the site shows the code on-screen as well, and the
	// dashboard's paste field is what actually completes the exchange.
	port := 20130

	now := time.Now()
	mlaiSignInsMu.Lock()
	mlaiPruneSignInsLocked(now)
	if len(mlaiSignIns) >= MLAIMaxSessions {
		// Evict the oldest pending entry rather than refusing every new login.
		var oldestState string
		var oldest time.Time
		for s, signIn := range mlaiSignIns {
			if oldestState == "" || signIn.createdAt.Before(oldest) {
				oldestState, oldest = s, signIn.createdAt
			}
		}
		delete(mlaiSignIns, oldestState)
	}
	mlaiSignIns[state] = &mlaiSignIn{verifier: verifier, state: state, createdAt: now}
	mlaiSignInsMu.Unlock()

	authURL := MLAIAuthorizeURL(port, state, challenge, "9router")
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"success":     true,
		"url":         authURL,
		"authUrl":     authURL,
		"redirectUrl": authURL,
		"state":       state,
		"port":        port,
	})
}

// HandleMLAIComplete finishes a sign-in with the code the consent page showed.
// POST /api/oauth/mlai/complete  {"state":"…","code":"…"}
func (h *OAuthHandler) HandleMLAIComplete(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "failed to read request body")
		return
	}
	var body struct {
		State string `json:"state"`
		Code  string `json:"code"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	code := cleanAuthCode(body.Code)
	state := strings.TrimSpace(body.State)
	if state == "" || code == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing state or code")
		return
	}

	mlaiSignInsMu.Lock()
	mlaiPruneSignInsLocked(time.Now())
	signIn, ok := mlaiSignIns[state]
	mlaiSignInsMu.Unlock()
	if !ok {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "sign-in expired — start again")
		return
	}
	if signIn.done {
		handlerutil.WriteJSONError(w, http.StatusConflict, "sign-in already completed")
		return
	}

	tok, err := ExchangeMLAICode(r.Context(), http.DefaultClient, code, signIn.verifier)
	if err != nil {
		mlaiSignInsMu.Lock()
		signIn.failedAt = time.Now()
		signIn.err = err.Error()
		mlaiSignInsMu.Unlock()
		log.Warn("oauth", "mlai exchange failed", "error", err)
		handlerutil.WriteJSONError(w, http.StatusBadGateway, err.Error())
		return
	}
	mlaiSignInsMu.Lock()
	signIn.done = true
	signIn.token = tok
	mlaiSignInsMu.Unlock()

	if err := h.storeMLAIConnection(r.Context(), tok); err != nil {
		log.Error("oauth", "save mlai connection failed", "error", err)
		handlerutil.WriteJSONError(w, http.StatusInternalServerError, "failed to save connection")
		return
	}
	delete(mlaiSignIns, state)

	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"email":   tok.Email,
	})
}

// storeMLAIConnection writes the device token to a provider connection.
//
// authType is "apikey" on purpose: the chat resolver reads `data.apiKey` for
// that auth type, and a device token is used exactly like one (ForwardMLAI
// trades it for a per-model run token). The row's `email`/`expiresAt` let the
// dashboard show the account and warn before the token lapses.
func (h *OAuthHandler) storeMLAIConnection(ctx context.Context, tok MLAIDeviceToken) error {
	if h.Repo == nil {
		return fmt.Errorf("no repository")
	}
	identity := tok.Email
	if identity == "" {
		identity = tok.DeviceID
	}
	connID := "mlai-" + shortHash(identity)
	if identity == "" {
		connID = "mlai-" + shortHash(tok.Token)
	}
	name := connectionDisplayName("mlai", "", tok.Email, "ML AI Code")

	dataMap := map[string]any{
		"apiKey": tok.Token,
	}
	if tok.Email != "" {
		dataMap["email"] = tok.Email
	}
	if tok.DeviceID != "" {
		dataMap["deviceId"] = tok.DeviceID
	}
	if !tok.ExpiresAt.IsZero() {
		dataMap["expiresAt"] = tok.ExpiresAt.UTC().Format(time.RFC3339)
	}
	dataBytes, err := json.Marshal(dataMap)
	if err != nil {
		return err
	}

	existing, _ := h.Repo.GetProviderConnectionByID(connID)
	if existing != nil {
		return h.Repo.ReplaceProviderConnectionPayload(ctx, connID, name, string(dataBytes))
	}
	priority := h.Repo.ResolveDefaultPriority(ctx, "mlai")
	return h.Repo.CreateProviderConnectionFull(ctx, connID, "mlai", "apikey", name, &priority, string(dataBytes))
}
