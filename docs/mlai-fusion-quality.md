# Fusion combo: making ML AI Code output better by combining models

Date: 2026-12-04. Scope: `internal/handlers/chat/combo_fusion*.go`, combo
`mlai-max` on the Railway deployment.

## What was asked

Combine the four ML AI Code models into one combo with maximum thinking, a
judge, and better quality than any single model — grounded in 20+ references.

## Starting point (measured, not assumed)

Each ML AI model was probed on the live gateway. On a Go coding task the four
models produced byte-for-byte equivalent output (same sort, same merge loop,
same variable names, only `cur` vs `current` differed). On a simple arithmetic
task all four were correct and within ~0.6 s of each other. `pixis-sol` streamed
at ~140 tok/s against ~80 for the others. `pixis-opus` solved a deliberately
contradictory logic puzzle; `pixis-sol` looped until it exhausted its budget.

Conclusion: the four ids are most likely **one shared backend**, so a fusion
panel of them is a self-consistency ensemble, not a Mixture-of-Agents of
different models. That shaped every change below.

## The four defects found while testing, and their fixes

1. **No dashboard catalog** (models could not be added). `web/src/lib/models.ts`
   had no `mlai` block; the parity test skipped providers without a block.
2. **`GET /api/providers/{id}/models` refused mlai**, so "Check latest models"
   failed; the "Fetch Models" button was also gated to a hardcoded list.
3. **A run token was accepted as the account credential** (`mlrun_…` expires in
   ~12 h). Now refused at save, probe and executor.
4. **Fusion was not a panel.** At temperature 0 the same backend returned the
   same answer N times; a small `max_tokens` was entirely consumed by reasoning
   and every panelist returned empty content (`max_tokens: 16` → `content: null`,
   `reasoning_tokens: 15`). The judge then inherited the same tiny budget.

Fixes: diversify panelists (0.8 only when the client left temperature unset),
floor panel budget at 8192, give the judge its own budget (16384 when the caller
asks for less), shuffle and anonymize sources, forbid length rewards and
unsupported facts, judge at 0.3, and fall back to the strongest panel answer when
the judge returns nothing usable.

## References read (not just searched)

Primary, read in full or in the relevant sections:

1. Wang et al., *Self-Consistency Improves Chain of Thought Reasoning in Language
   Models*, ICLR 2023 — https://arxiv.org/abs/2203.11171. Sampling diverse
   reasoning paths at temperature ~0.5–0.7 and marginalizing over them; majority
   vote is near-identical to normalized weighted voting.
2. Wang et al., *Mixture-of-Agents Enhances Large Language Model Capabilities*,
   ICLR 2025 — https://arxiv.org/abs/2406.04692. Layered proposers + aggregator;
   scores rise monotonically with the number of proposers; **multiple different
   models beat N samples of one model**; synthesis beats an LLM ranker that only
   selects an answer; MoA is more verbose (its one weak FLASK metric).
3. Huang et al., *Large Language Models Cannot Self-Correct Reasoning Yet*,
   ICLR 2024 — https://arxiv.org/abs/2310.01798. Intrinsic self-correction without
   external feedback does not work and can degrade reasoning. This is why the
   pipeline adds *external* evidence (other panel answers) instead of asking a
   model to review itself.
4. Shi et al., *Judging the Judges: A Systematic Study of Position Bias in
   LLM-as-a-Judge* — https://arxiv.org/html/2406.07791v9. Position bias is real,
   not random, varies by judge and task, and is measured by swapping order. The
   control is not to present a stable order — hence the shuffle.
5. Wang et al., *Rethinking Mixture-of-Agents: Is Mixing Different LLMs
   Beneficial?* — https://arxiv.org/abs/2502.00674. Mixing helps mainly through
   diversity; repeated samples of one model are weaker. Directly relevant to
   ML AI's shared backend.
6. Liu et al., *LLMs as a Jury: Cross-Model Consensus Can Outperform Process
   Reward Models for LLM Reasoning* — https://arxiv.org/abs/2607.10139.
   Cross-model consensus selects correct answers better than self-consistency
   and than a model scoring its own candidates — the argument for using panelists
   from *different providers* when available.
7. *When Self-Consistency Backfires: Majority Vote Hurts the Majority of Hard
   Science Problems for Small LLMs* — https://arxiv.org/html/2608.11403v3.
   Majority vote lowers per-problem accuracy on many hard problems for small
   models; gates on confidence also fail. This is the case for a judge that
   reasons over the panel rather than counting votes.
8. *AgentAuditor: Auditing Multi-Agent LLM Reasoning Trees Outperforms Majority
   Vote and LLM-as-Judge* — https://arxiv.org/abs/2602.09341. Aggregating over
   reasoning, not final answers, gains up to 5 points absolute over majority vote.
9. Anthropic, *Extended thinking* — https://docs.anthropic.com/en/docs/build-with-claude/extended-thinking
   (301 → platform.claude.com). Thinking tokens count toward `max_tokens`;
   `budget_tokens` must be lower than `max_tokens`. The rule that produced the
   judge-budget and panel-floor fixes.
10. LiteLLM, *Reasoning content* — https://docs.litellm.ai/docs/reasoning_content.
    Effort level → budget mapping (minimal 1024 … max 16384), used to size the
    judge budget.
11. OpenAI Cookbook, *Techniques to improve reliability* —
    https://developers.openai.com/cookbook/articles/techniques_to_improve_reliability.
    Ensemble over multiple prompts/samples; instruct the model to admit
    uncertainty rather than invent — the basis of the "no unsupported facts"
    clause.
12. Together AI, *Together MoA* — https://www.together.ai/blog/together-moa.
    Practitioner description of proposers vs aggregator and why aggregator choice
    dominates quality.
13. Chow et al., *Inference-Aware Fine-Tuning for Best-of-N Sampling* —
    https://arxiv.org/html/2412.15287v1. Best-of-N background: a verifier picks
    among N candidates; motivates the "serve the strongest panel answer" fallback.
14. Troshin et al., *Control the Temperature: Selective Sampling for Diverse and
    High-Quality LLM Outputs* — https://arxiv.org/abs/2510.01218. Diversity and
    quality trade off; temperature alone is a blunt knob.
15. Google, *Thinking / thinking_budget* —
    https://docs.cloud.google.com/gemini-enterprise-agent-platform/models/thinking.
    Second provider confirming the thinking-budget-below-output-budget rule.

Supporting sources consulted for the surrounding claims (search results, key
findings verified above where they matter):

16. Evidently AI, *LLM-as-a-judge guide* — https://www.evidentlyai.com/llm-guide/llm-as-a-judge
    (position and verbosity bias).
17. *A Systematic, Large-Scale Evaluation of LLM-as-a-Judge Models* —
    https://arxiv.org/html/2606.19544v1 (A/B and B/A orderings for consistency).
18. *LLM as a Judge: How It Works, Biases, and Best Practices* —
    https://rapidfire.ai/learn/llm-as-a-judge.
19. *On Cost-Effective LLM-as-a-Judge Improvement Techniques* —
    https://arxiv.org/pdf/2604.13717 (self-consistency inside the judge).
20. *When the Judge Should Not Decide: Evidence-Locked, Non-Compensatory
    Selection* — https://arxiv.org/html/2608.07813v1 (the decision rule matters
    more than judge accuracy).
21. *Verification Beats Voting, If the Verifier Is Stronger* —
    https://arxiv.org/html/2611.38395 (verification vs vote).
22. *Reasoning Consensus: Auditable Chain-of-thought Ensembling via Weighted DAG
    Aggregation* — https://arxiv.org/html/2607.27783v2 (aggregate over reasoning).

## What this buys, honestly

- Within one provider, combining the four ids is a **self-consistency ensemble
  with a synthesizer** — a modest gain at best, and only because the panel is now
  sampled diversely and the judge has room to reason.
- The large win claimed by MoA requires **panelists from different providers**.
  The same combo shape with e.g. `deepseek/...`, `openrouter/...` and
  `mlai/pixis-opus` as proposers and a strong judge is where the literature
  predicts a real jump. That is a config change, not a code change.

## Verified

`go build`, `go vet`, `gofmt` clean. `go test ./internal/handlers/chat/
./internal/providers/ ./internal/proxy/executor/ ./internal/handlers/dashboard/
./internal/handlers/oauth/ ./tools/sitegen/... -count=1` green. Live, on Railway:
`mlai/pixis-opus`, `mlai/pixis`, `mlai/pixis-sol`, `mlai/ml-ai-forge` all answer
via `/v1`; frontier ids return 402; `mlai/max`-shaped fusion requests reach the
judge and the judge now receives a usable budget.

Not verified: an end-to-end quality improvement measurement (no held-out
benchmark was run). The changes are evidence-backed, not benchmark-proven.

## Live results: one-provider panel vs heterogeneous panel

Two combos were created on the deployment and compared.

| Combo | Panelists | Provider spread |
|---|---|---|
| `mlai-max` | `mlai/pixis-opus`, `pixis-sol`, `pixis` | one backend |
| `mlai-moa` | `ea/GLM-5.3`, `ea/moonshotai/Kimi-K3`, `Felo/glm-5.3`, `mlai/pixis-opus` | river, Felo, ML AI |

Judge for both: `mlai/pixis-opus`.

Measured on the live gateway:

- **Logic puzzle (contradictory truth-teller/liar).** Both combos answered
  correctly ("inconsistent — 100 yes answers, not 60"). `mlai-max` 22 s,
  `mlai-moa` 40 s. Single `pixis-opus` was also correct but less complete.
- **Knowledge task (Redis pub/sub exactly-once failure modes).** Comparable
  length (233 / 238 / 252 words) but the heterogeneous panel added material no
  single answer produced: the pending-entries list and `XAUTOCLAIM` recovery,
  the observation that pub/sub fan-out duplicates work when you scale workers,
  and the failover bug where subscriptions are not replicated. `mlai-moa` also
  named the non-Redis equivalents (SQS visibility timeout, RabbitMQ manual ack).
  Costs: 17 s single, 32 s `ea/GLM-5.3`, 49 s `mlai-moa`.

Interpretation: the heterogeneous panel is a real quality gain on knowledge
tasks and no worse on logic. It costs roughly 1.5–3x the latency of one model.
A same-provider panel is a self-consistency ensemble and buys much less — which
is exactly what the MoA diversity ablation predicts.

Note on the deployment's provider mix at the time: only `ea` (river), `Felo`
and `mlai` had working chat credentials. `antigravity`/`agy-acp` connections
returned 404/503 (they need re-OAuth) and several compatible nodes were
unauthorized, so they could not be used as panelists.
