### fix(combo): a fusion panel degrades instead of failing, and keeps its strategy

Two failures reported from Claude Code on `/v1/messages`:

**`503 all fusion panel models failed`.** A fusion panel was all-or-nothing: if
no panelist produced usable content the request failed, even though the combo's
own members were reachable. A panel is an availability mechanism, not a gate —
providers rot (an expired lease, a 401, an empty answer from one backend) and a
combo that dies when its first-choice panelists fail is less reliable than the
single-model combo it replaced. `handleFusionDegradedPanel` now runs the members
as an ordinary fallback chain, so a genuine refusal still surfaces as that
provider's own error instead of a fusion-specific 503 that hides the cause.

**`400 could not resolve model: mlai-max`.** The routing strategy is not a
column: `resolveComboStrategy` reads `comboStrategies[name]` from settings.
`POST /api/combos` accepted a `strategy` and wrote it to a `combos.strategy`
column that nothing reads (and `CreateCombo` swallowed the failure with `_, _`),
so a combo created with `strategy: "fusion"` silently ran as `fallback`. The
create handler now persists it through `SetComboStrategy`, where the resolver
actually looks.

Verified: fusion tests green; live reproduction on the deployment confirmed a
Claude-shaped request (system blocks, content blocks, tools, stream) resolves
once the strategy is stored, and that `mlai-max` answers with `end_turn`.
