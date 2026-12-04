### fix(mlai): a closed run is re-minted instead of failing every turn

`/v1/messages` from Claude Code against `mlai/pixis-opus` returned
`409 run_finished — "This run has ended. Start a new task."` on every request.
The run token cached by the executor was minted earlier and had since been
closed server-side (budget reached, a newer run for the same project, or a
platform timeout), while its JWT still looked unexpired — so expiry-based
refreshing never fired and the cache kept handing out a dead run.

mlai-proxy (the reference implementation) only refreshes on 401 and 429 because
it mints a run whenever the budget trips; a gateway that keeps runs across many
conversations also sees 409, which the port did not classify as "spent".

`mlaiRunIsDead` now treats 401, 429 and a 409 whose body carries
`run_finished`/"run has ended" as a dead run, so the cache entry is dropped and
the request is replayed once on a freshly minted run. A 409 for any other reason
(a project conflict) is left alone — burning a new run for it would hide the
real error.

Verified: `go test ./internal/proxy/executor/ -count=1` green (26.8s), including
`TestMLAIRunIsDead` for the three statuses and for an unrelated 409; `go vet`
and `gofmt` clean.
