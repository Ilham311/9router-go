### fix(combo): a fusion judge keeps its own budget and never answers with null

Two defects surfaced by running a fusion combo of ML AI Code models on the live
gateway:

**The judge inherited the client's budget.** A request with `max_tokens: 16`
gave the synthesizing call 16 tokens, all of which the reasoning backend spent
thinking; the client received `content: null` with `finish_reason: "length"`.
The judge now gets `fusionJudgeMinTokens` (16384) whenever the caller's budget
is smaller, which is the `budget_tokens`-plus-`max_tokens` rule the
extended-thinking docs state for reasoning models. A caller asking for more
keeps their number.

**An unusable judge answer was forwarded as the synthesis.** The panel and the
judge's reasoning are both paid for; returning an empty completion after that
spend is strictly worse than returning the strongest panel answer already
generated. `judgeAnswerUsable` treats `content: null`, whitespace-only content
and malformed bodies as failures (a `tool_calls` answer still counts), and
`strongestPanelAnswer` serves the longest usable panel response through the
normal fallback path.

Verified: `go test ./internal/handlers/chat/ -count=1` green (177s). New tests:
`judgeAnswerUsable` across empty/blank/tool-call/garbage, the longest-answer
choice, and the judge-budget rule. `go build`, `go vet`, `gofmt` clean.
