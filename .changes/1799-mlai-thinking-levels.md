### fix(mlai): offer only the efforts the platform actually accepts

The dashboard's thinking picker listed `minimal`, `xhigh` and `max` for every
ML AI Code model, inherited from the `openai` format default. Probed live
against code.ml.ai, all three answer:

    400 {"error":{"message":"The model rejected the request.","code":"upstream_400"}}

while `none`, `low`, `medium` and `high` succeed. A user picking the "most
thinking" option therefore got a hard failure instead of a smarter answer.

A pattern entry now pins ML AI Code to the four accepted levels, with a test
asserting the rejected ones are not offered for any of the four models.

Related, and the reason the queue asked for "one best model": fusion reports
small In/Out numbers per row because each panelist gets the stripped panel
prompt, not because the models are weak. The single-model answer to the same
question is `mlai/pixis-opus` at `reasoning_effort: high`.

Verified: `go test ./internal/providers/ ./internal/thinking/ -count=1` green.
