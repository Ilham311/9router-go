package chat

import (
	"context"
	json "encoding/json/v2"
	"fmt"
	"net/http"

	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
)

// ---- Fusion (parallel fan-out + judge synthesis) ----

// fusionResult holds a single panel model's response.
type fusionResult struct {
	model string
	body  []byte
	ok    bool
	err   error
}

// FusionTuning tunes parallel-collection behavior of combo fusion.
// Matches JS FUSION_DEFAULTS in open-sse/services/combo.js.
type FusionTuning struct {
	MinPanel           int `json:"minPanel"`
	StragglerGraceMs   int `json:"stragglerGraceMs"`
	PanelHardTimeoutMs int `json:"panelHardTimeoutMs"`
}

var fusionDefaults = FusionTuning{
	MinPanel:           2,
	StragglerGraceMs:   8000,
	PanelHardTimeoutMs: 90000,
}

// handleFusion implements combo fusion: parallel model fan-out + judge synthesis.
// Matches JS handleFusionChat in combo.js.
func (h *ChatHandler) handleFusion(ctx context.Context, w http.ResponseWriter, body []byte, comboModels []string, strategy string, isStream bool, translateResponse bool, comboName string, stickyLimit int, customJudgeModel string) {
	cw := newCommittedResponseWriter(w)
	if h.Repo != nil {
		avail := h.loadComboAvailability(ctx)
		comboModels, _ = avail.filterModels(comboModels)
		if len(comboModels) == 0 {
			handlerutil.WriteJSONError(cw, http.StatusServiceUnavailable, "all fusion combo models are currently disabled or unavailable")
			return
		}
		if customJudgeModel != "" && !avail.isEntryAvailable(customJudgeModel) {
			customJudgeModel = ""
		}
	}
	panel := h.ApplyComboStrategy(strategy, comboModels, comboName, stickyLimit)
	if len(panel) == 0 {
		handlerutil.WriteJSONError(cw, http.StatusBadRequest, "fusion combo has no models")
		return
	}
	if len(panel) == 1 {
		h.handleComboFallback(ctx, cw, body, panel, "fallback", isStream, translateResponse, comboName, stickyLimit)
		return
	}

	// Build panel body: strip tools → prose, force non-streaming
	var panelBody map[string]any
	if err := json.Unmarshal(body, &panelBody); err != nil {
		handlerutil.WriteJSONError(cw, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if msgs, ok := panelBody["messages"].([]any); ok {
		panelBody["messages"] = flattenToolHistory(msgs)
	}
	panelBody["stream"] = false
	delete(panelBody, "tools")
	delete(panelBody, "tool_choice")
	// A reasoning-only panelist spends the budget inside its thinking and
	// returns empty content when the ceiling is small. Floor it here so the
	// judge always sees an answer to work with.
	if hasNoPositiveMaxTokens(panelBody, "max_tokens", "max_completion_tokens") {
		panelBody["max_tokens"] = fusionMaxTokensFloor
	}
	panelJSON, err := json.Marshal(panelBody)
	if err != nil {
		handlerutil.WriteJSONError(cw, http.StatusInternalServerError, "failed to marshal panel body")
		return
	}
	// Each panelist is asked for a diverse path: the same request at
	// temperature 0 from N models of one backend is one sample, not a panel.
	panelJSON = preparePanelBody(panelJSON, true)

	// Fan-out panel calls (ctx aborts stragglers the panel moves on without).
	ft := fusionDefaults
	calls := make([]func(context.Context) *fusionResult, len(panel))
	for i, entry := range panel {
		calls[i] = h.makePanelCall(panelJSON, entry, comboName)
	}

	settled := collectPanel(ctx, calls, ft)

	// Extract successful answers
	var answers []fusionAnswer
	judgeModel := panel[0] // default: first panel model
	if customJudgeModel != "" {
		judgeModel = customJudgeModel
	}
	for i, res := range settled {
		if res == nil || !res.ok {
			continue
		}
		text := extractPanelText(res.body)
		if text == "" {
			continue
		}
		answers = append(answers, fusionAnswer{model: panel[i], text: text})
	}

	// Degradation. A panel is an availability mechanism, so it must not be
	// all-or-nothing: providers rot (an expired lease, a 401, an empty answer
	// from one backend) and a combo that dies when its first-choice panelists
	// fail is strictly less reliable than the single-model combo it replaced.
	// This is what produced "503 all fusion panel models failed" on a combo
	// whose provider credentials were fine — one panelist answered with an
	// empty body, the others were skipped for a transient upstream error, and
	// the whole request failed even though the combo's own members were
	// reachable.
	if len(answers) == 0 {
		h.handleFusionDegradedPanel(ctx, cw, body, panel, isStream, translateResponse, comboName, stickyLimit)
		return
	}
	if len(answers) == 1 {
		h.handleComboFallback(ctx, cw, body, []string{answers[0].model}, "fallback", isStream, translateResponse, comboName, stickyLimit)
		return
	}

	// Judge synthesizes final answer
	judgeBody := appendUserTurn(body, buildJudgePrompt(answers))

	var ub map[string]any
	if err := json.Unmarshal(judgeBody, &ub); err != nil {
		log.Error("fusion", "unmarshal judge body failed", "error", err)
		handlerutil.WriteJSONError(cw, http.StatusInternalServerError, "failed to parse judge request")
		return
	}
	ub["model"] = judgeModel
	// The judge writes a whole answer after reading N of them, so it needs room
	// of its own. The client's budget describes the single answer it expects;
	// inheriting it here means a small ceiling (8000 tokens of reasoning is
	// normal for this backend) leaves the judge with nothing to say after
	// thinking, and the client receives content:null with finish_reason
	// "length" — an empty answer where a synthesized one was promised.
	if !hasSufficientMaxTokens(ub, fusionJudgeMinTokens, "max_tokens", "max_completion_tokens") {
		ub["max_tokens"] = fusionJudgeMinTokens
		delete(ub, "max_completion_tokens")
	}
	// Judging at temperature 0 makes position bias the deciding factor: with
	// near-identical panel answers it resolves a tie on whoever arrived first.
	if isZeroTemperature(ub, "temperature", "top_p") {
		ub["temperature"] = 0.3
	}
	ctx = h.applyJailbreak(ctx, ub, comboName, judgeModel)
	if isStream {
		ub["stream"] = true
	} else {
		delete(ub, "stream")
	}
	judgeJSON, err := json.Marshal(ub)
	if err != nil {
		log.Error("combo", "marshal judge body failed", "error", err)
		handlerutil.WriteJSONError(cw, http.StatusInternalServerError, "failed to marshal judge request")
		return
	}

	modelInfo := h.resolveModelEntry(ctx, judgeModel)
	if modelInfo == nil {
		handlerutil.WriteJSONError(cw, http.StatusBadGateway, fmt.Sprintf("unresolved judge model: %s", judgeModel))
		return
	}

	// The judge is the synthesis, so when it produces nothing usable the caller
	// must not receive content:null after paying for the panel and the judge's
	// reasoning. The strongest panel answer was already generated and paid for;
	// serving it is strictly better than an empty completion.
	jw := &responseBuffer{header: http.Header{}}
	h.handleSingleModel(ctx, jw, judgeJSON, modelInfo, false, translateResponse)
	if judgeAnswerUsable(jw.body.Bytes()) {
		publishBuffered(cw, jw)
		return
	}
	log.Warn("fusion", "judge produced no usable answer; serving the strongest panel answer", "judge", judgeModel)
	best := strongestPanelAnswer(answers)
	h.handleComboFallback(ctx, cw, body, []string{best.model}, "fallback", isStream, translateResponse, comboName, stickyLimit)
}

// handleFusionDegradedPanel is the fusion panel's last resort: no panelist
// produced a usable answer, so run the combo's members as an ordinary
// fallback chain instead of failing the request.
//
// The panel is a quality mechanism, not a gate. Every member of the chain was
// already a legitimate answer source before it was promoted into a panel, so
// falling back to it preserves the combo's availability guarantee — the
// operator picked these providers, and one of them may still answer even when
// the parallel round produced nothing (a panelist that echoed an empty body,
// a straggler dropped by the grace timer, an upstream that refuses the
// tools-stripped panel body but accepts the real one).
//
// A genuine "nothing can serve this" still surfaces, but it comes from the
// fallback chain as its own upstream error rather than as a fusion-specific 503
// that hides which provider failed and why.
func (h *ChatHandler) handleFusionDegradedPanel(
	ctx context.Context, cw *committedResponseWriter, body []byte,
	panel []string, isStream, translateResponse bool, comboName string, stickyLimit int,
) {
	log.Warn("fusion", "no panelist produced a usable answer; falling back to the combo members",
		"combo", comboName, "panel", len(panel))
	if len(panel) == 0 {
		handlerutil.WriteJSONError(cw, http.StatusServiceUnavailable, "fusion combo has no models")
		return
	}
	h.handleComboFallback(ctx, cw, body, panel, "fallback", isStream, translateResponse, comboName, stickyLimit)
}
