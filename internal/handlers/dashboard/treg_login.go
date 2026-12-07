package dashboard

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/providers"
)

// treg.to sign-in is a device-code handshake, not an OAuth redirect:
//
//	POST {base}/auth/cli/start       → {login_id, code}
//	(the person opens {base}/login?cli=<login_id> and types <code>)
//	GET  {base}/auth/cli/poll?login_id=… → {status:"pending"}
//	                                      → {token, email, active_org}
//
// The CLI runs that loop on the operator's machine. Here it runs on the
// GATEWAY, so the minted team token is written straight into a provider
// connection and never reaches the browser: the dashboard only relays the
// pairing code and the poll status. That is what makes "log in to treg" work on
// a headless server with no browser and no `treg` binary installed.
//
// The one step the gateway cannot do is the human approval on treg.to: the
// approve route requires a browser session, so the person completes it there.

const (
	tregDefaultBaseURL = "https://treg.to"

	// tregLoginTTL bounds how long a started login may still be completed. The
	// CLI polls for 180 s; the gateway keeps the entry a little longer so a slow
	// approval still lands, and then it is dropped so a forgotten code cannot be
	// redeemed hours later.
	tregLoginTTL = 5 * time.Minute

	// tregPollTimeout bounds one poll upstream. The status read is cheap and the
	// dashboard polls it on a timer, so a hung upstream must not hold the
	// request open past this.
	tregPollTimeout = 15 * time.Second
)

// tregLogin is one in-flight device-code sign-in. Finished is set when the
// registry handed back a token and the connection was stored; the entry is then
// kept only long enough for the dashboard's next poll to read the result.
type tregLogin struct {
	loginID   string
	code      string
	baseURL   string
	name      string
	createdAt time.Time
	finished  bool
	// result is what the last successful poll reported (email + team), kept so
	// the UI can name the account it just added.
	email  string
	org    string
	connID string
	// errText is the last terminal failure, so the dashboard can stop polling.
	errText string
}

// tregLoginStore is the process-wide set of in-flight sign-ins, keyed by
// login_id. In memory on purpose: a device-code flow is one operator's five
// minutes, and a restart invalidates a pending code anyway.
type tregLoginStore struct {
	mu    sync.Mutex
	flows map[string]*tregLogin
}

var defaultTregLogins = &tregLoginStore{flows: make(map[string]*tregLogin)}

// tregLogins is a test seam: a handler built with a store of its own does not
// share state with the package-level default.
func (h *DashboardHandler) tregLogins() *tregLoginStore {
	if h.tregLoginState != nil {
		return h.tregLoginState
	}
	return defaultTregLogins
}

// start records a new flow and drops every expired one.
func (s *tregLoginStore) start(flow *tregLogin) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for id, f := range s.flows {
		if now.Sub(f.createdAt) > tregLoginTTL {
			delete(s.flows, id)
		}
	}
	s.flows[flow.loginID] = flow
}

func (s *tregLoginStore) get(loginID string) *tregLogin {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.flows[loginID]
	if f == nil || time.Since(f.createdAt) > tregLoginTTL {
		return nil
	}
	return f
}

// claim atomically marks a flow finished, so two concurrent polls cannot both
// store a connection for the same login.
func (s *tregLoginStore) claim(loginID string) (*tregLogin, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.flows[loginID]
	if f == nil || f.finished || time.Since(f.createdAt) > tregLoginTTL {
		return nil, false
	}
	f.finished = true
	return f, true
}

func (s *tregLoginStore) fail(loginID, msg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if f := s.flows[loginID]; f != nil {
		f.errText = msg
	}
}

// tregBaseURL is the registry this gateway signs in to: the TREG_BASE_URL
// environment override first (a self-hosted registry), then the provider
// entry, then production. There is no settings field for it: one gateway signs
// in to one registry, and a per-request host here would be an SSRF primitive.
func (h *DashboardHandler) tregBaseURL() string {
	if v := strings.TrimSpace(os.Getenv("TREG_BASE_URL")); v != "" {
		return strings.TrimRight(v, "/")
	}
	if cfg, ok := providers.KnownProviders["treg"]; ok && cfg.BaseURL != "" {
		return strings.TrimRight(cfg.BaseURL, "/")
	}
	return tregDefaultBaseURL
}

// registryDo performs one unauthenticated registry request. Package-level so a
// test can stub it; production uses directProbeClient, which ignores the
// operator's proxy allowlist — the same choice validateTregKey makes.
var tregRegistryDo = func(ctx context.Context, method, rawURL string, headers map[string]string, body []byte) (int, http.Header, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, rawURL, bytes.NewReader(body))
	if err != nil {
		return 0, nil, nil, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := directProbeClient.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return resp.StatusCode, resp.Header, nil, err
	}
	return resp.StatusCode, resp.Header, data, nil
}

type tregStartResponse struct {
	LoginID string `json:"login_id"`
	Code    string `json:"code"`
	Login   string `json:"login_url,omitempty"`
}

// HandleTregLoginStart handles POST /api/providers/treg/login/start.
//
// Body: {name?} — the display name the resulting connection is stored under.
// Answer: {login_id, code, login_url, expires_in_s}. The token is never part of
// this answer; it arrives at the poll and is written server-side.
func (h *DashboardHandler) HandleTregLoginStart(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	if body, readErr := io.ReadAll(io.LimitReader(r.Body, 16*1024)); readErr == nil && len(body) > 0 {
		_ = json.Unmarshal(body, &req)
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = "treg account"
	}

	base := h.tregBaseURL()
	status, _, body, err := tregRegistryDo(r.Context(), http.MethodPost, base+"/auth/cli/start",
		map[string]string{"Accept": "application/json", "Content-Type": "application/json"}, []byte("{}"))
	if err != nil {
		handlerutil.WriteJSONError(w, http.StatusBadGateway, fmt.Sprintf("could not reach treg: %v", err))
		return
	}
	var start tregStartResponse
	if status != http.StatusOK {
		handlerutil.WriteJSONError(w, status, fmt.Sprintf("treg refused to start a login (%d): %s", status, strings.TrimSpace(string(body))))
		return
	}
	if err := json.Unmarshal(body, &start); err != nil || start.LoginID == "" {
		handlerutil.WriteJSONError(w, http.StatusBadGateway, "treg returned an unreadable login start")
		return
	}

	loginURL := base + "/login?cli=" + url.QueryEscape(start.LoginID)
	h.tregLogins().start(&tregLogin{
		loginID:   start.LoginID,
		code:      start.Code,
		baseURL:   base,
		name:      name,
		createdAt: time.Now(),
	})
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"login_id":     start.LoginID,
		"code":         start.Code,
		"login_url":    loginURL,
		"expires_in_s": int(tregLoginTTL.Seconds()),
		"poll_after_s": 2,
	})
}

type tregPollResponse struct {
	Status    string `json:"status"`
	Token     string `json:"token"`
	Email     string `json:"email"`
	ActiveOrg string `json:"active_org"`
	Detail    string `json:"detail"`
}

// HandleTregLoginPoll handles GET /api/providers/treg/login/poll?login_id=…
//
// Each call asks the registry once. A pending answer returns {status:"pending"};
// the first successful answer stores a treg connection with the minted token and
// returns {status:"complete", email, team, connection_id}. The token is not in
// this answer — the browser never sees it.
func (h *DashboardHandler) HandleTregLoginPoll(w http.ResponseWriter, r *http.Request) {
	loginID := strings.TrimSpace(r.URL.Query().Get("login_id"))
	if loginID == "" {
		handlerutil.WriteJSONError(w, http.StatusBadRequest, "missing login_id")
		return
	}
	flow := h.tregLogins().get(loginID)
	if flow == nil {
		handlerutil.WriteJSONError(w, http.StatusGone, "this login expired — start a new one")
		return
	}
	if flow.finished {
		if flow.errText != "" {
			handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"status": "error", "message": flow.errText})
			return
		}
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
			"status":        "complete",
			"email":         flow.email,
			"team":          flow.org,
			"connection_id": flow.connID,
		})
		return
	}

	// pollURL is relative to the SAME registry the login started against, so a
	// self-hosted override cannot half-work (start on A, poll on B).
	pollURL := flow.baseURL + "/auth/cli/poll?login_id=" + url.QueryEscape(loginID)
	status, _, body, err := tregRegistryDo(r.Context(), http.MethodGet, pollURL,
		map[string]string{"Accept": "application/json"}, nil)
	if err != nil {
		handlerutil.WriteJSON(w, http.StatusBadGateway, map[string]any{"status": "pending", "message": err.Error()})
		return
	}
	if status >= 400 {
		msg := strings.TrimSpace(string(body))
		h.tregLogins().fail(loginID, fmt.Sprintf("treg poll failed (%d): %s", status, msg))
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"status": "error", "message": fmt.Sprintf("treg poll failed (%d): %s", status, msg)})
		return
	}
	var poll tregPollResponse
	if err := json.Unmarshal(body, &poll); err != nil {
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"status": "pending"})
		return
	}
	if poll.Token == "" {
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"status": "pending"})
		return
	}

	claimed, ok := h.tregLogins().claim(loginID)
	if !ok {
		// Another poll already stored this login; report that result rather than
		// creating a second connection for one team token.
		if flow.finished {
			handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
				"status": "complete", "email": flow.email, "team": flow.org, "connection_id": flow.connID,
			})
			return
		}
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"status": "pending"})
		return
	}

	connID, storeErr := h.storeTregLoginConnection(claimed.name, poll.Token, poll.ActiveOrg)
	if storeErr != nil {
		h.tregLogins().fail(loginID, storeErr.Error())
		handlerutil.WriteJSON(w, http.StatusOK, map[string]any{"status": "error", "message": storeErr.Error()})
		return
	}
	claimed.email = poll.Email
	claimed.org = poll.ActiveOrg
	claimed.connID = connID

	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"status":        "complete",
		"email":         poll.Email,
		"team":          poll.ActiveOrg,
		"connection_id": connID,
	})
}

// storeTregLoginConnection writes one treg connection row holding the minted
// token. It goes through the same repo call the dashboard's "add connection"
// uses, so the row is indistinguishable from a pasted one (rotation, media
// eligibility, the same probe).
func (h *DashboardHandler) storeTregLoginConnection(name, token, org string) (string, error) {
	if h.Repo == nil {
		return "", fmt.Errorf("no connection store")
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return "", fmt.Errorf("treg returned an empty token")
	}
	display := strings.TrimSpace(name)
	if display == "" {
		display = "treg account"
	}
	if org != "" {
		display = display + " (" + org + ")"
	}
	data := map[string]any{
		"apiKey":   token,
		"authType": "apikey",
	}
	encoded, err := json.Marshal(data)
	if err != nil {
		return "", fmt.Errorf("encode connection data: %w", err)
	}
	// A fresh id, so two sign-ins of one team are two ordinary pooled accounts
	// (the rotation the treg lane already does) rather than one row silently
	// overwritten. A duplicate team token is still visible in the dashboard and
	// can be deleted there.
	connID := uuid.New().String()
	if err := h.Repo.CreateProviderConnectionFull(context.Background(), connID, "treg", "apikey", display, nil, string(encoded)); err != nil {
		return "", fmt.Errorf("store treg connection: %w", err)
	}
	return connID, nil
}

// tregLoginState is the per-handler store: nil in production (the package-level
// default is used), set by tests that want isolation.
