package executor

import (
	"bytes"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"9router/proxy/internal/constants"
	"9router/proxy/internal/providers"
	"9router/proxy/internal/proxy"
)

// ForwardMLAI serves the ML AI Code lane (code.ml.ai).
//
// The upstream is ordinary OpenAI Chat Completions in shape, but its auth is
// not: the connection holds a device token, and every turn runs on a run token
// minted per model (see mlai_tokens.go). On top of that, the upstream always
// sees the wire model `mlai-code` while the client named pixis-opus and
// friends, so the `model` field is rewritten on the way in and back on the way
// out, exactly as mlai-proxy does.
func ForwardMLAI(w http.ResponseWriter, req *Request) error {
	if req.Config == nil {
		return fmt.Errorf("mlai: no provider config")
	}
	model := mlaiRequestedModel(req)
	if problem := providers.MLAICredentialProblem(req.APIKey); problem != "" {
		return fmt.Errorf("mlai: %s", problem)
	}
	// Refuse before spending a run: the platform binds a run to the model, so a
	// frontier model with no credits would burn a run start to learn what
	// mlai-proxy answers up front (402), and an unknown id would reach the
	// upstream as a generic failure instead of naming the choices.
	if err := mlaiCheckModel(model); err != nil {
		return err
	}
	folder := mlaiFolderFor(req)
	scope := mlaiScope(req.ConnectionID, req.APIKey)

	do := HTTPMLAIDoer(req.Client)
	run, err := ResolveMLAIRun(req.Ctx, do, scope, req.APIKey, model, folder)
	if err != nil {
		return fmt.Errorf("mlai: %w", err)
	}

	body := rewriteBodyModel(req.Body, run.wireModel)
	baseURL := mlaiChatURL(req, run)

	var resp *http.Response
	for attempt := 0; ; attempt++ {
		resp, err = proxy.DoRequest(req.Ctx, req.Client, http.MethodPost, baseURL, mlaiChatHeaders(run.token, req.IsStream), body)
		if err == nil {
			break
		}
		var ue *proxy.UpstreamError
		if attempt == 0 && errors.As(err, &ue) && mlaiRunIsDead(ue) {
			ForgetMLAIRun(scope, folder, model)
			fresh, rerr := ResolveMLAIRun(req.Ctx, do, scope, req.APIKey, model, folder)
			if rerr != nil {
				return err
			}
			run = fresh
			body = rewriteBodyModel(req.Body, run.wireModel)
			baseURL = mlaiChatURL(req, run)
			continue
		}
		return err
	}
	defer resp.Body.Close()

	forwardUpstreamResponseHeaders(w, resp.Header)

	requested := model
	if req.IsStream {
		patched := &mlaiModelRewriteReader{src: resp.Body, model: requested}
		// The stream's terminal usage is only known once the turn is over, so
		// it is folded in after the copier returns rather than per chunk.
		streamErr := execSSEStream(w, patched, req)
		if total := patched.lastUsage; total > 0 {
			RecordMLAIUsage(scope, folder, model, run.runID, total)
		}
		return streamErr
	}
	return jsonResponseMLAI(req, w, resp.Body, requested, scope, folder, model, run)
}

// jsonResponseMLAI writes a whole answer after rewriting its `model` field and
// folding usage.total_tokens into the run's budget counter.
//
// The rewrite has to happen on the bytes, but everything else about serving a
// whole answer — guardrails, the zero-content probe, an SSE body that a
// stream-only upstream mislabelled as JSON, the Claude/Responses translation
// and the log buffer — lives in jsonResponse. So the body is rewritten here and
// handed to that shared path rather than reimplemented.
func jsonResponseMLAI(req *Request, w http.ResponseWriter, upstream io.Reader, requested, scope, folder, model string, run mlaiRun) error {
	raw, err := io.ReadAll(io.LimitReader(upstream, constants.MaxUpstreamBodyBytes))
	if err != nil {
		return fmt.Errorf("mlai: read upstream body: %w", err)
	}
	raw = rewriteResponseModel(raw, requested)

	var out struct {
		Usage struct {
			TotalTokens int `json:"total_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &out); err == nil && out.Usage.TotalTokens > 0 {
		RecordMLAIUsage(scope, folder, model, run.runID, out.Usage.TotalTokens)
	}

	return jsonResponse(req.Ctx, w, bytes.NewReader(raw), req.TranslateResp, req.ResponseBuf)
}

// mlaiRequestedModel returns the model the client named, from the body (the
// chat dispatcher leaves Request.ModelName unset) with ModelName as fallback.
// The dispatcher already strips the published prefix, but an internal relay or
// a test rig can hand over `mlai/pixis-opus`, and the platform binds the run to
// a bare id.
func mlaiRequestedModel(req *Request) string {
	model := strings.TrimSpace(bodyModel(req.Body))
	if model == "" {
		model = strings.TrimSpace(req.ModelName)
	}
	for _, prefix := range []string{"mlai/", "ml-ai/"} {
		if rest, ok := strings.CutPrefix(model, prefix); ok {
			return rest
		}
	}
	return model
}

// mlaiCheckModel mirrors mlai-proxy's valid_model/frontier gate. An empty model
// is allowed through: the upstream substitutes its default, and refusing here
// would break a client that omits it.
func mlaiCheckModel(model string) error {
	model = strings.TrimSpace(model)
	if model == "" || model == MLAIWireModel {
		return nil
	}
	if label, frontier := MLAIFrontierModels[model]; frontier {
		return proxy.UpstreamFailure(http.StatusPaymentRequired, fmt.Sprintf(
			"model %q (%s) requires frontier credits; available without credits: %s",
			model, label, strings.Join(MLAIFreeModels, ", ")))
	}
	for _, free := range MLAIFreeModels {
		if model == free {
			return nil
		}
	}
	return proxy.UpstreamFailure(http.StatusBadRequest, fmt.Sprintf(
		"unknown model %q; choose one of: %s", model, strings.Join(MLAIFreeModels, ", ")))
}

// mlaiFolderFor reads the project folder a connection pinned, if any.
//
// The default is expanded and made absolute here rather than left as "~": the
// upstream binds a project id to the folder string it is handed, and `~` is a
// shell convention, not a path. On a server that means an operator who pins
// "~/proj" does not get one project per redeploy with a different HOME.
func mlaiFolderFor(req *Request) string {
	if req.ConnData != nil {
		if v, ok := req.ConnData["folder"].(string); ok && strings.TrimSpace(v) != "" {
			return mlaiAbsFolder(strings.TrimSpace(v))
		}
	}
	if req.Config != nil {
		if v, ok := req.Config.StaticHeaders["X-MLAI-Folder"]; ok && strings.TrimSpace(v) != "" {
			return mlaiAbsFolder(strings.TrimSpace(v))
		}
	}
	return mlaiAbsFolder(MLAIDefaultFolder)
}

// mlaiAbsFolder expands a leading "~" and makes the path absolute. Any failure
// leaves the operator's value untouched rather than inventing a path.
func mlaiAbsFolder(folder string) string {
	if rest, ok := strings.CutPrefix(folder, "~"); ok {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			folder = home + rest
		}
	}
	if filepath.IsAbs(folder) {
		return filepath.Clean(folder)
	}
	if abs, err := filepath.Abs(folder); err == nil {
		return abs
	}
	return folder
}

// mlaiChatURL prefers the gateway origin the run-start answer advertised
// (some accounts are pinned to a regional gateway), then the connection's
// BaseURL, then the compiled default.
func mlaiChatURL(req *Request, run mlaiRun) string {
	if run.gateway != "" {
		return run.gateway + "/chat/completions"
	}
	if req.Config != nil && strings.TrimSpace(req.Config.BaseURL) != "" {
		return strings.TrimSpace(req.Config.BaseURL)
	}
	return MLAIServer + "/api/model/v1/chat/completions"
}

// mlaiChatHeaders is what the chat endpoint expects: the run token and nothing
// else. Accept follows the streaming flag.
func mlaiChatHeaders(token string, stream bool) map[string]string {
	accept := "application/json"
	if stream {
		accept = "text/event-stream"
	}
	return map[string]string{
		"Content-Type":  "application/json",
		"Accept":        accept,
		"Authorization": "Bearer " + token,
	}
}

// rewriteBodyModel replaces the top-level `model` of a chat request. It only
// touches that one key, so an operator's other fields survive byte-for-byte
// apart from re-marshaling; a body that is not a JSON object is returned as-is.
func rewriteBodyModel(body []byte, model string) []byte {
	if len(body) == 0 || strings.TrimSpace(model) == "" {
		return body
	}
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		return body
	}
	if cur, ok := m["model"].(string); ok && cur == model {
		return body
	}
	m["model"] = model
	out, err := json.Marshal(m)
	if err != nil {
		return body
	}
	return out
}

// rewriteResponseModel rewrites `model` in a complete JSON answer.
func rewriteResponseModel(raw []byte, model string) []byte {
	if len(raw) == 0 || model == "" {
		return raw
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return raw
	}
	if _, ok := m["model"]; !ok {
		return raw
	}
	m["model"] = model
	out, err := json.Marshal(m)
	if err != nil {
		return raw
	}
	return out
}

// rewriteChunkModel rewrites `model` inside one SSE `data:` payload. A payload
// that is not JSON (notably `[DONE]`) is returned untouched.
func rewriteChunkModel(payload []byte, model string) []byte {
	trimmed := bytes.TrimSpace(payload)
	if len(trimmed) == 0 || model == "" || !bytes.HasPrefix(trimmed, []byte("{")) {
		return payload
	}
	var m map[string]any
	if err := json.Unmarshal(trimmed, &m); err != nil {
		return payload
	}
	if _, ok := m["model"]; !ok {
		return payload
	}
	if cur, ok := m["model"].(string); ok && cur == model {
		return payload
	}
	m["model"] = model
	out, err := json.Marshal(m)
	if err != nil {
		return payload
	}
	return out
}

// mlaiModelRewriteReader patches the `model` field of each complete SSE line as
// it streams through, leaving framing (data:, blank lines, [DONE]) intact. It
// mirrors mlai-proxy's per-line rewrite without buffering the whole turn.
type mlaiModelRewriteReader struct {
	src     io.Reader
	model   string
	pending []byte
	out     []byte
	eof     bool
	// lastUsage is the total_tokens of the most recent chunk that carried a
	// usage object. OpenAI streams repeat a cumulative total, so the last one
	// seen is the turn's total; it is what the caller records on the run.
	lastUsage int
}

func (r *mlaiModelRewriteReader) Read(p []byte) (int, error) {
	for len(r.out) == 0 && !r.eof {
		buf := make([]byte, 8192)
		n, err := r.src.Read(buf)
		if n > 0 {
			r.pending = append(r.pending, buf[:n]...)
		}
		if err != nil {
			if err != io.EOF {
				return 0, err
			}
			r.eof = true
			if len(r.pending) > 0 {
				r.out = append(r.out, r.patchLine(r.pending)...)
				r.pending = nil
			}
		}
		for {
			idx := bytes.IndexByte(r.pending, '\n')
			if idx < 0 {
				break
			}
			line := r.pending[:idx+1]
			r.pending = r.pending[idx+1:]
			r.out = append(r.out, r.patchLine(line)...)
		}
	}
	if len(r.out) == 0 {
		if r.eof {
			return 0, io.EOF
		}
		return 0, nil
	}
	n := copy(p, r.out)
	r.out = r.out[n:]
	return n, nil
}

// patchLine rewrites the model of one SSE line. Framing is reproduced exactly
// as received so the scanner downstream sees the same event boundaries.
func (r *mlaiModelRewriteReader) patchLine(line []byte) []byte {
	body, eol := splitEOL(line)
	if !bytes.HasPrefix(body, []byte("data:")) {
		return line
	}
	payload := strings.TrimSpace(string(body[len("data:"):]))
	if payload == "" || payload == "[DONE]" {
		return line
	}
	r.observeUsage([]byte(payload))
	rewritten := rewriteChunkModel([]byte(payload), r.model)
	if bytes.Equal(rewritten, []byte(payload)) {
		return line
	}
	out := append([]byte("data: "), rewritten...)
	return append(out, eol...)
}

// observeUsage remembers the total_tokens of a chunk's usage object.
func (r *mlaiModelRewriteReader) observeUsage(payload []byte) {
	if !bytes.Contains(payload, []byte(`"usage"`)) {
		return
	}
	var chunk struct {
		Usage *struct {
			TotalTokens int `json:"total_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(payload, &chunk); err != nil || chunk.Usage == nil {
		return
	}
	if chunk.Usage.TotalTokens > 0 {
		r.lastUsage = chunk.Usage.TotalTokens
	}
}

// splitEOL returns the line without its terminator plus the terminator itself
// ("\n", "\r\n", or "" on a final unterminated line).
func splitEOL(line []byte) (body, eol []byte) {
	switch {
	case bytes.HasSuffix(line, []byte("\r\n")):
		return line[:len(line)-2], []byte("\r\n")
	case bytes.HasSuffix(line, []byte("\n")):
		return line[:len(line)-1], []byte("\n")
	}
	return line, nil
}

// mlaiRunIsDead reports whether an upstream refusal means the cached run token
// is no longer usable, so the caller should mint a fresh one and replay once.
//
// Three signals, all observed against the live platform:
//
//   - 401 — the token is not valid (mlai-proxy's refresh trigger).
//   - 429 — the run is rate-limited or exhausted (mlai-proxy's other trigger).
//   - 409 run_finished — "This run has ended. Start a new task." A run that was
//     minted earlier but has since been closed by the platform (budget reached,
//     a newer run for the same project, or a server-side timeout) answers 409
//     while still carrying a token whose JWT looks valid. mlai-proxy never sees
//     this because it mints a new run on every budget trip; a gateway that
//     caches runs across many conversations does, and without this the client
//     got "This run has ended" for every request until the cache expired.
func mlaiRunIsDead(ue *proxy.UpstreamError) bool {
	switch ue.StatusCode {
	case http.StatusUnauthorized, http.StatusTooManyRequests:
		return true
	case http.StatusConflict:
		return bytes.Contains(ue.Body, []byte(`"run_finished"`)) ||
			bytes.Contains(ue.Body, []byte("run has ended"))
	}
	return false
}
