### feat(providers): add ML AI Code (`mlai`) with device-token → run-token auth

ML AI Code (`code.ml.ai`) is not an API-key provider: an account holds a
**device token** (`mlaid_…`) from the `mlai login` CLI, and the platform trades
it for a short-lived **run token** (`mlrun_…`, ~12h, 40M-token budget) bound to
one model. Every existing lane assumes a static bearer, so the provider needs
its own executor rather than the shared passthrough.

Wired from the wire contract in `zenrdy-wq/mlai-proxy` (MIT), the only
implementation that documents this upstream:

- `POST https://code.ml.ai/api/laptop` with `{"action":"start","names":2,
  "project","folder","title","run":{"model","task"}}` and the `X-MLAI-Client:
  laptop`, `X-MLAI-Protocol: 1`, `X-MLAI-Version: 0.3.46` headers mints a run.
  The response's `model.id` (`mlai-code`), `gateway` origin, `runId` and
  `budget` are read back; the JWT's own `exp`/`budget`/`used` are the fallback.
- Chat posts the run token to `POST /api/model/v1/chat/completions` with the
  body's `model` rewritten to the wire model the run returned (`mlai-code`).
- Run tokens are cached per **account + folder + model**. mlai-proxy is a
  single-user proxy and keys on folder+model alone; the gateway holds several
  ML AI connections at once, so the account (connection id, or a hash of the
  device token when a request carries no connection) is part of the key — one
  account's run can never answer another's request. The cached token is
  refreshed when it is within 10 minutes of expiry or passes 90% of its budget;
  the budget threshold first re-reads the authoritative count from
  `{"action":"status"}` rather than spending a new run.
- A `401`/`429` is the platform reporting a spent run: the cache entry is
  dropped and the request is replayed **once** on a newly minted run.
- The client's `model` is restored on the way out — rewritten in whole JSON
  answers and in each SSE chunk via a streaming line rewriter — so a client that
  asked for `mlai/pixis-opus` never sees `mlai-code` come back. Whole JSON
  answers are then served through the shared `jsonResponse` path, so guardrails,
  the zero-content probe, an SSE body a stream-only upstream mislabelled as
  JSON, the Claude/Responses translation and the log buffer all still apply —
  the rewrite touches the bytes, nothing else.
- Frontier models (`gpt-6-astra`, `grok-4.7`, `kimi-k3`/`mlai-coder`, `glm-5.3`,
  `claude-sonnet-5.5`, `claude-fable-5.2`) are refused before a run is spent,
  with the upstream's own `402 frontier_credits_required` semantics and a list
  of the models that need no credits; an unknown id is a `400` naming the
  choices. Only the four credit-free models (`pixis-opus`, `pixis`, `pixis-sol`,
  `ml-ai-forge`) are published in the catalog, since advertising a frontier id
  would put a guaranteed failure in the picker.
- The dashboard's Test Connection validates the device token against
  `GET /api/account` (through the connection's probe client, so a proxy-bound
  connection probes through its proxy) and reports the signed-in email.
- The provider is **sign-in, not token-pasting**: `GET /api/oauth/mlai/authorize`
  starts a loopback PKCE sign-in and returns the consent URL
  (`https://code.ml.ai/clients/auth?port&state&challenge&surface=laptop&label`);
  `POST /api/oauth/mlai/complete` redeems the code the consent page shows via
  `{"action":"exchange","code","verifier"}` against `/api/clients`, then stores
  the returned `mlaid_…` device token on a connection row. The protocol is
  reproduced from the official CLI's `vendor/client-sdk/login.cjs`: no client
  secret, no refresh grant, state exactly 32 base64url characters, verifier 32
  random bytes with an S256 challenge, and the exchange is deliberately
  unauthenticated (the verifier is what proves the sign-in). A response whose
  token is not `mlaid_…` or whose `surface` is not `laptop` is refused.
- The dashboard treats `mlai` as an OAuth provider: Connect opens the consent
  page and the existing callback modal completes it with the shown code; the
  API-key form is no longer the entry point. (A token can still be pasted as a
  manual connection for a headless install.)

Files: `internal/proxy/executor/mlai.go` (executor, model rewrite, SSE rewriter),
`internal/proxy/executor/mlai_tokens.go` (run minting, cache, JWT inspection,
account probe), registry/config/alias/capability/catalog entries, the `mlai`
executor registration, `validateMLAI` in the dashboard probe, and `wiki/providers.md`.

Verified: `go test ./internal/proxy/executor/ ./internal/providers/
./internal/handlers/oauth/ ./internal/handlers/chat/
./internal/handlers/dashboard/ ./tools/sitegen/... -count=1` all green; `go vet`
clean on the touched packages; `gofmt` clean. The executor tests cover the
run-start request shape, the per-account/folder/model cache and its isolation,
budget-triggered re-mint, the 401 replay, the model rewrite in JSON and SSE
(including CRLF framing), the frontier/unknown gate, usage accounting that
ignores another run's late response, and the account probe. The OAuth tests pin
the protocol the consent page enforces (32-character state, S256 challenge,
unauthenticated exchange, surface echo) against a local server.

`-race` is not available on this host (android/arm64), so the caches were
reviewed by hand for lock discipline: every `mlaiCache`/`mlaiSignIns` read and
write happens under its mutex, and structs are copied out before use.

**Not verified end-to-end against the live site.** The consent and exchange
contract is read from the official CLI's bundled client SDK, not exercised
against code.ml.ai from this host: the sign-in was built from that source and
tested against a local stand-in. If ML AI changes the `/clients/auth` or
`/api/clients` shape, the exchange fails loudly (status + message) rather than
silently storing a bad credential.
