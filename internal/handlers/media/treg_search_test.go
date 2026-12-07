package media

import (
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlers/chat"
	"9router/proxy/internal/providers"
)

// The treg lane's two jobs are (a) speaking treg's REST contract correctly —
// X-Treg-Token, GET for search, POST for fetch — and (b) rotating across the
// per-team-token connections the dashboard stores. Both regress silently: a
// wrong header answers 401 and a loop that only ever uses connection one makes
// "multi-account" a claim nobody checks.

func TestTregSearch_HitsTregContract(t *testing.T) {
	database, cleanup := setupMultimodalTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)

	var gotToken, gotQuery, gotDomainType, gotMethod string
	var calls int64
	mockUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(&calls, 1)
		gotMethod = r.Method
		gotToken = r.Header.Get("X-Treg-Token")
		gotQuery = r.URL.Query().Get("query")
		gotDomainType = r.URL.Query().Get("domain_type")
		if r.URL.Path != "/call/tinyfish.web.search" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.MarshalWrite(w, map[string]any{
			"query": "golang release",
			"results": []map[string]any{
				{
					"position":  1,
					"title":     "Go 1.26",
					"url":       "https://go.dev/blog/go1.26",
					"snippet":   "Go 1.26 is released",
					"site_name": "go.dev",
					"date":      "2026-08-25T12:00:00Z",
				},
			},
		})
	}))
	defer mockUpstream.Close()

	connData, _ := json.Marshal(map[string]any{
		"apiKey":                 "eyJtest-treg-token",
		"baseUrl":                mockUpstream.URL,
		"allowPrivateNetworking": true,
	})
	if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		('conn-treg-1', 'treg', 'apikey', 'treg team', 1, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`, string(connData)); err != nil {
		t.Fatalf("seed connection: %v", err)
	}

	chatH := chat.NewChatHandler(repo, nil)
	mediaH := NewMediaHandler(repo, nil, chatH)
	body := `{"query":"golang release","max_results":5}`
	req := httptest.NewRequest(http.MethodPost, "/v1/search", strings.NewReader(body))
	rec := httptest.NewRecorder()
	modelInfo := &chat.ModelInfo{Provider: "treg", Model: "treg"}

	if err := mediaH.handleTregSearch(rec, req, []byte(body), modelInfo); err != nil {
		t.Fatalf("handleTregSearch returned error: %v", err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if gotMethod != http.MethodGet {
		t.Errorf("treg search must be GET, got %s", gotMethod)
	}
	if gotToken != "eyJtest-treg-token" {
		t.Errorf("X-Treg-Token = %q, want the stored token; Bearer would be relayed upstream", gotToken)
	}
	if gotQuery != "golang release" {
		t.Errorf("query = %q", gotQuery)
	}
	if gotDomainType != "web" {
		t.Errorf("domain_type = %q, want web", gotDomainType)
	}

	var res map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if res["provider"] != "treg" {
		t.Errorf("expected provider treg, got %v", res["provider"])
	}
	results, ok := res["results"].([]any)
	if !ok || len(results) != 1 {
		t.Fatalf("expected 1 result, got %v", results)
	}
	first := results[0].(map[string]any)
	if first["title"] != "Go 1.26" {
		t.Errorf("title = %v", first["title"])
	}
	if first["url"] != "https://go.dev/blog/go1.26" {
		t.Errorf("url = %v", first["url"])
	}
	if first["display_url"] != "go.dev/blog/go1.26" {
		t.Errorf("display_url = %v", first["display_url"])
	}
	if first["snippet"] != "Go 1.26 is released" {
		t.Errorf("snippet = %v", first["snippet"])
	}
	if first["published_at"] != "2026-08-25T12:00:00Z" {
		t.Errorf("published_at = %v", first["published_at"])
	}
}

func TestTregSearch_RotatesToSecondAccount(t *testing.T) {
	database, cleanup := setupMultimodalTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)

	var firstCalls, secondCalls int64
	// The first connection's token is refused (401 = retryable), so the lane
	// must lock it and answer from the second account.
	mockUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("X-Treg-Token") == "dead-token" {
			atomic.AddInt64(&firstCalls, 1)
			w.WriteHeader(http.StatusUnauthorized)
			json.MarshalWrite(w, map[string]any{"detail": "token invalid or expired"})
			return
		}
		atomic.AddInt64(&secondCalls, 1)
		json.MarshalWrite(w, map[string]any{
			"query":   "golang release",
			"results": []map[string]any{{"position": 1, "title": "from second", "url": "https://example.com/a"}},
		})
	}))
	defer mockUpstream.Close()

	seed := func(id, token string, priority int) {
		connData, _ := json.Marshal(map[string]any{"apiKey": token, "baseUrl": mockUpstream.URL, "allowPrivateNetworking": true})
		if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
			(?, 'treg', 'apikey', ?, ?, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`, id, id, priority, string(connData)); err != nil {
			t.Fatalf("seed connection %s: %v", id, err)
		}
	}
	seed("conn-treg-dead", "dead-token", 1)
	seed("conn-treg-live", "live-token", 2)

	chatH := chat.NewChatHandler(repo, nil)
	mediaH := NewMediaHandler(repo, nil, chatH)
	body := `{"query":"golang release"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/search", strings.NewReader(body))
	rec := httptest.NewRecorder()
	modelInfo := &chat.ModelInfo{Provider: "treg", Model: "treg"}

	if err := mediaH.handleTregSearch(rec, req, []byte(body), modelInfo); err != nil {
		t.Fatalf("expected the second account to answer, got error: %v", err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 from the second account, got %d: %s", rec.Code, rec.Body.String())
	}
	if atomic.LoadInt64(&firstCalls) != 1 || atomic.LoadInt64(&secondCalls) != 1 {
		t.Errorf("expected one attempt per account, got first=%d second=%d", firstCalls, secondCalls)
	}
}

func TestTregFetch_NormalisesTinyfishPage(t *testing.T) {
	database, cleanup := setupMultimodalTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)

	var gotMethod, gotFormat, gotToken string
	var gotURLs []string
	mockUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotToken = r.Header.Get("X-Treg-Token")
		var payload struct {
			URLs   []string `json:"urls"`
			Format string   `json:"format"`
		}
		_ = json.UnmarshalRead(r.Body, &payload)
		gotURLs = payload.URLs
		gotFormat = payload.Format
		w.Header().Set("Content-Type", "application/json")
		json.MarshalWrite(w, map[string]any{
			"results": []map[string]any{
				{
					"url":            "https://example.com",
					"final_url":      "https://example.com/",
					"title":          "Example Domain",
					"text":           "# Example",
					"language":       "en",
					"links":          []string{"https://iana.org/domains/example"},
					"latency_ms":     42.0,
					"published_date": "2026-01-02",
				},
			},
		})
	}))
	defer mockUpstream.Close()

	connData, _ := json.Marshal(map[string]any{"apiKey": "eyJtoken", "baseUrl": mockUpstream.URL, "allowPrivateNetworking": true})
	if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		('conn-treg-fetch', 'treg', 'apikey', 'treg team', 1, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`, string(connData)); err != nil {
		t.Fatalf("seed connection: %v", err)
	}

	chatH := chat.NewChatHandler(repo, nil)
	mediaH := NewMediaHandler(repo, nil, chatH)
	body := `{"url":"https://example.com","format":"markdown"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/web/fetch", strings.NewReader(body))
	rec := httptest.NewRecorder()
	modelInfo := &chat.ModelInfo{Provider: "treg", Model: "treg"}

	if err := mediaH.handleTregFetch(rec, req, []byte(body), modelInfo); err != nil {
		t.Fatalf("handleTregFetch returned error: %v", err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if gotMethod != http.MethodPost {
		t.Errorf("treg fetch must be POST, got %s", gotMethod)
	}
	if gotToken != "eyJtoken" {
		t.Errorf("X-Treg-Token = %q", gotToken)
	}
	if len(gotURLs) != 1 || gotURLs[0] != "https://example.com" {
		t.Errorf("urls = %v", gotURLs)
	}
	if gotFormat != "markdown" {
		t.Errorf("format = %q", gotFormat)
	}

	var res map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if res["provider"] != "treg" {
		t.Errorf("provider = %v", res["provider"])
	}
	if res["url"] != "https://example.com/" {
		t.Errorf("url = %v, want the final_url", res["url"])
	}
	if res["title"] != "Example Domain" {
		t.Errorf("title = %v", res["title"])
	}
	content, ok := res["content"].(map[string]any)
	if !ok {
		t.Fatalf("content missing: %v", res["content"])
	}
	if content["format"] != "markdown" || content["text"] != "# Example" {
		t.Errorf("content = %v", content)
	}
}

func TestTregToken_NormalisesBearerPrefix(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "bare token", in: "eyJabc", want: "eyJabc"},
		{name: "bearer prefix", in: "Bearer eyJabc", want: "eyJabc"},
		{name: "lowercase bearer", in: "bearer  eyJabc ", want: "eyJabc"},
		{name: "empty", in: "   ", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tregToken(tt.in); got != tt.want {
				t.Errorf("tregToken(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestTregEndpointURL_AppendsCallPathOnce(t *testing.T) {
	tests := []struct {
		name string
		base string
		want string
	}{
		{name: "bare host", base: "https://treg.to", want: "https://treg.to/call/tinyfish.web.search"},
		{name: "trailing slash", base: "https://treg.to/", want: "https://treg.to/call/tinyfish.web.search"},
		{name: "call root", base: "https://treg.to/call", want: "https://treg.to/call/tinyfish.web.search"},
		{name: "full endpoint", base: "https://treg.to/call/tinyfish.web.search", want: "https://treg.to/call/tinyfish.web.search"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			connData := &chat.ConnectionData{BaseURL: tt.base}
			got, err := tregSearchURL(connData)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tt.want {
				t.Errorf("tregSearchURL(%q) = %q, want %q", tt.base, got, tt.want)
			}
		})
	}
}

func TestTregEndpointURL_RefusesPrivateOverride(t *testing.T) {
	connData := &chat.ConnectionData{BaseURL: "http://127.0.0.1:9000"}
	if _, err := tregSearchURL(connData); err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("expected a private-host refusal, got %v", err)
	}
	// The connection's own opt-in is what lets a self-hosted treg on loopback
	// through — not the global dialer switch.
	connData.AllowPrivateNetworking = true
	got, err := tregSearchURL(connData)
	if err != nil {
		t.Fatalf("per-connection opt-in should be honoured, got %v", err)
	}
	if got != "http://127.0.0.1:9000/call/tinyfish.web.search" {
		t.Errorf("url = %q", got)
	}
}

// TestTregFetch_JSONFormatIsString is the regression guard for the decode
// failure: tinyfish.web.fetch answers `text` as a document tree when
// format=json, and the gateway contract types content.text as a string.
func TestTregFetch_JSONFormatIsString(t *testing.T) {
	database, cleanup := setupMultimodalTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)

	mockUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.MarshalWrite(w, map[string]any{
			"results": []any{map[string]any{
				"url":       "https://example.com",
				"final_url": "https://example.com/",
				"title":     "Example Domain",
				"format":    "json",
				"text": map[string]any{"type": "document", "children": []any{
					map[string]any{"type": "paragraph", "text": "hi"},
				}},
			}},
			"errors": []any{},
		})
	}))
	defer mockUpstream.Close()

	connData, _ := json.Marshal(map[string]any{"apiKey": "eyJtoken", "baseUrl": mockUpstream.URL, "allowPrivateNetworking": true})
	if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		('conn-treg-json', 'treg', 'apikey', 'treg team', 1, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`, string(connData)); err != nil {
		t.Fatalf("seed connection: %v", err)
	}

	chatH := chat.NewChatHandler(repo, nil)
	mediaH := NewMediaHandler(repo, nil, chatH)
	body := `{"url":"https://example.com","format":"json"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/web/fetch", strings.NewReader(body))
	rec := httptest.NewRecorder()

	if err := mediaH.handleTregFetch(rec, req, []byte(body), &chat.ModelInfo{Provider: "treg", Model: "treg"}); err != nil {
		t.Fatalf("format=json must not fail to decode: %v", err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var res map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	content, ok := res["content"].(map[string]any)
	if !ok {
		t.Fatalf("content missing: %v", res["content"])
	}
	if _, ok := content["text"].(string); !ok {
		t.Fatalf("content.text must stay a string in the gateway contract, got %T", content["text"])
	}
	if content["format"] != "json" {
		t.Errorf("content.format = %v, want json", content["format"])
	}
}

// TestTregScrapeReachesFetchLane pins the dispatch fix: /v1/scrape is the
// legacy spelling of /v1/web/fetch, and a scrape request for the treg provider
// must hit the treg lane rather than the generic forwarder (which dialled
// https://treg.to/v1/scrape — a 404 on every call).
func TestTregScrapeReachesFetchLane(t *testing.T) {
	database, cleanup := setupMultimodalTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)

	var gotPath string
	mockUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		json.MarshalWrite(w, map[string]any{
			"results": []any{map[string]any{"url": "https://example.com", "title": "ok", "text": "hi"}},
			"errors":  []any{},
		})
	}))
	defer mockUpstream.Close()

	connData, _ := json.Marshal(map[string]any{"apiKey": "eyJtoken", "baseUrl": mockUpstream.URL, "allowPrivateNetworking": true})
	if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		('conn-treg-scrape', 'treg', 'apikey', 'treg team', 1, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`, string(connData)); err != nil {
		t.Fatalf("seed connection: %v", err)
	}

	chatH := chat.NewChatHandler(repo, nil)
	mediaH := NewMediaHandler(repo, nil, chatH)
	body := `{"model":"treg/fetch","url":"https://example.com"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/scrape", strings.NewReader(body))
	rec := httptest.NewRecorder()
	mediaH.HandleScrape(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 from the treg lane, got %d: %s", rec.Code, rec.Body.String())
	}
	if gotPath != "/call/tinyfish.web.fetch" {
		t.Fatalf("scrape dialled %q; it must reach the treg fetch lane", gotPath)
	}
}

// TestTregSearch_SpentBalanceParksAccountAccountWide pins the fix for a broke
// account staying "connected": a 402 spent-balance refusal must record the
// lastError, set the per-model lock AND the account-wide quota cooldown, so the
// dashboard can read quota_exhausted and the next request skips the account
// instead of re-dialling it every two minutes.
func TestTregSearch_SpentBalanceParksAccountAccountWide(t *testing.T) {
	database, cleanup := setupMultimodalTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)

	mockUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusPaymentRequired)
		json.MarshalWrite(w, map[string]any{"detail": map[string]any{
			"error":         "insufficient_balance",
			"balance_micro": 0,
			"topup_url":     "https://treg.to/billing",
		}})
	}))
	defer mockUpstream.Close()

	connData, _ := json.Marshal(map[string]any{"apiKey": "eyJbroke", "baseUrl": mockUpstream.URL, "allowPrivateNetworking": true})
	if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
		('conn-treg-broke', 'treg', 'apikey', 'broke team', 1, 1, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`, string(connData)); err != nil {
		t.Fatalf("seed connection: %v", err)
	}

	chatH := chat.NewChatHandler(repo, nil)
	mediaH := NewMediaHandler(repo, nil, chatH)
	body := `{"query":"anything"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/search", strings.NewReader(body))
	rec := httptest.NewRecorder()

	err := mediaH.handleTregSearch(rec, req, []byte(body), &chat.ModelInfo{Provider: "treg", Model: "treg"})
	if err == nil {
		t.Fatalf("a spent balance must surface as an error, got %d: %s", rec.Code, rec.Body.String())
	}

	conns, readErr := repo.GetProviderConnections("treg", true)
	if readErr != nil || len(conns) != 1 {
		t.Fatalf("read connections: %v (%d rows)", readErr, len(conns))
	}
	c := conns[0]
	if !strings.Contains(c.Data, "insufficient_balance") {
		t.Errorf("the refusal was not recorded on the connection, so the dashboard cannot show it: %s", c.Data)
	}
	if !providers.LooksLikeQuotaExhausted(c.Data) {
		t.Errorf("the stored error must read as quota_exhausted, got %s", c.Data)
	}
	if until, locked := db.ConnectionCooldownUntil(c.Data); !locked || until.Before(time.Now()) {
		t.Errorf("a spent balance must set the account-wide cooldown, got until=%v locked=%v", until, locked)
	}
}

// A client that follows /v1/models/web sends "treg/search" / "treg/fetch".
// A client that pastes the provider card's own snippet sends the bare "treg".
// Both must reach the lane; a bare provider that resolved to provider=treg with
// no model is what the dashboard generates, and it was answered as if the
// provider had no lane at all.
func TestTregLaneAcceptsBareAndSeatedModelIDs(t *testing.T) {
	cases := []struct {
		name  string
		model string
	}{
		{"published search seat", "treg/search"},
		{"published fetch seat", "treg/fetch"},
		{"bare provider", "treg"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			database, cleanup := setupMultimodalTestDB(t)
			defer cleanup()
			repo := db.NewRepo(database)
			var called bool
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				called = true
				w.Header().Set("Content-Type", "application/json")
				json.MarshalWrite(w, map[string]any{"query": "q", "results": []any{}})
			}))
			defer upstream.Close()
			connData, _ := json.Marshal(map[string]any{"apiKey": "eyJx", "baseUrl": upstream.URL, "allowPrivateNetworking": true})
			if _, err := database.Exec(`INSERT INTO providerConnections (id, provider, authType, name, priority, isActive, data, createdAt, updatedAt) VALUES
				('c-bare', 'treg', 'apikey', 't', 1, 1, ?, '2026-01-01','2026-01-01')`, string(connData)); err != nil {
				t.Fatal(err)
			}
			mh := NewMediaHandler(repo, nil, chat.NewChatHandler(repo, nil))

			body := `{"query":"q"}`
			req := httptest.NewRequest(http.MethodPost, "/v1/search", strings.NewReader(body))
			rec := httptest.NewRecorder()
			err := mh.handleTregSearch(rec, req, []byte(body), &chat.ModelInfo{Provider: "treg", Model: c.model})
			if err != nil {
				t.Fatalf("lane refused model %q: %v", c.model, err)
			}
			if !called {
				t.Fatalf("model %q never reached the treg upstream", c.model)
			}
		})
	}
}
