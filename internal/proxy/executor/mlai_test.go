package executor

import (
	"context"
	"encoding/base64"
	json "encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"9router/proxy/internal/providers"
	"9router/proxy/internal/proxy"
)

func mlaiTestJWT(payload map[string]any) string {
	raw, err := json.Marshal(payload)
	if err != nil {
		panic(err)
	}
	return "mlrun_" + base64.RawURLEncoding.EncodeToString(raw) + ".sig"
}

func TestMLAITokenParsesExpAndBudget(t *testing.T) {
	tok := mlaiTestJWT(map[string]any{"exp": 1796346710990, "budget": 40000000})
	expiry, budget, _ := mlaiInspectToken(tok)
	if budget != 40000000 {
		t.Errorf("budget = %d, want 40000000", budget)
	}
	if expiry.IsZero() || expiry.UnixMilli() != 1796346710990 {
		t.Errorf("expiry = %v, want unix ms 1796346710990", expiry)
	}
}

func TestMLAITokenIgnoresMalformed(t *testing.T) {
	// A non-JWT token must not panic and must report no expiry.
	for _, tok := range []string{"", "mlrun_", "mlrun_notbase64.sig", "plain-device-token", "mlaid_abc"} {
		if expiry, budget, used := mlaiInspectToken(tok); !expiry.IsZero() || budget != 0 || used != 0 {
			t.Errorf("malformed token %q yielded %v/%d/%d", tok, expiry, budget, used)
		}
	}
}

// fakeMLAIDoer records the calls it serves and answers from a script.
type fakeMLAIDoer struct {
	calls  []string
	status int
	body   []byte
	err    error
	// statuses, when non-empty, is consumed one per call before falling back
	// to status/body.
	statuses []int
	bodies   [][]byte
	// sent records the request body of each call, so a test can assert on what
	// the gateway actually asked the upstream for.
	sent [][]byte
}

func (f *fakeMLAIDoer) do(_ context.Context, method, rawURL string, headers map[string]string, reqBody []byte) (int, []byte, error) {
	f.calls = append(f.calls, method+" "+rawURL)
	f.sent = append(f.sent, reqBody)
	if f.err != nil {
		return 0, nil, f.err
	}
	if len(f.statuses) > 0 {
		status := f.statuses[0]
		var body []byte
		if len(f.bodies) > 0 {
			body = f.bodies[0]
		}
		f.statuses, f.bodies = f.statuses[1:], f.bodies[1:]
		return status, body, nil
	}
	return f.status, f.body, nil
}

func TestStartMLAIRunShapesRequestAndParsesGateway(t *testing.T) {
	ResetMLAIRuns()
	token := mlaiTestJWT(map[string]any{"exp": 4102444800000, "budget": 40000000})
	body, _ := json.Marshal(map[string]any{
		"token":   token,
		"model":   map[string]any{"id": "mlai-code"},
		"gateway": "https://gw.example/api/model/v1/",
		"runId":   "run-1",
		"budget":  39000000,
	})
	f := &fakeMLAIDoer{status: 200, body: body}

	run, err := StartMLAIRun(context.Background(), f.do, "conn:1", "mlaid_dev", "pixis-opus", "~/proj", "proj-1")
	if err != nil {
		t.Fatalf("StartMLAIRun: %v", err)
	}
	if run.token != token || run.wireModel != "mlai-code" || run.runID != "run-1" {
		t.Errorf("run = %+v", run)
	}
	if run.gateway != "https://gw.example/api/model/v1" {
		t.Errorf("gateway = %q, trailing slash must be trimmed", run.gateway)
	}
	if run.budget != 39000000 {
		t.Errorf("budget = %d, want response budget to win over the JWT", run.budget)
	}
	if len(f.calls) != 1 || f.calls[0] != "POST https://code.ml.ai/api/laptop" {
		t.Errorf("calls = %v", f.calls)
	}
}

func TestResolveMLAIRunCachesPerFolderAndModel(t *testing.T) {
	ResetMLAIRuns()
	body, _ := json.Marshal(map[string]any{
		"token":  mlaiTestJWT(map[string]any{"exp": 4102444800000, "budget": 40000000}),
		"model":  map[string]any{"id": "mlai-code"},
		"runId":  "r",
		"budget": 40000000,
	})
	f := &fakeMLAIDoer{status: 200, body: body}

	first, err := ResolveMLAIRun(context.Background(), f.do, "conn:c1", "dev", "pixis", "~/a")
	if err != nil {
		t.Fatalf("first: %v", err)
	}
	second, err := ResolveMLAIRun(context.Background(), f.do, "conn:c1", "dev", "pixis", "~/a")
	if err != nil {
		t.Fatalf("second: %v", err)
	}
	if len(f.calls) != 1 {
		t.Fatalf("a cached run was minted twice: calls = %v", f.calls)
	}
	if first.token != second.token {
		t.Error("second resolve returned a different token")
	}

	// A different folder is a different run.
	if _, err := ResolveMLAIRun(context.Background(), f.do, "conn:c1", "dev", "pixis", "~/b"); err != nil {
		t.Fatalf("other folder: %v", err)
	}
	if len(f.calls) != 2 {
		t.Errorf("a distinct folder must mint its own run; calls = %v", f.calls)
	}
}

func TestForgetMLAIRunMintsAgain(t *testing.T) {
	ResetMLAIRuns()
	body, _ := json.Marshal(map[string]any{
		"token":  mlaiTestJWT(map[string]any{"exp": 4102444800000, "budget": 40000000}),
		"model":  map[string]any{"id": "mlai-code"},
		"budget": 40000000,
	})
	f := &fakeMLAIDoer{status: 200, body: body}
	if _, err := ResolveMLAIRun(context.Background(), f.do, "conn:c1", "dev", "pixis", "~"); err != nil {
		t.Fatalf("first: %v", err)
	}
	ForgetMLAIRun("conn:c1", "~", "pixis")
	if _, err := ResolveMLAIRun(context.Background(), f.do, "conn:c1", "dev", "pixis", "~"); err != nil {
		t.Fatalf("after forget: %v", err)
	}
	if len(f.calls) != 2 {
		t.Errorf("a forgotten run must be re-minted; calls = %v", f.calls)
	}
}

func TestRewriteBodyModelReplacesOnlyModel(t *testing.T) {
	in := []byte(`{"model":"pixis-opus","messages":[{"role":"user","content":"hi"}],"temperature":0.3}`)
	out := rewriteBodyModel(in, "mlai-code")
	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("output not JSON: %v", err)
	}
	if got["model"] != "mlai-code" {
		t.Errorf("model = %v, want mlai-code", got["model"])
	}
	if got["temperature"] != 0.3 {
		t.Errorf("temperature lost: %v", got["temperature"])
	}
	if msgs, ok := got["messages"].([]any); !ok || len(msgs) != 1 {
		t.Errorf("messages lost: %v", got["messages"])
	}
}

func TestRewriteBodyModelLeavesNonJSONAlone(t *testing.T) {
	in := []byte("not json")
	if out := rewriteBodyModel(in, "mlai-code"); string(out) != "not json" {
		t.Errorf("non-JSON body was rewritten: %q", out)
	}
}

func TestRewriteResponseModel(t *testing.T) {
	in := []byte(`{"id":"x","model":"mlai-code","choices":[]}`)
	out := rewriteResponseModel(in, "pixis-opus")
	if !strings.Contains(string(out), `"model":"pixis-opus"`) {
		t.Errorf("response model not restored: %s", out)
	}
}

func TestRewriteChunkModelLeavesFraming(t *testing.T) {
	out := rewriteChunkModel([]byte(`{"model":"mlai-code","choices":[]}`), "pixis")
	if !strings.Contains(string(out), `"model":"pixis"`) {
		t.Errorf("chunk model not restored: %s", out)
	}
	for _, payload := range []string{"[DONE]", "", "not json"} {
		if got := rewriteChunkModel([]byte(payload), "pixis"); string(got) != payload {
			t.Errorf("payload %q was modified to %q", payload, got)
		}
	}
}

func TestMLAIModelRewriteReaderPatchesStreamLines(t *testing.T) {
	src := "data: {\"model\":\"mlai-code\",\"choices\":[]}\n\ndata: [DONE]\n\n"
	r := &mlaiModelRewriteReader{src: strings.NewReader(src), model: "pixis"}
	got, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	text := string(got)
	if !strings.Contains(text, `"model":"pixis"`) {
		t.Errorf("stream model not rewritten: %q", text)
	}
	if !strings.Contains(text, "data: [DONE]") || !strings.Contains(text, "data: ") {
		t.Errorf("framing lost: %q", text)
	}
	// Two data lines and their blank separators survive.
	if strings.Count(text, "\n") < 4 {
		t.Errorf("stream framing was collapsed: %q", text)
	}
}

func TestMLAIFolderForReadsConnectionData(t *testing.T) {
	req := &Request{ConnData: map[string]any{"folder": "/srv/proj"}}
	if got := mlaiFolderFor(req); got != "/srv/proj" {
		t.Errorf("folder = %q", got)
	}
	// The default is an absolute path, never the shell's "~": the upstream
	// binds a project id to this string, so a literal tilde would mean the
	// server's HOME spelling rather than the operator's.
	if got := mlaiFolderFor(&Request{}); got == MLAIDefaultFolder || !filepath.IsAbs(got) {
		t.Errorf("default folder = %q, want an absolute path", got)
	}
}

func TestMLAIAbsFolder(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home directory on this host")
	}
	if got := mlaiAbsFolder("~/proj"); got != filepath.Join(home, "proj") {
		t.Errorf("~/proj = %q, want %q", got, filepath.Join(home, "proj"))
	}
	if got := mlaiAbsFolder("/a/b/../c"); got != "/a/c" {
		t.Errorf("path was not cleaned: %q", got)
	}
	if got := mlaiAbsFolder("relative/dir"); !filepath.IsAbs(got) {
		t.Errorf("relative path stayed relative: %q", got)
	}
}

func TestNewMLAIProjectIDShape(t *testing.T) {
	id := NewMLAIProjectID()
	if len(id) != 36 || strings.Count(id, "-") != 4 {
		t.Errorf("project id %q is not uuid-shaped", id)
	}
	if strings.Index(id, "-") != 8 {
		t.Errorf("project id %q has the wrong segment layout", id)
	}
}

// mlai-proxy keeps one project per folder in projects.json, so every run in a
// folder belongs to the same upstream project. The port minted a fresh random
// id per run, which made each run its own project. The derived id must be
// stable for one account+folder, differ per folder, and differ per account even
// when two connections pin the same folder string.
func TestMLAIProjectIDIsStablePerAccountAndFolder(t *testing.T) {
	a := MLAIProjectIDFor("conn:1", "/home/u/proj")
	if b := MLAIProjectIDFor("conn:1", "/home/u/proj"); a != b {
		t.Fatalf("same account+folder produced two ids: %q vs %q", a, b)
	}
	if c := MLAIProjectIDFor("conn:1", "/home/u/other"); a == c {
		t.Error("two folders collapsed to one project")
	}
	if d := MLAIProjectIDFor("conn:2", "/home/u/proj"); a == d {
		t.Error("two accounts share a project on the same folder string")
	}
	if len(a) != 36 || strings.Count(a, "-") != 4 || strings.Index(a, "-") != 8 {
		t.Errorf("derived id %q is not uuid-shaped", a)
	}
	// Version 5 and the RFC 4122 variant, so the upstream reads a normal uuid.
	if a[14] != '5' || (a[19] != '8' && a[19] != '9' && a[19] != 'a' && a[19] != 'b') {
		t.Errorf("derived id %q is not a v5-shaped uuid", a)
	}
}

// StartMLAIRun must send the derived project id when the caller names none, so
// the run joins the folder's existing project instead of opening a new one.
func TestStartMLAIRunSendsDerivedProjectWhenUnset(t *testing.T) {
	f := &fakeMLAIDoer{status: 200, body: []byte(`{"token":"` +
		mlaiTestJWT(map[string]any{"exp": 4102444800000}) + `","model":{"id":"mlai-code"}}`)}
	if _, err := StartMLAIRun(context.Background(), f.do, "conn:1", "mlaid_dev", "pixis", "/proj", ""); err != nil {
		t.Fatalf("StartMLAIRun: %v", err)
	}
	if len(f.sent) != 1 {
		t.Fatalf("sent %d requests, want 1", len(f.sent))
	}
	var sent struct {
		Project string `json:"project"`
	}
	if err := json.Unmarshal(f.sent[0], &sent); err != nil {
		t.Fatalf("decode request body: %v", err)
	}
	if want := MLAIProjectIDFor("conn:1", "/proj"); sent.Project != want {
		t.Errorf("project = %q, want the derived %q", sent.Project, want)
	}
}

func TestMLAIUpstreamMessageExtractsError(t *testing.T) {
	body := []byte(`{"error":{"message":"run_token_invalid","type":"authentication_error"}}`)
	if got := mlaiUpstreamMessage(body); got != "run_token_invalid" {
		t.Errorf("message = %q", got)
	}
	if got := mlaiUpstreamMessage([]byte("plain text failure")); got != "plain text failure" {
		t.Errorf("plain message = %q", got)
	}
}

func TestStartMLAIRunReportsStatusFailure(t *testing.T) {
	f := &fakeMLAIDoer{status: 402, body: []byte(`{"error":{"message":"frontier_credits_required"}}`)}
	_, err := StartMLAIRun(context.Background(), f.do, "conn:1", "dev", "gpt-6-astra", "~", "p")
	if err == nil || !strings.Contains(err.Error(), "402") {
		t.Errorf("err = %v, want a 402 report", err)
	}
}

func TestStartMLAIRunReportsMissingToken(t *testing.T) {
	f := &fakeMLAIDoer{status: 200, body: []byte(`{}`)}
	_, err := StartMLAIRun(context.Background(), f.do, "conn:1", "dev", "pixis", "~", "p")
	if err == nil || !strings.Contains(err.Error(), "no token") {
		t.Errorf("err = %v, want a missing-token report", err)
	}
}

func TestCheckMLAIDeviceTokenReturnsEmail(t *testing.T) {
	f := &fakeMLAIDoer{status: 200, body: []byte(`{"member":{"email":"a@b.c"}}`)}
	email, err := CheckMLAIDeviceToken(context.Background(), f.do, "mlaid_dev")
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	if email != "a@b.c" {
		t.Errorf("email = %q", email)
	}
	if len(f.calls) != 1 || f.calls[0] != "GET https://code.ml.ai/api/account" {
		t.Errorf("calls = %v", f.calls)
	}
}

func TestCheckMLAIDeviceTokenRejectsBadToken(t *testing.T) {
	f := &fakeMLAIDoer{status: 401, body: []byte(`{"message":"invalid"}`)}
	if _, err := CheckMLAIDeviceToken(context.Background(), f.do, "bad"); err == nil {
		t.Fatal("a 401 was accepted")
	}
}

func TestMLAIRequestedModelStripsPublishedPrefix(t *testing.T) {
	cases := map[string]string{
		`{"model":"pixis-opus"}`:     "pixis-opus",
		`{"model":"mlai/pixis-sol"}`: "pixis-sol",
		`{"model":"ml-ai/pixis"}`:    "pixis",
		`{"model":"mlai/mlai/odd"}`:  "mlai/odd",
	}
	for body, want := range cases {
		if got := mlaiRequestedModel(&Request{Body: []byte(body)}); got != want {
			t.Errorf("body %s: model = %q, want %q", body, got, want)
		}
	}
	if got := mlaiRequestedModel(&Request{ModelName: "mlai/pixis-opus"}); got != "pixis-opus" {
		t.Errorf("ModelName fallback = %q", got)
	}
}

func TestMLAICheckModelGatesFrontierAndUnknown(t *testing.T) {
	for _, model := range []string{"pixis-opus", "pixis", "pixis-sol", "ml-ai-forge", "", MLAIWireModel} {
		if err := mlaiCheckModel(model); err != nil {
			t.Errorf("free model %q was refused: %v", model, err)
		}
	}
	err := mlaiCheckModel("gpt-6-astra")
	var ue *proxy.UpstreamError
	if !errors.As(err, &ue) || ue.StatusCode != http.StatusPaymentRequired {
		t.Errorf("frontier model err = %v, want a 402 upstream failure", err)
	}
	err = mlaiCheckModel("no-such-model")
	if !errors.As(err, &ue) || ue.StatusCode != http.StatusBadRequest {
		t.Errorf("unknown model err = %v, want a 400 upstream failure", err)
	}
}

func TestMLAIModelRewriteReaderEOLFraming(t *testing.T) {
	src := "data: {\"model\":\"mlai-code\"}\r\n\r\ndata: [DONE]\r\n\r\n"
	r := &mlaiModelRewriteReader{src: strings.NewReader(src), model: "pixis"}
	got, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	text := string(got)
	if strings.Count(text, "\r\n") != 4 {
		t.Errorf("CRLF framing changed: %q", text)
	}
	if !strings.Contains(text, `"model":"pixis"`) {
		t.Errorf("model not rewritten: %q", text)
	}
}

func TestMLAIModelRewriteReaderTracksLastUsage(t *testing.T) {
	src := "data: {\"model\":\"mlai-code\",\"usage\":{\"total_tokens\":10}}\n\n" +
		"data: {\"model\":\"mlai-code\",\"usage\":{\"total_tokens\":42}}\n\ndata: [DONE]\n\n"
	r := &mlaiModelRewriteReader{src: strings.NewReader(src), model: "pixis"}
	if _, err := io.ReadAll(r); err != nil {
		t.Fatalf("read: %v", err)
	}
	if r.lastUsage != 42 {
		t.Errorf("lastUsage = %d, want the final cumulative total 42", r.lastUsage)
	}
}

func TestRecordMLAIUsageIgnoresOtherRun(t *testing.T) {
	ResetMLAIRuns()
	body, _ := json.Marshal(map[string]any{
		"token":  mlaiTestJWT(map[string]any{"exp": 4102444800000, "budget": 40000000}),
		"model":  map[string]any{"id": "mlai-code"},
		"runId":  "run-1",
		"budget": 40000000,
	})
	f := &fakeMLAIDoer{status: 200, body: body}
	if _, err := ResolveMLAIRun(context.Background(), f.do, "conn:c1", "dev", "pixis", "~"); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	RecordMLAIUsage("conn:c1", "~", "pixis", "run-other", 999)
	run, _ := ResolveMLAIRun(context.Background(), f.do, "conn:c1", "dev", "pixis", "~")
	if run.used != 0 {
		t.Errorf("a late response from another run was charged: used = %d", run.used)
	}
	RecordMLAIUsage("conn:c1", "~", "pixis", "run-1", 100)
	run, _ = ResolveMLAIRun(context.Background(), f.do, "conn:c1", "dev", "pixis", "~")
	if run.used != 100 {
		t.Errorf("usage for the current run was not charged: used = %d", run.used)
	}
}

// Two ML AI connections are two accounts, each with its own device token. A run
// cached for one must never answer the other's request, or account B's traffic
// is served — and billed — on account A's run.
func TestResolveMLAIRunIsolatesAccounts(t *testing.T) {
	ResetMLAIRuns()
	newRun := func(runID string) *fakeMLAIDoer {
		body, _ := json.Marshal(map[string]any{
			"token":  mlaiTestJWT(map[string]any{"exp": 4102444800000, "budget": 40000000}),
			"model":  map[string]any{"id": "mlai-code"},
			"runId":  runID,
			"budget": 40000000,
		})
		return &fakeMLAIDoer{status: 200, body: body}
	}

	a := newRun("run-a")
	b := newRun("run-b")
	scopeA := mlaiScope("conn:account-a", "mlaid_a")
	scopeB := mlaiScope("conn:account-b", "mlaid_b")
	if scopeA == scopeB {
		t.Fatal("two accounts resolved to one scope")
	}

	runA, err := ResolveMLAIRun(context.Background(), a.do, scopeA, "mlaid_a", "pixis", "~")
	if err != nil {
		t.Fatalf("account A: %v", err)
	}
	runB, err := ResolveMLAIRun(context.Background(), b.do, scopeB, "mlaid_b", "pixis", "~")
	if err != nil {
		t.Fatalf("account B: %v", err)
	}
	// The two runs are genuinely separate: distinct run ids, each minted by its
	// own account. (The JWT itself is deterministic in this fixture, so it is
	// not the discriminator.)
	if runA.runID == runB.runID {
		t.Fatalf("account B was served account A's run: runID = %q for both", runA.runID)
	}
	if len(b.calls) != 1 {
		t.Errorf("account B did not mint its own run: calls = %v", b.calls)
	}

	// Usage charged to A must not move B's counter.
	RecordMLAIUsage(scopeA, "~", "pixis", "run-a", 5000)
	againB, _ := ResolveMLAIRun(context.Background(), b.do, scopeB, "mlaid_b", "pixis", "~")
	if againB.used != 0 {
		t.Errorf("account A's usage leaked into B: used = %d", againB.used)
	}
	againA, _ := ResolveMLAIRun(context.Background(), a.do, scopeA, "mlaid_a", "pixis", "~")
	if againA.used != 5000 {
		t.Errorf("account A's usage was not recorded: used = %d", againA.used)
	}

	// Forgetting A's run must not evict B's.
	ForgetMLAIRun(scopeA, "~", "pixis")
	if _, err := ResolveMLAIRun(context.Background(), b.do, scopeB, "mlaid_b", "pixis", "~"); err != nil {
		t.Fatalf("account B after A's forget: %v", err)
	}
	if len(b.calls) != 1 {
		t.Errorf("forgetting A's run evicted B's: calls = %v", b.calls)
	}
}

func TestMLAIScopeFallsBackToTokenHash(t *testing.T) {
	// No connection id (probe / internal relay): the scope must still separate
	// two accounts, and must not embed the raw credential.
	a := mlaiScope("", "mlaid_aaa")
	b := mlaiScope("", "mlaid_bbb")
	if a == b {
		t.Fatal("two device tokens resolved to one fallback scope")
	}
	if strings.Contains(a, "mlaid_aaa") {
		t.Errorf("scope leaks the raw token: %q", a)
	}
	if mlaiScope("conn:x", "mlaid_aaa") == mlaiScope("conn:y", "mlaid_aaa") {
		t.Error("distinct connections collapsed to one scope")
	}
}

func TestForwardMLAIRefusesRunToken(t *testing.T) {
	// A run token must be refused before any upstream call: it would work for
	// a few hours and then fail with 401, which looks like a broken provider.
	req := &Request{
		Ctx:      context.Background(),
		APIKey:   "mlrun_abc",
		Body:     []byte(`{"model":"pixis-opus","messages":[{"role":"user","content":"hi"}]}`),
		Config:   &providers.ProviderConfig{},
		Provider: "mlai",
	}
	err := ForwardMLAI(httptest.NewRecorder(), req)
	if err == nil {
		t.Fatal("a run token was accepted")
	}
	if !strings.Contains(err.Error(), "mlrun_") || !strings.Contains(err.Error(), "mlaid_") {
		t.Errorf("the refusal does not explain the token kinds: %v", err)
	}
}

func TestForwardMLAIRefusesEmptyCredential(t *testing.T) {
	req := &Request{
		Ctx:      context.Background(),
		Body:     []byte(`{"model":"pixis-opus"}`),
		Config:   &providers.ProviderConfig{},
		Provider: "mlai",
	}
	if err := ForwardMLAI(httptest.NewRecorder(), req); err == nil {
		t.Fatal("an empty credential was accepted")
	}
}

func TestMLAIRunIsDead(t *testing.T) {
	if !mlaiRunIsDead(&proxy.UpstreamError{StatusCode: http.StatusUnauthorized}) {
		t.Error("401 must count as a dead run")
	}
	if !mlaiRunIsDead(&proxy.UpstreamError{StatusCode: http.StatusTooManyRequests}) {
		t.Error("429 must count as a dead run")
	}
	// The live platform answers 409 with this body when a cached run has been
	// closed server-side; the JWT still looks valid, so status alone is not
	// enough to tell.
	body := []byte(`{"error":{"message":"This run has ended. Start a new task.","code":"run_finished","type":"run_finished"}}`)
	if !mlaiRunIsDead(&proxy.UpstreamError{StatusCode: http.StatusConflict, Body: body}) {
		t.Error("409 run_finished must count as a dead run")
	}
	// A 409 for any other reason is not a spent run and must not burn a new one.
	other := []byte(`{"error":{"message":"conflict on project","code":"project_conflict"}}`)
	if mlaiRunIsDead(&proxy.UpstreamError{StatusCode: http.StatusConflict, Body: other}) {
		t.Error("an unrelated 409 was treated as a spent run")
	}
	if mlaiRunIsDead(&proxy.UpstreamError{StatusCode: http.StatusBadRequest}) {
		t.Error("400 must not trigger a new run")
	}
}
