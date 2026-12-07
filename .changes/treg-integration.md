### feat(providers): add `treg` as a Web Search / Web Fetch provider, multi-account

`treg` (https://treg.to) is a catalog proxy: one team token reaches thousands of
provider endpoints at `https://treg.to/call/<endpoint-id>`, with the provider
credential injected server-side. Until now it was only documented as a local CLI
tool. This change makes it a **first-class gateway provider**, so a deployed
server (not a developer's laptop) can serve web traffic from it.

**How it exists in the gateway**

- Registry entry `treg` (`internal/providers/provider_registry.go`) with
  `ServiceKinds: webSearch, webFetch`, so it renders on
  `/dashboard/media-providers/web` in both sections and its ids appear in
  `/v1/models/web`.
- Transport `internal/providers/providers.go`: `BaseURL https://treg.to`,
  `AuthHeader X-Treg-Token`, `AuthScheme raw`, plus `SearchURL`/`FetchURL` for
  the two free TinyFish routes. Bearer is deliberately not used: treg's REST
  surface rejects it and `/call/` relays it upstream.
- Lane `internal/handlers/media/treg_search.go`:
  - `handleTregSearch` / `handleTregFetch` rotate across every active connection
    (one connection per team token), lock the account a retryable failure names,
    and try the next — the same loop `xquik` and `antigravity` use, which is how
    "multi-account" is real rather than a claim.
  - search maps `/v1/search`'s `query` / `max_results` / `country` / `language`
    onto `tinyfish.web.search`, and returns the gateway's documented result
    shape (`results[].title/url/display_url/snippet/position/...`).
  - fetch posts `{urls:[url], format}` to `tinyfish.web.fetch` and normalises its
    page array into the single-page `/v1/web/fetch` contract
    (`url/title/content.text/links/metadata`).
  - The connection's own `baseUrl` overrides the host (self-hosting, tests) and
    is SSRF-checked before the dial unless that connection's
    `allowPrivateNetworking` is on.
- Dispatch wired in `media_forward.go` for both the combo path and the
  single-model path.
- `validateTregKey` (`dashboard/validate.go`) proves a pasted token against the
  free `GET /auth/me`, so "Check" tells a live token from a revoked one without
  spending a metered call. A `Bearer ` prefix is stripped, matching the lane.
- Dashboard: the Skills and CLI Tools cards now describe the provider placement
  first and the optional local CLI second. `web/public/providers/treg.svg` ships
  the brand mark so the tile is not a 404-then-initials.

**Web-access rule kept.** Only `tinyfish.web.search` and `tinyfish.web.fetch`
are wired — the free routes. Nothing in the gateway spends the team's balance on
`/v1/search`, and the routed `treg.web.*` tools (which fall back across paid
providers) are never called. That is the repo rule in `CLAUDE.md` and
`skills/treg/SKILL.md` §4, now stated in code comments at the lane.

**Device-code sign-in (no token to paste).** treg's own CLI signs in with
`POST /auth/cli/start` (login id + pairing code) and `GET /auth/cli/poll`, with
the person approving on `treg.to/login?cli=…`. The gateway runs that handshake
on the server:

- `POST /api/providers/treg/login/start` → `{login_id, code, login_url}`.
- `GET /api/providers/treg/login/poll?login_id=…` → `pending`, then `complete`
  with `{email, team, connection_id}`. On completion the gateway stores the
  minted team token as a **connection** (fresh id, so a second sign-in is a
  second pooled account — the multi-account path).
- The token never enters a response body, so the browser never holds it. That
  is the point of doing it server-side.
- `treg_login.go` holds a 5-minute TTL store and a `claim` that makes one login
  store at most one connection, so two dashboard tabs polling together cannot
  mint two rows from one approval.
- `TREG_BASE_URL` moves both the sign-in and the lanes for a self-hosted
  registry; it is documented in `.env.example`, `deploy/.env.example` and
  passed through `deploy/docker-compose.yml`.
- Both routes are registered on the **production** router
  (`internal/handlers/router.go`) as well as the tests-only
  `dashboard.RegisterRoutes` table. Registering only the latter answers 404 on
  a real boot — `treg_prod_routes_test.go` pins it.
- The approval step is the one thing the gateway cannot do headlessly: treg
  requires a browser session for it, so the person types the code on treg.to.
  Verified live: start → `{login_id, code}`, poll → `pending`, login page 200.

**UI.** The treg add-connection modal gains a **Sign in with treg** panel (code,
link, live poll, result) above the existing token field, which stays as the
paste path. `MediaProviderDetail.test.ts` pins that neither the API module nor
the view ever reads a `token` out of the sign-in answers.

**Per-account testing and a swappable key.** The provider page now lets an
operator pick the gateway key its snippets use (a selector showing, per key,
whether it allows this model), and gives every connection row a **Test** button
that sends one real request through *that* account and reports the latency or
the failure inline. Two server fixes made it possible: `/api/models/test`
rejected the web kinds outright (`unsupported model kind: webSearch`, verified
against production), and its probe body was a chat body; web kinds now probe
their own lane, an empty result set counts as a failure, and the request takes
an optional `connectionId` so the probe is pinned to one account.

**Docs.** `docs/TREG.md` gains a "gateway provider" section (where it appears,
credential, multi-account, models, self-hosting); `skills/treg/SKILL.md` moves
the provider placement to §1 ahead of the CLI install; `wiki/providers.md`
mentions `treg` so the drift ratchet stays at zero.

**Tests.** `internal/handlers/media/treg_search_test.go` runs against an
`httptest` upstream with `allowPrivateNetworking` seeded on the connection;
`internal/handlers/dashboard/treg_login_test.go` stubs the registry transport.

- `TestTregSearch_HitsTregContract` — GET, `X-Treg-Token`, `query`,
  `domain_type=web`, and the normalised response fields.
- `TestTregSearch_RotatesToSecondAccount` — the first connection's token is
  refused 401, the second answers; one attempt per account.
- `TestTregFetch_NormalisesTinyfishPage` — POST, body shape, `final_url` and
  `content.text` mapping.
- `TestTregToken_NormalisesBearerPrefix`, `TestTregEndpointURL_AppendsCallPathOnce`,
  `TestTregEndpointURL_RefusesPrivateOverride`.
- `TestTregScrapeReachesFetchLane`, `TestTregFetch_JSONFormatIsString` — the two
  bugs found in review (scrape bypassed the lane; format=json failed to decode).
- `TestTregConnectionWithBaseURLUsesTregProbe` — a treg connection with a
  `baseUrl` probed the compatible path with Bearer; it now goes to `/auth/me`
  with `X-Treg-Token`.
- Login: `TestTregLoginStartReturnsCodeNotToken`,
  `TestTregLoginPollPendingThenStoresConnection`, `TestTregLoginPollIsIdempotent`,
  `TestTregLoginPollRejectsUnknownAndExpired`,
  `TestTregLoginPollSurfacesRegistryRefusal`,
  `TestTregLoginStartReportsUnreachableRegistry`.

Live-verified against treg on 2026-12-07 (team `saneckpopov-s-team`): a
`tinyfish.web.search` call through `treg.to/call/` returned real results
(charged $0.00099), and `tinyfish.web.fetch` returned a normalised page.
