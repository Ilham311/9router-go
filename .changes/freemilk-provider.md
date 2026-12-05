### feat(freemilk): provider, executor and add-account flows for FreeMilk (freemilk.ai)

- **Why:** FreeMilk (the "Milq" Mac/iOS app at freemilk.ai) serves Opus 5.5,
  DeepSeek V4.1 Flash and GPT-6 models on an ad-funded daily allowance, and the
  audit of the 2.4.0 binary found a usable contract: the account API
  (`api.milq.ai`) plus a multi-wire LLM gateway (`ai.milq.ai`). Bringing it in
  as a provider means its allowance can join the router's fallback/free tiers.

- **What:** three layers, each in the package that reads it.
  - `internal/providers/freemilk.go` — the wire contract as named constants:
    both origins, the three gateway lanes, the `X-Client-Type: phone_code`
    client gate, the published prefixes (`fm`/`freemilk`), the seed model list,
    and `FreeMilkCredentialProblem`. Registered in `provider_registry.go`
    (category `oauth`), `providers.go` (`KnownProviders`: account chat lane +
    validate URL + the static gate header), `registry_models.go`,
    `registry_aliases.go`, `aliases.go` (`fm`, `milk`) and `capabilities.go`
    (~1M window per model, from the app's own FAQ and HostedModels).
  - `internal/proxy/executor/freemilk.go` — `ForwardFreeMilk` picks the host
    from the credential itself, because the two hosts take different auth:
    a gateway key (opaque) drives `ai.milq.ai` over the OpenAI wire; an account
    bearer (JWT) drives `api.milq.ai`. It deliberately does **not** ride the
    shared passthrough, which would apply the static header map to one BaseURL
    and send the wrong credential to the wrong host.
  - `internal/handlers/oauth/freemilk.go` — the two sign-in paths a person can
    actually finish. `POST /api/oauth/freemilk/exchange` trades an Apple/Google
    identity token for the account pair; `POST /api/oauth/freemilk/token` saves
    a token copied out of a signed-in app. Both end in one sealed connection
    row under `freemilkCredentialKind`. Registered in `handlers/router.go`.
  - `internal/handlers/dashboard/validate.go` — `validateFreeMilk` probes
    `/auth/me` for an account bearer and a token-free GET on the gateway for a
    key, so "Check" costs no completion.
  - Dashboard: `freeMilkExchange`/`freeMilkToken` in
    `web/src/api/endpoints/oauth.ts`, `FreeMilkConnectModal.svelte`, and the
    `freemilk` branch in `ProviderDetailView.svelte`.

- **Deliberately not done:** the account API's `/chat` request and response
  schema was never captured (no signed-in account was available), so
  `freemilkForwardAccount` answers **501** with an explanation instead of
  guessing a decode. A guessed decode would relay a malformed turn as if it had
  succeeded. Completing that lane needs one captured `/chat` exchange; the
  transport (gate header + bearer) is already in place.

- **Gate finding (recorded because the first read of the binary was wrong):**
  the 403 "This client is not supported. Please use the Milq iOS app." is a
  plain `X-Client-Type: phone_code` header check, **not** App Attest — confirmed
  by disassembling the Swift request builder at `__text 0x1000070c0` and by live
  probes (403 without the header, 401 with it). Behind the gate the API wants a
  real Apple/Google-signed bearer; the app's registered OAuth client cannot be
  completed headlessly (restricted web client, one redirect URI), which is
  exactly why the add-account UI offers paste/exchange instead of a redirect.

- **How verified:** `go vet` clean and `go test` green for the five touched
  packages (providers 1153+, executor, oauth, dashboard, handlers). New tests:
  `internal/providers/freemilk_test.go` (contract constants, credential
  classifier, alias resolution), `internal/proxy/executor/freemilk_test.go`
  (host classifier, pre-dial refusals, the 501 account lane),
  `internal/handlers/oauth/freemilk_test.go` (exchange/refusal/empty-token and
  the gate-value refusal, against an httptest stub of the account API).
  Frontend was **not** type-checked locally (no `node_modules` in this
  checkout); `svelte-check` runs in CI.
