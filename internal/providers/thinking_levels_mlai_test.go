package providers

import (
	"slices"
	"testing"
)

// ML AI Code rejects minimal/xhigh/max with upstream_400. The dashboard must not
// offer a level every request would fail on.
func TestMLAIAcceptsOnlyFourClassicEfforts(t *testing.T) {
	for _, model := range []string{"pixis-opus", "pixis", "pixis-sol", "ml-ai-forge"} {
		levels := GetThinkingLevels("mlai", model)
		if len(levels) == 0 {
			t.Fatalf("%s reports no thinking levels", model)
		}
		for _, bad := range []string{"minimal", "xhigh", "max"} {
			if slices.Contains(levels, bad) {
				t.Errorf("%s offers %q, which the upstream answers 400 for", model, bad)
			}
		}
		for _, good := range []string{"none", "low", "medium", "high"} {
			if !slices.Contains(levels, good) {
				t.Errorf("%s is missing %q", model, good)
			}
		}
	}
}
