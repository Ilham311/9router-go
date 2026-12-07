package dashboard

import (
	"context"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// The treg device-code sign-in is the one place this gateway mints a credential
// on the operator's behalf, so the contract that matters is: the token is
// written server-side and is never part of a response the browser can read.

// stubTregRegistry replaces the registry transport for one test. Each route
// answers from the funcs below; every request is recorded.
type stubTregRegistry struct {
	mu       sync.Mutex
	startFn  func() (int, string)
	pollFn   func(loginID string) (int, string)
	requests []string
}

func (s *stubTregRegistry) do(ctx context.Context, method, rawURL string, headers map[string]string, body []byte) (int, http.Header, []byte, error) {
	s.mu.Lock()
	s.requests = append(s.requests, method+" "+rawURL)
	s.mu.Unlock()
	u, _ := url.Parse(rawURL)
	status, answer := 0, ""
	switch {
	case strings.HasSuffix(u.Path, "/auth/cli/start"):
		if s.startFn != nil {
			status, answer = s.startFn()
		}
	case strings.HasSuffix(u.Path, "/auth/cli/poll"):
		if s.pollFn != nil {
			status, answer = s.pollFn(u.Query().Get("login_id"))
		}
	default:
		status, answer = http.StatusNotFound, `{"detail":"not found"}`
	}
	return status, http.Header{"Content-Type": {"application/json"}}, []byte(answer), nil
}

func installTregStub(t *testing.T, stub *stubTregRegistry) {
	t.Helper()
	original := tregRegistryDo
	tregRegistryDo = stub.do
	t.Cleanup(func() { tregRegistryDo = original })
}

func newTregTestHandler(t *testing.T) (*DashboardHandler, func()) {
	t.Helper()
	repo, cleanup := setupProbeTestDB(t)
	h := &DashboardHandler{Repo: repo}
	h.tregLoginState = &tregLoginStore{flows: map[string]*tregLogin{}}
	return h, cleanup
}

func TestTregLoginStartReturnsCodeNotToken(t *testing.T) {
	stub := &stubTregRegistry{startFn: func() (int, string) {
		return http.StatusOK, `{"login_id":"lid-123","code":"ABCD"}`
	}}
	installTregStub(t, stub)
	h, cleanup := newTregTestHandler(t)
	defer cleanup()

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/providers/treg/login/start",
		strings.NewReader(`{"name":"work"}`))
	h.HandleTregLoginStart(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var res map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if res["code"] != "ABCD" || res["login_id"] != "lid-123" {
		t.Fatalf("start answer = %v", res)
	}
	if _, leaked := res["token"]; leaked {
		t.Fatalf("start answer leaked a token: %v", res)
	}
	loginURL, _ := res["login_url"].(string)
	if !strings.HasSuffix(loginURL, "/login?cli=lid-123") {
		t.Fatalf("login_url = %q, want the treg sign-in page carrying the login id", loginURL)
	}
}

func TestTregLoginPollPendingThenStoresConnection(t *testing.T) {
	var polls int
	stub := &stubTregRegistry{
		startFn: func() (int, string) { return http.StatusOK, `{"login_id":"lid-1","code":"WXYZ"}` },
		pollFn: func(string) (int, string) {
			polls++
			if polls == 1 {
				return http.StatusOK, `{"status":"pending"}`
			}
			return http.StatusOK, `{"token":"eyJminted-team-token","email":"a@b.co","active_org":"acme"}`
		},
	}
	installTregStub(t, stub)
	h, cleanup := newTregTestHandler(t)
	defer cleanup()

	rec := httptest.NewRecorder()
	h.HandleTregLoginStart(rec, httptest.NewRequest(http.MethodPost,
		"/api/providers/treg/login/start", strings.NewReader(`{"name":"work"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("start: %d %s", rec.Code, rec.Body.String())
	}

	// First poll: still pending, and nothing is stored yet.
	rec = httptest.NewRecorder()
	h.HandleTregLoginPoll(rec, httptest.NewRequest(http.MethodGet,
		"/api/providers/treg/login/poll?login_id=lid-1", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"pending"`) {
		t.Fatalf("first poll should be pending, got %d %s", rec.Code, rec.Body.String())
	}
	if conns, _ := h.Repo.GetProviderConnections("treg", true); len(conns) != 0 {
		t.Fatalf("a pending login must not store a connection, stored %d", len(conns))
	}

	// Second poll: complete, and the token is stored server-side.
	rec = httptest.NewRecorder()
	h.HandleTregLoginPoll(rec, httptest.NewRequest(http.MethodGet,
		"/api/providers/treg/login/poll?login_id=lid-1", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("second poll: %d %s", rec.Code, rec.Body.String())
	}
	var res map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if res["status"] != "complete" || res["email"] != "a@b.co" || res["team"] != "acme" {
		t.Fatalf("complete answer = %v", res)
	}
	if _, leaked := res["token"]; leaked {
		t.Fatalf("poll answer leaked the token: %v", res)
	}
	conns, err := h.Repo.GetProviderConnections("treg", true)
	if err != nil {
		t.Fatalf("read connections: %v", err)
	}
	if len(conns) != 1 {
		t.Fatalf("expected one stored treg connection, got %d", len(conns))
	}
	if !strings.Contains(conns[0].Data, "eyJminted-team-token") {
		t.Fatalf("stored connection does not carry the minted token")
	}
	if res["connection_id"] != conns[0].ID {
		t.Fatalf("reported connection_id %v != stored %s", res["connection_id"], conns[0].ID)
	}
}

func TestTregLoginPollIsIdempotent(t *testing.T) {
	stub := &stubTregRegistry{
		startFn: func() (int, string) { return http.StatusOK, `{"login_id":"lid-2","code":"AAAA"}` },
		pollFn: func(string) (int, string) {
			return http.StatusOK, `{"token":"eyJtok","email":"x@y.co","active_org":"team"}`
		},
	}
	installTregStub(t, stub)
	h, cleanup := newTregTestHandler(t)
	defer cleanup()

	h.HandleTregLoginStart(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost,
		"/api/providers/treg/login/start", strings.NewReader(`{}`)))

	first := httptest.NewRecorder()
	h.HandleTregLoginPoll(first, httptest.NewRequest(http.MethodGet,
		"/api/providers/treg/login/poll?login_id=lid-2", nil))
	second := httptest.NewRecorder()
	h.HandleTregLoginPoll(second, httptest.NewRequest(http.MethodGet,
		"/api/providers/treg/login/poll?login_id=lid-2", nil))

	var a, b map[string]any
	_ = json.Unmarshal(first.Body.Bytes(), &a)
	_ = json.Unmarshal(second.Body.Bytes(), &b)
	if a["status"] != "complete" || b["status"] != "complete" {
		t.Fatalf("both polls should report complete, got %v / %v", a["status"], b["status"])
	}
	if a["connection_id"] != b["connection_id"] {
		t.Fatalf("repeat poll minted a second connection: %v vs %v", a["connection_id"], b["connection_id"])
	}
	if conns, _ := h.Repo.GetProviderConnections("treg", true); len(conns) != 1 {
		t.Fatalf("expected exactly one connection after a repeat poll, got %d", len(conns))
	}
}

func TestTregLoginPollRejectsUnknownAndExpired(t *testing.T) {
	installTregStub(t, &stubTregRegistry{startFn: func() (int, string) { return http.StatusOK, `{"login_id":"x","code":"Q"}` }})
	h, cleanup := newTregTestHandler(t)
	defer cleanup()

	rec := httptest.NewRecorder()
	h.HandleTregLoginPoll(rec, httptest.NewRequest(http.MethodGet,
		"/api/providers/treg/login/poll?login_id=never-started", nil))
	if rec.Code != http.StatusGone {
		t.Fatalf("unknown login should be 410, got %d", rec.Code)
	}

	// An expired flow is treated as unknown, not redeemable.
	h.tregLoginState.flows["old"] = &tregLogin{loginID: "old", createdAt: time.Now().Add(-2 * tregLoginTTL)}
	rec = httptest.NewRecorder()
	h.HandleTregLoginPoll(rec, httptest.NewRequest(http.MethodGet,
		"/api/providers/treg/login/poll?login_id=old", nil))
	if rec.Code != http.StatusGone {
		t.Fatalf("expired login should be 410, got %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	h.HandleTregLoginPoll(rec, httptest.NewRequest(http.MethodGet,
		"/api/providers/treg/login/poll", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing login_id should be 400, got %d", rec.Code)
	}
}

func TestTregLoginPollSurfacesRegistryRefusal(t *testing.T) {
	stub := &stubTregRegistry{
		startFn: func() (int, string) { return http.StatusOK, `{"login_id":"lid-3","code":"B"}` },
		pollFn: func(string) (int, string) {
			return http.StatusUnauthorized, `{"detail":"invalid login"}`
		},
	}
	installTregStub(t, stub)
	h, cleanup := newTregTestHandler(t)
	defer cleanup()

	h.HandleTregLoginStart(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost,
		"/api/providers/treg/login/start", strings.NewReader(`{}`)))
	rec := httptest.NewRecorder()
	h.HandleTregLoginPoll(rec, httptest.NewRequest(http.MethodGet,
		"/api/providers/treg/login/poll?login_id=lid-3", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("a registry refusal is a 200 with status:error, got %d", rec.Code)
	}
	var res map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &res)
	if res["status"] != "error" {
		t.Fatalf("expected status:error, got %v", res)
	}
	if msg, _ := res["message"].(string); !strings.Contains(msg, "invalid login") {
		t.Fatalf("error should carry the registry's reason, got %q", msg)
	}
	if conns, _ := h.Repo.GetProviderConnections("treg", true); len(conns) != 0 {
		t.Fatalf("a failed login must not store a connection")
	}
}

func TestTregLoginStartReportsUnreachableRegistry(t *testing.T) {
	installTregStub(t, &stubTregRegistry{
		startFn: func() (int, string) { return http.StatusBadGateway, `{"detail":"down"}` },
	})
	h, cleanup := newTregTestHandler(t)
	defer cleanup()

	rec := httptest.NewRecorder()
	h.HandleTregLoginStart(rec, httptest.NewRequest(http.MethodPost,
		"/api/providers/treg/login/start", strings.NewReader(`{}`)))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("a registry failure should surface, got %d: %s", rec.Code, rec.Body.String())
	}
}
