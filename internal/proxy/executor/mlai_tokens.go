package executor

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"9router/proxy/internal/providers"
)

// ML AI Code credential helpers — ported from zenrdy-wq/mlai-proxy (MIT), which
// is the reference for this upstream because ML AI Code publishes no public
// wire spec.
//
// ML AI Code (code.ml.ai) does not issue static API keys. An account holds a
// *device token* (mlaid_…), obtained once with the `mlai login` CLI, and that
// token trades for a short-lived *run token* (mlrun_…) via POST /api/laptop.
// The run is bound to one model, so the token cache is keyed by model.
//
//	POST https://code.ml.ai/api/laptop          Authorization: Bearer mlaid_…
//	     X-MLAI-Client: laptop, X-MLAI-Protocol: 1, X-MLAI-Version: 0.3.46
//	  {"action":"start","names":2,"project":"<uuid>","folder":"<abs path>",
//	   "title":"proxy","run":{"model":"<id>","task":"proxy session"}}
//	→ {"token":"mlrun_…","model":{"id":"mlai-code"},"gateway":"…",
//	   "runId":"…","budget":40000000}
//
//	POST https://code.ml.ai/api/model/v1/chat/completions
//	     Authorization: Bearer mlrun_…
//
// The run token's own JWT carries `exp` and `budget`; mlai-proxy reads them
// out rather than trusting a fixed TTL, and this port does the same. A 401
// (run_token_invalid) or 429 means the run is spent, so ForwardMLAI drops the
// cached token and replays once with a freshly minted one.

// Aliases into the providers package, which owns the catalog so the dashboard's
// models-listing handler can answer without importing an executor.
const (
	// MLAIProviderID is this provider's registry id.
	MLAIProviderID = providers.MLAIProviderID
	// MLAIWireModel is the model id the upstream chat endpoint expects in the
	// body. The platform binds the run to a model, but the request body names
	// this constant regardless (mlai-proxy WIRE_MODEL).
	MLAIWireModel = providers.MLAIWireModel
	// MLAIServer is the origin the run-start endpoint lives on.
	MLAIServer = "https://code.ml.ai"
	// MLAIRunStartPath opens (and inspects) a run.
	MLAIRunStartPath = "/api/laptop"
	// MLAIAccountPath validates a device token at setup time.
	MLAIAccountPath = "/api/account"
	// MLAITokenMargin is how long before expiry a cached run token stops
	// being trusted (mlai-proxy TOKEN_MARGIN).
	MLAITokenMargin = 10 * time.Minute
	// MLAIDefaultFolder is the project folder used when a connection names
	// no folder; the upstream binds a project id to it.
	MLAIDefaultFolder = "~"
	// mlaiClientVersion is the CLI build mlai-proxy announces. The API is
	// version-gated through X-MLAI-Version, so this must move as a constant.
	mlaiClientVersion = "0.3.46"
	// mlaiBudgetRefreshRatio is the fraction of a run's token budget at which
	// mlai-proxy starts a new run (MLAI_BUDGET_REFRESH_RATIO default).
	mlaiBudgetRefreshRatio = 0.9
)

// MLAIFreeModels are the models that need no frontier credits.
var MLAIFreeModels = providers.MLAIFreeModels

// MLAIFrontierModels need credits the upstream refuses with 402.
var MLAIFrontierModels = providers.MLAIFrontierModels

// MLAIDoer performs one outbound request and returns status plus body. It is a
// seam: chat routes it through the connection's proxied client, and tests stub
// it without a socket.
type MLAIDoer func(ctx context.Context, method, rawURL string, headers map[string]string, body []byte) (int, []byte, error)

// mlaiRun is a cached run: its token, the model the upstream actually expects,
// the gateway origin it belongs to, and the budget bookkeeping the refresh
// threshold reads.
type mlaiRun struct {
	token     string
	expiry    time.Time
	wireModel string
	gateway   string
	budget    int
	used      int
	folder    string
	model     string
	scope     string
	runID     string
	refreshed time.Time
}

var (
	mlaiMu    sync.Mutex
	mlaiCache = map[string]mlaiRun{} // tokenKey(folder, model) -> run
)

// mlaiTokenKey is mlai-proxy's token_key extended with an account scope.
//
// mlai-proxy is a single-user local proxy, so folder+model is enough for it;
// the gateway holds several ML AI connections at once, each with its own
// device token, and a run token belongs to exactly one account. Without the
// scope, account B's request would be answered on account A's run.
func mlaiTokenKey(scope, folder, model string) string {
	sum := sha256.Sum256([]byte(scope + "|" + folder + "|" + model))
	return hex.EncodeToString(sum[:])[:16]
}

// mlaiScope names the account a cached run belongs to. The connection id is
// the natural identity; a request with no connection (a probe, an internal
// relay) falls back to a hash of the device token, which is unique per account
// too. The raw credential is never stored in the map key.
func mlaiScope(connectionID, deviceToken string) string {
	if id := strings.TrimSpace(connectionID); id != "" {
		return "conn:" + id
	}
	sum := sha256.Sum256([]byte(strings.TrimSpace(deviceToken)))
	return "tok:" + hex.EncodeToString(sum[:])[:16]
}

// mlaiRunStartBody is the POST /api/laptop payload that opens a run.
type mlaiRunStartBody struct {
	Action  string `json:"action"`
	Names   int    `json:"names"`
	Project string `json:"project"`
	Folder  string `json:"folder"`
	Title   string `json:"title"`
	Run     struct {
		Model string `json:"model"`
		Task  string `json:"task"`
	} `json:"run"`
}

// mlaiRunResponse is the subset of the run-start answer this port needs.
type mlaiRunResponse struct {
	Token string `json:"token"`
	Model struct {
		ID string `json:"id"`
	} `json:"model"`
	Gateway string `json:"gateway"`
	RunID   string `json:"runId"`
	Budget  int64  `json:"budget"`
}

// StartMLAIRun trades a device token for a run token bound to model.
//
// scope identifies the account for the project id: mlai-proxy is single-user
// and keys its projects by folder alone, but the gateway holds several ML AI
// connections, so the folder string alone would let two accounts share a
// project. Pass the same scope ResolveMLAIRun uses.
func StartMLAIRun(ctx context.Context, do MLAIDoer, scope, deviceToken, model, folder, project string) (mlaiRun, error) {
	if strings.TrimSpace(folder) == "" {
		folder = MLAIDefaultFolder
	}
	if strings.TrimSpace(project) == "" {
		project = MLAIProjectIDFor(scope, folder)
	}
	var payload mlaiRunStartBody
	payload.Action = "start"
	payload.Names = 2
	payload.Project = project
	payload.Folder = folder
	payload.Title = "9router"
	payload.Run.Model = model
	payload.Run.Task = "proxy session"
	raw, err := json.Marshal(payload)
	if err != nil {
		return mlaiRun{}, fmt.Errorf("mlai run start: marshal: %w", err)
	}
	status, body, err := do(ctx, http.MethodPost, MLAIServer+MLAIRunStartPath, mlaiRunHeaders(deviceToken), raw)
	if err != nil {
		return mlaiRun{}, fmt.Errorf("mlai run start: %w", err)
	}
	if status < 200 || status >= 300 {
		return mlaiRun{}, fmt.Errorf("mlai run start: %d %s", status, mlaiUpstreamMessage(body))
	}
	var out mlaiRunResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return mlaiRun{}, fmt.Errorf("mlai run start: non-JSON response")
	}
	if strings.TrimSpace(out.Token) == "" {
		return mlaiRun{}, fmt.Errorf("mlai run start: no token in response")
	}
	expiry, budget, used := mlaiInspectToken(out.Token)
	if expiry.IsZero() {
		expiry = time.Now().Add(12 * time.Hour) // mlai-proxy's fallback
	}
	if out.Budget > 0 {
		budget = int(out.Budget)
	}
	wireModel := strings.TrimSpace(out.Model.ID)
	if wireModel == "" {
		wireModel = MLAIWireModel
	}
	gateway := strings.TrimRight(strings.TrimSpace(out.Gateway), "/")
	return mlaiRun{
		token:     out.Token,
		expiry:    expiry,
		wireModel: wireModel,
		gateway:   gateway,
		budget:    budget,
		used:      used,
		folder:    folder,
		runID:     out.RunID,
		refreshed: time.Now(),
	}, nil
}

// ResolveMLAIRun returns a run token that is still trusted for model on this
// account, minting one when the cache is empty, stale, or past the budget
// threshold. scope is mlaiScope's account identity.
func ResolveMLAIRun(ctx context.Context, do MLAIDoer, scope, deviceToken, model, folder string) (mlaiRun, error) {
	key := mlaiTokenKey(scope, folder, model)

	mlaiMu.Lock()
	cached, ok := mlaiCache[key]
	mlaiMu.Unlock()

	if ok && cached.token != "" && time.Until(cached.expiry) > MLAITokenMargin {
		if cached.budget <= 0 || cached.used < int(float64(cached.budget)*mlaiBudgetRefreshRatio) {
			return cached, nil
		}
		// Near the budget: ask the server for the authoritative count before
		// spending a new run (mlai-proxy sync_usage).
		if synced, ok := SyncMLAIUsage(ctx, do, cached); ok {
			if synced.budget <= 0 || synced.used < int(float64(synced.budget)*mlaiBudgetRefreshRatio) {
				return synced, nil
			}
			cached = synced
		}
	}

	run, err := StartMLAIRun(ctx, do, scope, deviceToken, model, folder, "")
	if err != nil {
		return mlaiRun{}, err
	}
	run.scope = scope
	mlaiMu.Lock()
	// A spent run is dead weight: drop expired entries as we insert, so a
	// long-lived gateway that has seen many connections/models does not keep a
	// map of tokens that can never be used again.
	for k, cached := range mlaiCache {
		if time.Now().After(cached.expiry) {
			delete(mlaiCache, k)
		}
	}
	mlaiCache[key] = run
	mlaiMu.Unlock()
	return run, nil
}

// SyncMLAIUsage refreshes a run's token count from the authoritative run
// status, best-effort. ok is false when the status call fails.
func SyncMLAIUsage(ctx context.Context, do MLAIDoer, run mlaiRun) (mlaiRun, bool) {
	raw := []byte(`{"action":"status"}`)
	status, body, err := do(ctx, http.MethodPost, MLAIServer+MLAIRunStartPath, mlaiRunHeaders(run.token), raw)
	if err != nil || status < 200 || status >= 300 {
		return run, false
	}
	var out struct {
		Tokens int `json:"tokens"`
		Budget int `json:"budget"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return run, false
	}
	if out.Budget > 0 {
		run.budget = out.Budget
	}
	run.used = out.Tokens
	run.refreshed = time.Now()
	// Persist under the key this run was cached with, not a key derived from
	// the wire model the upstream again named.
	mlaiMu.Lock()
	for key, cached := range mlaiCache {
		if cached.runID == run.runID && cached.token == run.token {
			mlaiCache[key] = run
			break
		}
	}
	mlaiMu.Unlock()
	return run, true
}

// RecordMLAIUsage folds one response's usage.total_tokens into the cached run,
// so the budget threshold is reached without a status round-trip. runID guards
// a late response from charging a run the cache has since replaced.
func RecordMLAIUsage(scope, folder, model string, runID string, total int) {
	if total <= 0 {
		return
	}
	key := mlaiTokenKey(scope, folder, model)
	mlaiMu.Lock()
	defer mlaiMu.Unlock()
	run, ok := mlaiCache[key]
	if !ok {
		return
	}
	if runID != "" && run.runID != "" && run.runID != runID {
		return
	}
	if run.scope != scope {
		return
	}
	run.used += total
	run.refreshed = time.Now()
	mlaiCache[key] = run
}

// ForgetMLAIRun drops this account's cached run for folder+model so the next
// attempt mints a fresh one. ForwardMLAI calls it on 401/429.
func ForgetMLAIRun(scope, folder, model string) {
	mlaiMu.Lock()
	delete(mlaiCache, mlaiTokenKey(scope, folder, model))
	mlaiMu.Unlock()
}

// ResetMLAIRuns clears the whole cache; tests use it.
func ResetMLAIRuns() {
	mlaiMu.Lock()
	mlaiCache = map[string]mlaiRun{}
	mlaiMu.Unlock()
}

// mlaiProjectNamespace is the UUIDv5-style namespace for derived project ids.
// A fixed constant: changing it would orphan every project the upstream has
// already grouped under the old ids.
const mlaiProjectNamespace = "6d6c6169-7072-6f6a-6563-742d69643100"

// MLAIProjectIDFor derives the stable project id for one account's folder.
//
// mlai-proxy keeps one uuid per folder in projects.json, so all runs in a
// folder land in the same upstream project. The port sent a fresh random id on
// every run instead, which made each run its own project and multiplied the
// sessions the platform sees. Deriving the id from (account, folder) gives the
// same "one project per folder" grouping without a state file, and keeps two
// accounts' identical folder strings apart — a gateway holds several ML AI
// connections, mlai-proxy never did.
func MLAIProjectIDFor(scope, folder string) string {
	sum := sha256.Sum256([]byte(mlaiProjectNamespace + "|" + scope + "|" + folder))
	var b [16]byte
	copy(b[:], sum[:16])
	b[6] = (b[6] & 0x0f) | 0x50 // version 5 (name-based, SHA-256 here)
	b[8] = (b[8] & 0x3f) | 0x80 // RFC 4122 variant
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// NewMLAIProjectID returns a random RFC-4122-shaped id. It is the fallback for
// a caller with no folder to key on; normal runs use MLAIProjectIDFor so a
// folder maps to one project the way mlai-proxy's projects.json does.
func NewMLAIProjectID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "00000000-0000-4000-8000-000000000000"
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// mlaiRunHeaders is the header set every /api/laptop call carries.
func mlaiRunHeaders(bearer string) map[string]string {
	return map[string]string{
		"Content-Type":    "application/json",
		"Accept":          "application/json",
		"Authorization":   "Bearer " + bearer,
		"X-MLAI-Client":   "laptop",
		"X-MLAI-Protocol": "1",
		"X-MLAI-Version":  mlaiClientVersion,
	}
}

// CheckMLAIDeviceToken validates a device token against /api/account and
// returns the account email. The dashboard's connection probe uses it so a bad
// token is caught at save time, not on the first chat.
func CheckMLAIDeviceToken(ctx context.Context, do MLAIDoer, deviceToken string) (string, error) {
	status, body, err := do(ctx, http.MethodGet, MLAIServer+MLAIAccountPath, mlaiRunHeaders(deviceToken), nil)
	if err != nil {
		return "", fmt.Errorf("mlai account check: %w", err)
	}
	if status < 200 || status >= 300 {
		return "", fmt.Errorf("mlai account check: %d %s", status, mlaiUpstreamMessage(body))
	}
	var out struct {
		Member struct {
			Email string `json:"email"`
		} `json:"member"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return "", fmt.Errorf("mlai account check: non-JSON response")
	}
	return out.Member.Email, nil
}

// mlaiInspectToken reads `exp` (ms) and `budget` from the run token's own JWT
// payload. Either may be absent; the caller supplies fallbacks.
func mlaiInspectToken(token string) (expiry time.Time, budget, used int) {
	payload, ok := mlaiJWTPayload(token)
	if !ok {
		return time.Time{}, 0, 0
	}
	if exp, ok := payload["exp"].(float64); ok && exp > 0 {
		expiry = time.UnixMilli(int64(exp))
	}
	if b, ok := payload["budget"].(float64); ok {
		budget = int(b)
	}
	if u, ok := payload["used"].(float64); ok {
		used = int(u)
	}
	return expiry, budget, used
}

// mlaiJWTPayload decodes the payload segment of a token shaped like
// `mlrun_<base64url>.<sig>` (and the `mlaid_` device token's `_`-prefixed
// form). It never validates the signature — only the gateway does — so a
// malformed token yields ok=false and the caller falls back.
func mlaiJWTPayload(token string) (map[string]any, bool) {
	body := token
	if _, rest, found := strings.Cut(body, "_"); found {
		body = rest
	}
	seg, _, _ := strings.Cut(body, ".")
	seg += strings.Repeat("=", (4-len(seg)%4)%4)
	raw, err := base64.URLEncoding.DecodeString(seg)
	if err != nil {
		return nil, false
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, false
	}
	return payload, true
}

// mlaiUpstreamMessage pulls a readable message out of an upstream error body,
// falling back to the truncated raw text.
func mlaiUpstreamMessage(body []byte) string {
	var out struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(body, &out); err == nil {
		if out.Error.Message != "" {
			return out.Error.Message
		}
		if out.Message != "" {
			return out.Message
		}
	}
	return mlaiTruncate(string(bytes.TrimSpace(body)), 200)
}

func mlaiTruncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…(truncated)"
}

// HTTPMLAIDoer adapts an *http.Client to MLAIDoer so a connection's proxied
// client carries the token exchange too, not just the chat call.
func HTTPMLAIDoer(client *http.Client) MLAIDoer {
	return func(ctx context.Context, method, rawURL string, headers map[string]string, body []byte) (int, []byte, error) {
		if client == nil {
			client = http.DefaultClient
		}
		req, err := http.NewRequestWithContext(ctx, method, rawURL, bytes.NewReader(body))
		if err != nil {
			return 0, nil, err
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := client.Do(req)
		if err != nil {
			return 0, nil, err
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return resp.StatusCode, raw, err
	}
}
