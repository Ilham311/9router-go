# treg — external tool catalog

`treg` (https://treg.to) is a tool catalog for agents: 4,300+ endpoints across
140+ providers — SEO/SERP metrics, keyword volume, backlinks and authority,
AI visibility, social profiles and trends, people and company enrichment, ad
libraries and campaign management, web data, and image / video / voice / music
generation. The provider credential is injected server-side, so this repository
and its agents never hold a provider key.

The agent-facing recipe lives in [`skills/treg/SKILL.md`](../skills/treg/SKILL.md).
This page covers setup and the repo-level rules.

## Why it is wired here

The gateway routes models; treg supplies the *data tools* those agents need
(keyword volume, backlinks, enrichment, generation) without adding a provider SDK
per source. One token reaches all of them, each call is priced up front, and
every call is audited against the team.

## The gateway provider: `treg` on Web Search / Web Fetch

`treg` is also a **provider in the gateway**, so a deployment (not just a local
agent) can serve `/v1/search` and `/v1/web/fetch` from a treg team token.

- **Where it appears:** Dashboard → Media Providers → Web
  (`/dashboard/media-providers/web`), under both Web Search and Web Fetch.
- **Multi-account:** one **connection per treg team token**. Add several
  connections on the provider page; the media lane rotates through the active
  ones and locks the account that failed, exactly like every other search
  provider. That is how one gateway serves several treg teams.
- **Credential:** the team token from https://treg.to → Team → API keys. Paste
  it bare (`eyJ…`); a `Bearer ` prefix is stripped. It travels as
  `X-Treg-Token` and is checked against the free `/auth/me` endpoint when the
  connection is tested.
- **Sign in instead of pasting (`/api/providers/treg/login/start` +
  `/poll`).** On the treg provider card, **Sign in with treg** starts a
  device-code handshake the gateway runs on the server:
  1. `POST /api/providers/treg/login/start` → `{login_id, code, login_url}`.
  2. The dashboard shows the code and a link to `https://treg.to/login?cli=<login_id>`.
     The person types the code there and approves with GitHub, Google, or an
     emailed code (sign-up happens on that first sign-in).
  3. The dashboard polls `GET /api/providers/treg/login/poll?login_id=…`. Once
     approved, the gateway reads `{token, email, active_org}` from treg, stores
     a **connection** with that token, and answers `{status:"complete", email,
     team, connection_id}`.

  The token is written server-side and is **not** in either response, so the
  browser never holds a credential. Each sign-in adds a connection, so signing
  in to another team is the multi-account path. The one step the gateway cannot
  do headlessly is the approval itself: treg requires a browser session for it,
  which is why the code is typed there.
- **Self-hosted registry:** set `TREG_BASE_URL`. It moves both the sign-in and
  the lanes, and the provider's `baseUrl` override still applies to the lanes.
- **What it calls:** only the free TinyFish routes behind treg —
  `tinyfish.web.search` and `tinyfish.web.fetch`. Nothing in the gateway spends
  the team's prepaid balance, and the repo rule below forbids wiring the paid
  catalog endpoints into `/v1/search`.
- **Models:** `treg/search` (Web Search) and `treg/fetch` (Web Fetch), which are
  the ids `/v1/models/web` publishes. Combos (`search-combo`, `fetch-combo`) can
  list them like any other seat.
- **Self-hosting / tests:** a connection's `baseUrl` overrides the treg host.
  It is SSRF-checked before the dial — private and loopback hosts are refused
  unless that connection's own "allow private networking" toggle is on. Unit
  tests use an `httptest` upstream and set the toggle.

## Setup

```bash
curl -fsSL https://treg.to/install.sh | sh   # CLI + treg skill for detected agents
treg login                                   # browser; or: treg login --email you@example.com
treg mcp install                             # register https://treg.to/mcp/ in local agents
treg whoami && treg balance                  # expect an account, a team, a balance
```

For CI or a headless agent, mint an agent-scoped token instead of using a
human's account:

```bash
treg org agent-new ci-runner --tools 'treg.*,dataforseo.*' --cap 5
# prints the token once; store it as a repository secret, never in a file
```

### Credentials

| Consumer | Location | Header |
|---|---|---|
| CLI | `~/.treg/config.json` (mode 600) | managed by the CLI |
| MCP | agent config (`~/.claude.json` → `mcpServers.treg`) | `Authorization: Bearer <token>` |
| REST `/call/` | env `TREG_TOKEN` / CI secret | `X-Treg-Token: <token>` |

`Authorization: Bearer` authenticates only the MCP endpoint; REST ignores it and
`/call/` forwards it upstream. Send the token as `X-Treg-Token` on raw HTTP.

Nothing here belongs in a commit: no token, no `~/.treg/config.json`, no captured
header, no provider key. `.gitignore` already excludes `.env`, `.mcp.json` and the
agent config dirs.

## Usage

```bash
# Find by job, read the price, then call
treg catalog search "keyword volume"
treg catalog get treg.google.keywords.volume
treg call treg.google.keywords.volume --method POST --data '{"keywords":["llm gateway"]}'
```

Raw HTTP from Go or a container:

```bash
curl -sS -X POST -H "X-Treg-Token: $TREG_TOKEN" -H "content-type: application/json" \
  -d '{"keywords":["llm gateway"]}' https://treg.to/call/treg.google.keywords.volume
```

What was charged is the `X-Treg-Cost-Micro` response header (micro-USD), not a
number in the provider's body. Keep `X-Treg-Call-Id` for support and review.

### Prefer routed jobs

`treg.<job>` ids (e.g. `treg.google.keywords.volume`, `treg.people.email.find`,
`treg.web.backlinks.summary`) let treg pick the provider and move on when one
fails, billing only the answer it returns. Name a provider id only when you need
fields or options only it has.

## Repo rules

1. **Web search and page reads stay on TinyFish.** All web search and page
   fetching goes through `tinyfish.web.search` and `tinyfish.web.fetch` — either
   directly or through the gateway's treg provider lane, which calls exactly
   those two endpoint ids. Do not call `treg.web.search` or `treg.web.extract`,
   do not add `X-Treg-Route-*` headers, and do not fall back to a paid provider
   when TinyFish fails — report the failure and stop. treg is for non-web data:
   SEO/SERP metrics, keywords, backlinks, social, enrichment, ads and generation.
2. **Announce cost.** Any call expected to exceed $0.01 is announced before it is
   made, and the settled cost is reported in the same turn.
3. **Tests stay hermetic.** Unit and integration tests never reach treg
   (`AGENTS.md` §5.C.3). Fake any code path that would with `httptest`.
4. **No provider SDK without checking the catalog first.** If treg has the data
   under a free public route or a team key, do not add a new dependency.
5. **Failed calls are free.** A 4xx/5xx relayed from a provider is not billed;
   fix the request rather than retrying a different provider.

## Troubleshooting

| Symptom | Cause | Fix |
|---|---|---|
| `401 not authenticated` on REST | Bearer sent instead of `X-Treg-Token` | Send `X-Treg-Token` |
| "not signed in, or this token is invalid or expired" | token revoked or from another account | re-mint at https://treg.to → Team → API keys |
| `402 insufficient_balance` | prepaid balance empty | `treg topup`, or connect the team's own key |
| `403`, message `This API key is not allowed to use model "treg"`, **code `insufficient_quota`** | the gateway API key's model allowlist does not include the treg model — this is a per-key permission, not the team balance | add `treg` (or `treg/search`) to that key's Model access, or use a key without a restricted allowlist. The `insufficient_quota` code is the upstream 403 envelope and does not mean a spent balance |
| `403` naming the id the dashboard sent | the dashboard published `treg` while `/v1/models/web` lists `treg/search` / `treg/fetch` | use the published lane id; the provider card now generates it. Allowlists written as a bare `treg` cover both lanes |
| `treg` cannot resolve DNS but `curl` can | broken resolver on the host | use the MCP tools or `curl` against `https://treg.to` |
| 200 status but the body holds an error | provider answered inside a 2xx | read the body; the miss may still be billed |

## Related

- Catalog and docs: https://treg.to/docs · https://treg.to/llms.txt
- MCP endpoint: https://treg.to/mcp/
- Agent skill: [`skills/treg/SKILL.md`](../skills/treg/SKILL.md)
