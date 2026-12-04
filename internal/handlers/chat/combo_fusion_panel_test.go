package chat

import (
	json "encoding/json/v2"
	"strings"
	"testing"
)

// A reasoning-only panelist spends the budget in thinking; a small ceiling
// returns empty content and the judge sees nothing. Measured on ML AI Code:
// max_tokens=400 was entirely reasoning_tokens.
func TestPreparePanelBodyFloorsMaxTokens(t *testing.T) {
	out := preparePanelBody([]byte(`{"model":"m","messages":[],"max_tokens":100}`), false)
	var m map[string]any
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got := m["max_tokens"]; got != float64(100) {
		t.Errorf("an explicit budget was overwritten: %v", got)
	}

	out = preparePanelBody([]byte(`{"model":"m","messages":[]}`), false)
	_ = json.Unmarshal(out, &m)
	if got, ok := m["max_tokens"].(float64); !ok || got < 4096 {
		t.Errorf("missing budget was not floored: %v", m["max_tokens"])
	}
}

// The same backend behind every model id returns one answer, not N, at
// temperature 0. Diversification must only apply where the client did not ask
// for deterministic sampling.
func TestPreparePanelBodyDiversifiesOnlyUnsetTemperature(t *testing.T) {
	out := preparePanelBody([]byte(`{"model":"m","messages":[]}`), true)
	var m map[string]any
	_ = json.Unmarshal(out, &m)
	if got, _ := m["temperature"].(float64); got != 0.8 {
		t.Errorf("temperature = %v, want 0.8 for a diverse panel", m["temperature"])
	}

	out = preparePanelBody([]byte(`{"model":"m","messages":[],"temperature":0.2}`), true)
	_ = json.Unmarshal(out, &m)
	if got, _ := m["temperature"].(float64); got != 0.2 {
		t.Errorf("an explicit temperature was overwritten: %v", got)
	}

	// diversify=false (the judge) leaves sampling alone.
	m = map[string]any{}
	out = preparePanelBody([]byte(`{"model":"m","messages":[]}`), false)
	_ = json.Unmarshal(out, &m)
	if _, ok := m["temperature"]; ok {
		t.Errorf("temperature was set although diversify=false: %v", m["temperature"])
	}
}

func TestPreparePanelBodyStripsToolsAndStream(t *testing.T) {
	out := preparePanelBody([]byte(`{"model":"m","stream":true,"tools":[{"x":1}],"tool_choice":"auto"}`), false)
	var m map[string]any
	_ = json.Unmarshal(out, &m)
	if m["stream"] != false {
		t.Errorf("stream not forced off: %v", m["stream"])
	}
	if _, ok := m["tools"]; ok {
		t.Error("tools survived")
	}
	if _, ok := m["tool_choice"]; ok {
		t.Error("tool_choice survived")
	}
}

// The judge prompt must carry the mitigations the position-bias and verbosity
// studies ask for, and must forbid inventing facts.
func TestBuildJudgePromptMitigations(t *testing.T) {
	p := buildJudgePrompt([]fusionAnswer{{model: "a", text: "A1"}, {model: "b", text: "B1"}})
	for _, want := range []string{"Do not reward length", "random order", "Do not introduce facts", "Fix errors rather than vote"} {
		if !strings.Contains(p, want) {
			t.Errorf("judge prompt missing %q", want)
		}
	}
	if strings.Contains(p, "First, internally analyze") {
		t.Error("the old single-paragraph instruction survived")
	}
}

func TestShuffledIndexesIsAPermutation(t *testing.T) {
	idx := shuffledIndexes(6)
	seen := map[int]bool{}
	for _, v := range idx {
		if v < 0 || v >= 6 || seen[v] {
			t.Fatalf("not a permutation: %v", idx)
		}
		seen[v] = true
	}
}

// A reasoning backend that runs out of budget answers content:null with
// finish_reason "length". That must not be forwarded as the synthesis.
func TestJudgeAnswerUsable(t *testing.T) {
	empty := []byte(`{"choices":[{"message":{"content":null},"finish_reason":"length"}]}`)
	if judgeAnswerUsable(empty) {
		t.Error("an empty judge answer was treated as usable")
	}
	blank := []byte(`{"choices":[{"message":{"content":"   "}}]}`)
	if judgeAnswerUsable(blank) {
		t.Error("a whitespace-only judge answer was treated as usable")
	}
	good := []byte(`{"choices":[{"message":{"content":"9 remain."},"finish_reason":"stop"}]}`)
	if !judgeAnswerUsable(good) {
		t.Error("a real judge answer was rejected")
	}
	// A tool call is a valid answer even when content is null.
	tool := []byte(`{"choices":[{"message":{"content":null,"tool_calls":[{"id":"1"}]}}]}`)
	if !judgeAnswerUsable(tool) {
		t.Error("a tool-call answer was rejected")
	}
	if judgeAnswerUsable(nil) || judgeAnswerUsable([]byte("not json")) {
		t.Error("garbage was treated as a usable answer")
	}
}

func TestStrongestPanelAnswerPicksLongest(t *testing.T) {
	got := strongestPanelAnswer([]fusionAnswer{{model: "a", text: "short"}, {model: "b", text: "a much longer answer"}, {model: "c", text: "mid"}})
	if got.model != "b" {
		t.Errorf("picked %q, want the longest answer's model", got.model)
	}
}

// The judge must get its own budget rather than inherit a small client one.
func TestJudgeBudgetIsNotTheClients(t *testing.T) {
	body := map[string]any{"max_tokens": float64(16)}
	if hasSufficientMaxTokens(body, fusionJudgeMinTokens, "max_tokens", "max_completion_tokens") {
		t.Error("a 16-token client budget was treated as enough for the judge")
	}
	body = map[string]any{"max_tokens": float64(32000)}
	if !hasSufficientMaxTokens(body, fusionJudgeMinTokens, "max_tokens", "max_completion_tokens") {
		t.Error("a larger explicit budget was not honoured")
	}
}
