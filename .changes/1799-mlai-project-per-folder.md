### fix(mlai): one project per folder, not one per run

mlai-proxy keeps one uuid per folder in `projects.json`, so every run in a
folder joins the same upstream project. The port passed an empty project and
`NewMLAIProjectID` minted a **fresh random uuid on every run**, so each run
became its own upstream project — inflating the project and session count the
platform sees for one folder.

`StartMLAIRun` now derives the id from `(account scope, folder)` with
`MLAIProjectIDFor` (sha256 over a fixed namespace, shaped as a v5 uuid). The
scope is the connection id, or a hash of the device token when a request
carries none, so two ML AI connections pinning the same folder string do not
share a project — mlai-proxy is single-user and never had to separate them.
`NewMLAIProjectID` stays as the fallback for a caller with no folder to key on.

Verified in CI: `go test ./internal/proxy/executor/ -count=1`, `gofmt`.
