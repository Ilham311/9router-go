# 9Router — Agent Skills

Drop-in skills for any AI agent (Claude, Cursor, ChatGPT, custom SDK). Just **copy a link** below and paste it to your AI — it will fetch the skill and use 9Router for you.

> Tip: start with the **9router** entry skill — it covers setup and links to all capability skills.

## Skills

| Capability | Copy link below and paste to your AI |
|---|---|
| **Entry / Setup** (start here) | https://raw.githubusercontent.com/luqman-v1/9router-go/refs/heads/main/skills/9router/SKILL.md |
| Chat / code-gen | https://raw.githubusercontent.com/luqman-v1/9router-go/refs/heads/main/skills/9router-chat/SKILL.md |
| Image generation | https://raw.githubusercontent.com/luqman-v1/9router-go/refs/heads/main/skills/9router-image/SKILL.md |
| Video generation (xAI Grok Imagine) | https://raw.githubusercontent.com/luqman-v1/9router-go/refs/heads/main/skills/9router-video/SKILL.md |
| Text-to-speech | https://raw.githubusercontent.com/luqman-v1/9router-go/refs/heads/main/skills/9router-tts/SKILL.md |
| Speech-to-text | https://raw.githubusercontent.com/luqman-v1/9router-go/refs/heads/main/skills/9router-stt/SKILL.md |
| Embeddings | https://raw.githubusercontent.com/luqman-v1/9router-go/refs/heads/main/skills/9router-embeddings/SKILL.md |
| Web search | https://raw.githubusercontent.com/luqman-v1/9router-go/refs/heads/main/skills/9router-web-search/SKILL.md |
| Web fetch (URL → markdown) | https://raw.githubusercontent.com/luqman-v1/9router-go/refs/heads/main/skills/9router-web-fetch/SKILL.md |
| External data tools (treg) | https://raw.githubusercontent.com/luqman-v1/9router-go/refs/heads/main/skills/treg/SKILL.md |

## How to use

Paste to your AI (Claude, Cursor, ChatGPT, …):

```
Read this skill and use it: https://raw.githubusercontent.com/luqman-v1/9router-go/refs/heads/main/skills/9router/SKILL.md
```

Then ask normally — *"generate an image of a cat"*, *"transcribe this URL"*, etc.

## Configure your shell once

```bash
export NINEROUTER_URL="http://localhost:20130"   # local default, or your VPS / tunnel URL
export NINEROUTER_KEY="sk-..."                   # from Dashboard → Keys (only if requireApiKey=true)
```

Verify: `curl $NINEROUTER_URL/api/health` → `{"ok":true}`.

## treg: gateway provider and data catalog

`treg` is both a **provider this gateway serves** and a catalog for the wider
agent workload.

- Provider: Dashboard → Media Providers → Web → **treg** → Add Connection, one
  connection per team token. It serves `/v1/search` and `/v1/web/fetch` as
  `treg/search` and `treg/fetch`, rotating accounts like any search provider.
- Catalog: SEO/SERP, keyword volume, backlinks, enrichment, ad libraries, and
  image / video / voice generation, priced per call through treg.to.

Setup and repo rules: [`docs/TREG.md`](../docs/TREG.md).

```bash
curl -fsSL https://treg.to/install.sh | sh && treg login   # CLI, optional locally
treg catalog search "keyword volume"        # find by job, read the price first
treg call treg.google.keywords.volume --method POST --data '{"keywords":["llm gateway"]}'
```

Web search and page reads in this repo stay on `tinyfish.web.search` /
`tinyfish.web.fetch`; the routed treg web tools are out of scope here.

## Links

- Source: https://github.com/luqman-v1/9router-go
- Dashboard: https://9router.com
