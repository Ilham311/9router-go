### perf(combo): make a fusion panel a panel, not the same answer N times

ML AI Code serves four model ids (`pixis-opus`, `pixis`, `pixis-sol`,
`ml-ai-forge`) that behaved identically in testing — the generated Go and Python
were byte-for-byte equivalent, which is consistent with one shared backend.
Combining them in a fusion combo therefore bought nothing: at temperature 0 the
"panel" was one answer repeated, and a small `max_tokens` made every panelist
return empty content because a reasoning-only backend spends the budget inside
its thinking (`max_tokens=400` produced 400 reasoning tokens and no content).

Three changes, each tied to a published finding:

- **Panelists are diversified.** A panelist that inherits a zero/absent
  temperature is sampled at 0.8, the setting self-consistency used for its
  sampled reasoning paths (Wang et al., 2022). MoA shows multiple different
  proposers beat N samples of one model, so identical panelists were the worst
  possible panel.
- **Output budget is floored at 8192** when the client asks for none, so a
  reasoning-only upstream still has room to answer after thinking. This is the
  `budget_tokens` + `max_tokens` rule from the extended-thinking docs, applied to
  an OpenAI-shaped body that has no separate thinking budget.
- **The judge is de-biased.** Sources are anonymous and their order is
  shuffled (position bias is measured and task-dependent in "Judging the
  Judges", and the standard control is not presenting a stable order); the
  prompt forbids rewarding length (verbosity bias), requires fixing errors
  instead of voting (MoA's ablation: synthesis beats an LLM ranker), and forbids
  introducing facts no source supports. The judge itself runs at 0.3 rather than
  0 so a deterministic tie does not default to whichever answer arrived first.

Verified: `go test ./internal/handlers/chat/ -count=1` green (177s), new tests
pin the budget floor, the temperature override (only when unset), tool/stream
stripping, the shuffle being a permutation, and the judge prompt's mitigation
clauses. `go vet`/`gofmt` clean.

Caveat: the quality gain was NOT measured end-to-end here. The four ML AI ids
share a backend, so a panel of them is a self-consistency ensemble, not a MoA
ensemble of different models; the larger win needs panelists from different
providers.
