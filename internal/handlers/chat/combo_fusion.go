package chat

import (
	json "9router/proxy/internal/fastjson"
	"bytes"
	"context"
	"fmt"
	"math/rand"
	"net/http"
	"strings"
	"time"

	"9router/proxy/internal/providers"
	"9router/proxy/internal/shutdown"
)

type fusionAnswer struct {
	model string
	text  string
}

// flattenToolHistory converts tool turns to prose so panel models keep context
// without emitting tool_calls. Matches JS flattenToolHistory in combo.js.
func flattenToolHistory(msgs []any) []any {
	out := make([]any, 0, len(msgs))
	for _, m := range msgs {
		msg, ok := m.(map[string]any)
		if !ok {
			out = append(out, m)
			continue
		}
		role, _ := msg["role"].(string)
		content, _ := msg["content"].(string)

		if role == "tool" {
			text := "[Tool result]\n" + content
			out = append(out, map[string]any{"role": "user", "content": text})
			continue
		}

		if role == "assistant" {
			if tcs, ok := msg["tool_calls"].([]any); ok && len(tcs) > 0 {
				var sb strings.Builder
				if content != "" {
					sb.WriteString(content)
					sb.WriteString("\n")
				}
				for _, tc := range tcs {
					tcObj, _ := tc.(map[string]any)
					fn, _ := tcObj["function"].(map[string]any)
					name, _ := fn["name"].(string)
					args, _ := fn["arguments"].(string)
					sb.WriteString(fmt.Sprintf("[Call tool %s(%s)]", name, args))
				}
				out = append(out, map[string]any{
					"role":    "assistant",
					"content": strings.TrimSpace(sb.String()),
				})
				continue
			}
		}

		out = append(out, m)
	}
	return out
}

// stripToolsForNonToolModel drops tool definitions and converts tool turns to
// prose. A tool-capable client can land on a provider/model that cannot emit
// tool_calls (a combo fallback, for example); sending the raw tool history there
// gets an HTTP 400 instead of an answer. The prose form keeps the retrieved
// context in the prompt without advertising tools the model cannot call.
func stripToolsForNonToolModel(body []byte) []byte {
	var obj map[string]any
	if err := json.Unmarshal(body, &obj); err != nil || obj == nil {
		return body
	}
	delete(obj, "tools")
	delete(obj, "tool_choice")
	delete(obj, "functions")
	if msgs, ok := obj["messages"].([]any); ok && len(msgs) > 0 {
		obj["messages"] = flattenToolHistory(msgs)
	}
	out, err := json.Marshal(obj)
	if err != nil {
		return body
	}
	return out
}

// buildJudgePrompt assembles the synthesis step.
//
// The prompt encodes the mitigation the LLM-as-a-judge literature asks for,
// because a judge left to itself mostly measures position and verbosity:
//
//   - Sources are anonymous and their order is shuffled, so "Source 1" is not a
//     reliable win and no panelist is advantaged by arriving first (position
//     bias is confirmed and varies per task in "Judging the Judges", and the
//     standard mitigation is to not present a stable order).
//   - The judge is told not to reward length: verbosity bias is the other
//     measured failure of LLM judges.
//   - It must fix errors rather than pick a winner. MoA's ablation shows
//     synthesis beats an LLM ranker that merely selects one answer, which is
//     why this is a merge instruction and not a "choose the best" one.
//   - It may not introduce facts absent from the panel; a judge that "improves"
//     by inventing is the hallucination path, not the accuracy path.
func buildJudgePrompt(answers []fusionAnswer) string {
	order := shuffledIndexes(len(answers))
	var panel strings.Builder
	for pos, idx := range order {
		panel.WriteString(fmt.Sprintf("[Source %d]\n%s\n\n", pos+1, answers[idx].text))
	}

	return fmt.Sprintf(`You are the JUDGE in a model-fusion panel. %d expert models independently answered the user's most recent request. Their responses are anonymized below and appear in random order.

Do NOT mention that multiple models were used, and do NOT refer to the sources. Produce ONE authoritative final answer addressed directly to the user.
Rules:
- Do not reward length. A longer answer is not a better one; prefer the shortest answer that is complete and correct.
- Do not assume the first source is the best or the last is the most refined. Order carries no information.
- Fix errors rather than vote. Where sources disagree, decide from the substance of the claim, and when you genuinely cannot, state the uncertainty instead of inventing a resolution.
- Do not introduce facts that no source supports. Synthesis may reorder, compress and reconcile; it may not add new claims.

Work through these dimensions internally (do not print them): consensus (agreement across sources — higher confidence), contradictions (resolve on merit), partial coverage (fill gaps only from what the sources support), unique insights (keep them if they hold up), and blind spots every source missed (say so if it matters).
=== PANEL RESPONSES ===
%s=== END PANEL RESPONSES ===
Now write the final answer to the user's original request.`, len(answers), panel.String())
}

// shuffledIndexes returns 0..n-1 in a randomized order.
//
// Randomizing the presentation order (instead of relying on the caller's
// slice order, which is the combo's model order) is what keeps the judge from
// learning "Source 1 wins": the same set of answers is judged without a stable
// positional cue, which is exactly the control the position-bias studies use.
func shuffledIndexes(n int) []int {
	idx := make([]int, n)
	for i := range idx {
		idx[i] = i
	}
	if n < 2 {
		return idx
	}
	r := rand.New(rand.NewSource(time.Now().UnixNano()))
	r.Shuffle(n, func(i, j int) { idx[i], idx[j] = idx[j], idx[i] })
	return idx
}

// collectPanel gathers panel responses with quorum-grace timing.
// Once minPanel answers arrive, a grace timer starts. Returns when
// all settled, grace fires, hard timeout reached, or ctx/shutdown fires.
// Stragglers that lose the race are abandoned via ctx cancel (their HTTP
// requests abort); without this they run uncancelable until upstream
// responds, leaking goroutines + sockets per fusion call.
// Matches JS collectPanel in combo.js.
func collectPanel(ctx context.Context, calls []func(context.Context) *fusionResult, ft FusionTuning) []*fusionResult {
	n := len(calls)
	if n == 0 {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	results := make([]*fusionResult, n)
	type pair struct {
		idx int
		res *fusionResult
	}
	ch := make(chan pair, n)

	for i, call := range calls {
		go func(idx int) {
			select {
			case ch <- pair{idx, call(ctx)}:
			case <-ctx.Done():
			}
		}(i)
	}

	hardTimeout := time.After(time.Duration(ft.PanelHardTimeoutMs) * time.Millisecond)
	var graceTimeout <-chan time.Time

	settled := 0
	okCount := 0

	for settled < n {
		select {
		case p := <-ch:
			results[p.idx] = p.res
			settled++
			if p.res != nil && p.res.ok {
				okCount++
				if okCount >= ft.MinPanel && graceTimeout == nil {
					graceTimeout = time.After(time.Duration(ft.StragglerGraceMs) * time.Millisecond)
				}
			}
		case <-graceTimeout:
			return results
		case <-hardTimeout:
			return results
		case <-ctx.Done():
			return results
		case <-shutdown.Done():
			return results
		}
	}
	return results
}

// makePanelCall returns a closure that resolves one panel model and forwards the
// request. The closure signature matches what collectPanel expects. The ctx
// aborts the upstream HTTP request when the panel moves on without us.
func (h *ChatHandler) makePanelCall(body []byte, entry, comboName string) func(context.Context) *fusionResult {
	return func(ctx context.Context) *fusionResult {
		modelInfo := h.resolveModelEntry(ctx, entry)
		if modelInfo == nil {
			return &fusionResult{model: entry, err: fmt.Errorf("unresolved model: %s", entry)}
		}

		var connID string
		var connData *ConnectionData
		if cfg, ok := providers.KnownProviders[modelInfo.Provider]; ok && (cfg.NoAuth || cfg.DefaultAPIKey != "") {
			connData = &ConnectionData{
				APIKey:      cfg.DefaultAPIKey,
				Provider:    modelInfo.Provider,
				ProxyPoolID: h.ResolveProviderProxyPoolID(modelInfo.Provider),
			}
		} else {
			conn, cData, err := h.getBestConnectionWithContext(ctx, modelInfo.Provider, modelInfo.ConnectionID, nil, modelInfo.Model)
			if err != nil {
				return &fusionResult{model: entry, err: err}
			}
			connID = conn.ID
			connData = cData
		}

		var upstreamBody map[string]any
		if err := json.Unmarshal(body, &upstreamBody); err != nil {
			return &fusionResult{model: entry, err: err}
		}
		upstreamBody["model"] = modelInfo.Model
		ctx = h.applyJailbreak(ctx, upstreamBody, comboName, jailbreakLegIDs(modelInfo.Provider, modelInfo.Model)...)
		upstreamJSON, err := json.Marshal(upstreamBody)
		if err != nil {
			return &fusionResult{model: entry, err: err}
		}

		rec := &responseBuffer{header: http.Header{}}
		fusionParams := forwardRequestParams{
			Ctx: ctx, W: rec, Provider: modelInfo.Provider, Model: modelInfo.Model,
			ConnectionID: connID, ConnData: connData, Body: upstreamJSON, Attempts: 1,
			IsStream: false, TranslateResponse: false, Endpoint: "/v1/chat/completions",
		}
		fwdErr := h.tryForwardWithConnection(fusionParams)
		if fwdErr != nil {
			fwdErr = h.walkPoolOnFreeTierRefusalFor(fusionParams, connID, "", "", fwdErr)
		}
		if fwdErr != nil {
			return &fusionResult{model: entry, err: fwdErr}
		}

		return &fusionResult{model: entry, ok: true, body: rec.body.Bytes()}
	}
}

// responseBuffer is a minimal http.ResponseWriter that captures output in memory.
type responseBuffer struct {
	header http.Header
	body   bytes.Buffer
	code   int
}

func (b *responseBuffer) Header() http.Header         { return b.header }
func (b *responseBuffer) Write(p []byte) (int, error) { return b.body.Write(p) }
func (b *responseBuffer) WriteHeader(code int)        { b.code = code }

// extractPanelText extracts the content text from a chat completion JSON response.
func extractPanelText(body []byte) string {
	var resp struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return ""
	}
	if len(resp.Choices) == 0 {
		return ""
	}
	return resp.Choices[0].Message.Content
}

// appendUserTurn appends a user message with the given content to the messages
// or input array. Restores stream flag from original body.
func appendUserTurn(body []byte, content string) []byte {
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		return body
	}

	userMsg := map[string]any{"role": "user", "content": content}

	if msgs, ok := m["messages"].([]any); ok {
		m["messages"] = append(msgs, userMsg)
	} else if input, ok := m["input"].([]any); ok {
		m["input"] = append(input, userMsg)
	} else {
		m["messages"] = []any{userMsg}
	}

	out, err := json.Marshal(m)
	if err != nil {
		return body
	}
	return out
}

// fusionMaxTokensFloor is the output budget a panelist gets when the client did
// not ask for one. Reasoning models spend the budget inside their thinking
// first, so a small ceiling yields an empty answer with finish_reason "length":
// measured on ML AI Code, max_tokens=400 was consumed entirely by reasoning and
// content came back as "". The floor leaves room for both.
const fusionMaxTokensFloor = 8192

// fusionJudgeMinTokens is the budget handed to the synthesizing call. It is
// deliberately larger than the client's and larger than a panelist's: the judge
// reads every panel answer and then reasons before writing, and on ML AI Code a
// single such turn spent ~8000 reasoning tokens before any content appeared.
const fusionJudgeMinTokens = 16384

// preparePanelBody adapts the client body for one panelist.
//
// Two changes, both measured rather than stylistic:
//
//   - stream is forced off (fusion reads whole answers), and tools are stripped.
//   - max_tokens gets a floor. A reasoning-only upstream burns the client's
//     small budget on thinking and returns empty content, which a judge then
//     sees as "this panelist produced nothing".
//   - temperature becomes 0.8 for a panelist that was given 0 (the default):
//     every ML AI Code model resolves to the same backend, so a deterministic
//     panel is one answer repeated N times. MoA and self-consistency both show
//     that diverse proposers beat identical ones, and temperature 0.7–0.8 is
//     the setting the self-consistency paper used for its sampled paths.
func preparePanelBody(body []byte, diversify bool) []byte {
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil || m == nil {
		return body
	}
	m["stream"] = false
	delete(m, "tools")
	delete(m, "tool_choice")
	if hasNoPositiveMaxTokens(m, "max_tokens", "max_completion_tokens") {
		m["max_tokens"] = fusionMaxTokensFloor
	}
	if diversify && isZeroTemperature(m, "temperature", "top_p") {
		m["temperature"] = 0.8
	}
	out, err := json.Marshal(m)
	if err != nil {
		return body
	}
	return out
}

// hasSufficientMaxTokens reports whether the body already asks for at least
// floor tokens, so an explicit larger budget is never reduced.
func hasSufficientMaxTokens(m map[string]any, floor int, keys ...string) bool {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			if f, ok := toFloat(v); ok && f >= float64(floor) {
				return true
			}
		}
	}
	return false
}

func hasNoPositiveMaxTokens(m map[string]any, keys ...string) bool {
	for _, k := range keys {
		if v, ok := m[k]; ok && numberPositive(v) {
			return false
		}
	}
	return true
}

func numberPositive(v any) bool {
	switch n := v.(type) {
	case float64:
		return n > 0
	case int:
		return n > 0
	case int64:
		return n > 0
	}
	return false
}

// isZeroTemperature reports whether the client pinned the sampling to
// deterministic (or near-deterministic), which a diverse panel must not inherit.
func isZeroTemperature(m map[string]any, tempKey, topPKey string) bool {
	if v, ok := m[tempKey]; ok {
		if numberPositive(v) {
			return false
		}
	}
	if v, ok := m[topPKey]; ok {
		if f, ok := toFloat(v); ok && f > 0 && f < 1 {
			return false
		}
	}
	return true
}

func toFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	}
	return 0, false
}

// judgeAnswerUsable reports whether the judge's whole response is worth sending
// to the client. A reasoning-only backend that exhausts its budget answers
// content:null with finish_reason "length"; that is not an answer, and the
// caller has already paid for it.
func judgeAnswerUsable(body []byte) bool {
	if len(body) == 0 {
		return false
	}
	var resp struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return false
	}
	if len(resp.Choices) == 0 {
		return false
	}
	// A tool call is a valid answer even with empty content.
	if strings.Contains(string(body), `"tool_calls"`) {
		return true
	}
	return strings.TrimSpace(resp.Choices[0].Message.Content) != ""
}

// strongestPanelAnswer picks the panel answer to serve when the judge fails.
// Length is the only signal available without a second judge call, and a
// truncated or empty panelist is already filtered out before this runs.
func strongestPanelAnswer(answers []fusionAnswer) fusionAnswer {
	best := answers[0]
	for _, a := range answers[1:] {
		if len(a.text) > len(best.text) {
			best = a
		}
	}
	return best
}

// publishBuffered copies a buffered single-model response to the client.
func publishBuffered(w http.ResponseWriter, buf *responseBuffer) {
	for k, vs := range buf.header {
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	code := buf.code
	if code == 0 {
		code = http.StatusOK
	}
	w.WriteHeader(code)
	_, _ = w.Write(buf.body.Bytes())
}
