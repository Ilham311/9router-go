package media

import (
	"io"
	"strings"
	"testing"
)

// readAllProbe drains a probe payload so a test can assert its shape.
func readAllProbe(t *testing.T, p probePayload) string {
	t.Helper()
	b, err := io.ReadAll(p.body)
	if err != nil {
		t.Fatalf("read probe body: %v", err)
	}
	return string(b)
}

// The Test button for a web provider used to answer "unsupported model kind",
// and even once accepted it would have sent a chat body to /v1/search. These
// pin the two halves: the kind is routable, and the probe body matches the lane.
func TestProbeForWebKindsBuildsLaneBodies(t *testing.T) {
	search := probeFor("webSearch", "treg/search")
	body := readAllProbe(t, search)
	if !strings.Contains(body, `"query"`) {
		t.Errorf("search probe body has no query: %s", body)
	}
	if !strings.Contains(body, "treg/search") {
		t.Errorf("search probe body does not name the model: %s", body)
	}
	if strings.Contains(body, `"messages"`) {
		t.Errorf("search probe must not send a chat body: %s", body)
	}

	fetch := probeFor("webFetch", "treg/fetch")
	body = readAllProbe(t, fetch)
	if !strings.Contains(body, `"url"`) {
		t.Errorf("fetch probe body has no url: %s", body)
	}
	if strings.Contains(body, `"messages"`) {
		t.Errorf("fetch probe must not send a chat body: %s", body)
	}
}

func TestProbePathWebKinds(t *testing.T) {
	if got := probePath("webSearch"); got != "/v1/search" {
		t.Errorf("webSearch path = %q, want /v1/search", got)
	}
	if got := probePath("webFetch"); got != "/v1/web/fetch" {
		t.Errorf("webFetch path = %q, want /v1/web/fetch", got)
	}
}

// An empty lane answer is a failure, not a pass: "the account answered but
// found nothing" is exactly the state an operator must not read as healthy.
func TestWebProbeVerdictsRejectEmptyAnswers(t *testing.T) {
	if got := verdictForKind("webSearch", parseProbeBody([]byte(`{"results":[]}`)), 200); got.OK {
		t.Error("an empty results array must fail the search probe")
	}
	if got := verdictForKind("webSearch", parseProbeBody([]byte(`{"results":[{"title":"x","url":"https://x"}]}`)), 200); !got.OK {
		t.Errorf("a result row must pass the search probe: %+v", got)
	}
	if got := verdictForKind("webFetch", parseProbeBody([]byte(`{"content":{"text":""}}`)), 200); got.OK {
		t.Error("empty extracted content must fail the fetch probe")
	}
	if got := verdictForKind("webFetch", parseProbeBody([]byte(`{"content":{"text":"hello"}}`)), 200); !got.OK {
		t.Errorf("non-empty content must pass the fetch probe: %+v", got)
	}
}
