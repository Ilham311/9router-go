---
name: treg
description: >-
  External or live data through treg.to, and the treg gateway provider on this repo. treg is a tool catalog: 4,300+ endpoints across 140+ providers (SEO/SERP, keywords, backlinks, AI visibility, social, people and company enrichment, ad libraries, web data, image/video/voice generation) plus the team's own keys and skills, credential injected server-side. On this gateway treg is also a provider under Media Providers -> Web (Web Search, Web Fetch), one connection per team token, multi-account. Use for third-party data, a paid data provider, a generation model, or configuring the treg provider on a server. Web search and page reads use tinyfish.web.search / tinyfish.web.fetch; routed treg.web.* tools are forbidden here.
---
# treg — external tool catalog for this repo

One base URL (`https://treg.to`), one token. treg holds the provider credentials,
injects them server-side, and bills each call to the team's prepaid balance at
the provider's own rate with 0% markup. Failed calls (4xx/5xx from the provider)
are not billed.

This skill is **mandatory** in `9router-go`: check treg before adding a provider
SDK, scraping a site yourself, or telling the user nobody offers the data.

## 1. Setup: key and auth

There are two placements, and a server deployment needs the first one.

**A. As a gateway provider (what a server runs).** Dashboard → Media Providers →
Web → **treg** → Add Connection, one row per team token. No CLI, no local config,
no agent install: the gateway stores the token on the connection and sends it as
`X-Treg-Token` on every `/v1/search` and `/v1/web/fetch` it serves from that
account. Adding several connections is how one deployment serves several treg
teams — the lane rotates them and locks an account that fails. The provider page
tests a token against the free `/auth/me` endpoint.

**Sign in from the gateway (device code).** The treg card's **Sign in with
treg** button runs treg's device-code flow on the server
(`/api/providers/treg/login/start` then `/poll`): it shows a pairing code and a
`treg.to/login?cli=…` link, the person types the code there and approves, and
the gateway stores the minted team token as a connection. The token never
reaches the browser, and each sign-in is another connection — that is how you
move between teams on a server. The approval step itself needs a browser and is
the one part an agent cannot do for the user.

**B. As a local agent tool (CLI + MCP).** Only needed on a machine where an
agent itself calls treg. The CLI, an MCP connection and raw HTTP all share the
same team token.

```bash
# macOS / Linux — installs the CLI and the treg skill into every agent it detects
curl -fsSL https://treg.to/install.sh | sh

# Signed in once by a human
treg login                              # browser sign-in; prints a short code
treg login --email you@example.com      # emailed 6-digit code
printf '%s' "$TREG_TOKEN" | treg login --token   # agent / CI, non-interactive

# Register https://treg.to/mcp/ in every detected agent (writes header auth)
treg mcp install
```

Token locations, never commit either:

| Consumer | Where | Header |
|---|---|---|
| CLI | `~/.treg/config.json` (mode 600) | manages itself |
| MCP | agent config, e.g. `~/.claude.json` → `mcpServers.treg` | `Authorization: Bearer <token>` |
| REST `/call/` | env `TREG_TOKEN` in the shell / CI secret | `X-Treg-Token: <token>` |

`Authorization: Bearer` authenticates **only** the MCP endpoint. REST ignores it
(401) and `/call/` forwards it upstream, so never send the treg token that way.

Agent-specific tokens (recommended for CI, one identity per agent):

```bash
treg org agent-new ci-runner --tools 'serpstat.*' --cap 5   # prints token once
```

Verify before diagnosing anything else:

```bash
treg whoami && treg balance
curl -sS -H "X-Treg-Token: $TREG_TOKEN" https://treg.to/auth/me
```

A token that answers "not signed in, or this token is invalid or expired" is
dead — mint a new key at `https://treg.to` → Team → API keys. Editing the JWT
string by hand does not revive it.

## 2. Find a tool by the job, not the vendor

```bash
treg catalog search "backlinks for a domain"     # ids, prices, one row per provider
treg catalog search "find work email"
treg catalog search --new                        # added in the last 30 days
treg catalog get treg.google.keywords.volume     # params, price, measured reliability
```

`catalog get` is the only safe way to learn a body: it prints `params`, the exact
`call` line, `price`, and `compare` (other providers of the same job with
measured `works` / `hit` / `p50` / `last_ok_days`). Never guess a body shape.

Choosing between providers of one job: inputs you actually hold first, then
reliability (`works` over a real sample), then price, then recency. Spreads
inside one job reach 200×.

## 3. Call it

```bash
# Routed job: treg picks the provider and falls through on a miss. Verified live
# on 2026-12-07 — served by seranking.google.keywords.volume, charged $0.00179.
treg call treg.google.keywords.volume --method POST \
  --data '{"keywords":["llm gateway"]}'

# Direct endpoint, named (the provider's own body, verbatim)
treg call tikhub.tiktok.user.profile --query uniqueId=tiktok
treg call dataforseo.web.backlinks.summary --method POST --data @body.json

# Scripting: one JSON line on stdout, progress on stderr
treg --json call <id> --data @body.json
```

A direct endpoint can answer 200 with the provider's own error inside the body
(Serpstat `{"error":{"code":32017,"message":"Data not found"}}`) and still bill
its credit. Read the body, not just the status; prefer the routed `treg.<job>` id
when you do not need provider-specific fields.

Raw HTTP (no CLI, e.g. from Go or a container):

```bash
curl -sS -X POST \
  -H "X-Treg-Token: $TREG_TOKEN" -H "content-type: application/json" \
  -d '{"targets":["moz.com"]}' \
  https://treg.to/call/moz.web.url.metrics
```

The path after `/call/` is either a catalog endpoint id, or one of the team's
tools as `https://treg.to/call/<tool-name>/<upstream-path>`, or the upstream URL
itself (`https://treg.to/call/https://api.intercom.io/me`). The catalog routes
need no token, so price discovery works before sign-in.

## 4. Routed jobs (one call, treg moves on when a provider fails)

For common jobs call the `treg.<job>` id: treg picks the provider (team key
first, then cheapest), falls through on a miss, and bills only the answer it
returns.

| Job | Routed endpoint |
|---|---|
| Google organic SERP | `treg.google.serp.organic` |
| Keyword volume | `treg.google.keywords.volume` |
| Backlinks list / summary | `treg.web.backlinks.list` / `treg.web.backlinks.summary` |
| Find / verify work email | `treg.people.email.find` / `.verify` |
| Find / verify phone | `treg.people.phone.find` |
| Web page extract | `treg.web.extract` |
| Web search | `treg.web.search` |

**Repo policy (overrides treg's own advice):** this repository reads the web
only through `tinyfish.web.search` and `tinyfish.web.fetch`, reached either
directly or through the treg provider's Web Search / Web Fetch lanes (which call
exactly those two endpoint ids). Do **not** call `treg.web.search` or
`treg.web.extract`, do not add `X-Treg-Route-Prefer`, `X-Treg-Route-Max-Cost` or
`X-Treg-Route-Verify` headers, and do not fall back to another provider when
TinyFish fails — report the failure and stop. treg stays in play for non-web
data: SEO/SERP metrics, keywords, backlinks, social, enrichment, ads, and
generation.

**Gateway web lanes.** A deployment serves `/v1/search` and `/v1/web/fetch` from
the treg provider as `treg/search` and `treg/fetch` (those are the ids
`/v1/models/web` publishes). One connection per team token; the lane rotates
accounts on a retryable failure. Do not add a second hard-coded path in Go for a
new treg endpoint — extend the provider entry and the lane instead.

**Two different "not allowed" errors, do not confuse them.**
- `403` + `{"code":"insufficient_quota","message":"This API key is not allowed
  to use model \"treg/search\""}` — the GATEWAY API key's allowlist. Fix the key's
  Model access; the team balance is irrelevant. The `insufficient_quota` code is
  the upstream 403 envelope, not a spent balance.
- `402` + `{"detail":{"error":"insufficient_balance"}}` from treg — the treg TEAM
  balance. Top up at https://treg.to → Team → Billing, or connect the team's own
  provider key.

## 5. The team's own tools and skills

When a teammate registered a provider key, its calls are never metered — the
team key always wins over treg's.

```bash
treg tool ls                                   # name, host, which credential goes where
treg call <tool-name> <upstream-path>          # credential injected server-side
treg connections                               # OAuth / key connections and expiry
treg skill ls                                  # registered bundles (recipe + secret + tool)
treg skill install <name>                      # drop one into this agent's skills dir
treg resources list --provider <provider>      # durable objects, e.g. cloned voices
```

Never ask anyone to paste a provider key into a chat or a commit. Point them at
`treg connections connect --provider <name>` or `treg secret add`, then bind it
with `treg tool add`. Stored values are write-only; no one, including an agent,
can read them back.

## 6. Money rules

- Read the price **before** spending: `treg catalog get <id>`. Most lookups are
  fractions of a cent per call, generations cost cents to dollars.
- Tell the user the expected total before any generation task, or before a loop
  over many inputs; keep a running sum and stop at what they agreed to.
- `per_result` pricing counts rows; `limit` sets the real charge. `unit: target`
  or `domain` charges per thing you ask about, whatever the page size.
- What was charged is the header `X-Treg-Cost-Micro` (`cost_usd` over MCP), never
  a number inside the provider's body. Keep `X-Treg-Call-Id` with it.
- Repeat questions are cheaper: an identical call may hit treg's archive at 10%
  (`X-Treg-Cache: hit`). `Cache-Control: no-cache` forces a live call when the
  question is about "now".
- `402 insufficient_balance` / `403 funds_required`: top up (`treg topup`, or
  dashboard → Team → Billing) or connect the team's own key. Waiting adds no
  money, despite `Retry-After`.

## 7. When a call fails

| You see | Charged | Do |
|---|---|---|
| 4xx from the provider (not 429) | no | Fix the request. Do not retry elsewhere. |
| 429 / 5xx from the provider | no | Next provider of the same job; say which you switched to. |
| Timeout / dropped connection | maybe | Retry with the same `Idempotency-Key` (MCP `idempotency_key`); a replay is free. |
| 401 `not_authenticated` | no | The token is dead; re-mint, see §1. |
| 402 `insufficient_balance` | no | Top up or connect the team's own key. |
| 429 `org_rate_limit` / `team_backpressure` | no | Send fewer calls at once; retry after `Retry-After`. |
| 502 `route_failed` | no | No provider answered; retry later, `tried` says what each did. |

Generation is asynchronous: the submission reserves the price and returns a task
descriptor (`X-Treg-Async`); it is charged only if the task succeeds, and a
failed or moderated task refunds the hold. Poll about 60 s after submitting, then
every 30–60 s. Result URLs expire — download promptly.

## 8. Feedback

Report real problems with treg (wrong rows, confusing errors, prices that do not
match) instead of silently working around them:

```bash
treg feedback submit "message" --call-id <id>
treg review <call_id> useful|partly|not_useful|not_sure --reason "..."
```

Keep private data out of both. After using a result that turned out wrong, mark
the affected rows (`treg mark <call_id> 2/email:wrong --basis bounced`).

## 9. Rules for this repository

1. Never commit a token, a provider key, a `.treg/config.json`, or a captured
   `X-Treg-Token` header — not in code, docs, tests, fixtures or `.changes/`.
2. Tests stay hermetic (`AGENTS.md` §5.C.3): unit and integration tests never
   call treg. If a code path proxies to treg, fake it with `httptest`.
3. Announce any call expected to cost more than $0.01 before making it, and
   report the settled cost in the same turn.
4. Web search and page reads: `tinyfish.web.search` / `tinyfish.web.fetch` only
   (§4). This is a project rule, not a preference.
5. Reference this skill by path when a change needs third-party data:
   `skills/treg/SKILL.md`, docs in `docs/TREG.md`.
6. A gateway change to this provider follows `AGENTS.md` §3/§5: the registry
   entry (`provider_registry.go`) and the transport (`providers.go`) move
   together, and the lane's tests use an `httptest` upstream with
   `allowPrivateNetworking` on the seeded connection.
