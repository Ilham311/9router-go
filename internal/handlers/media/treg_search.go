package media

import (
	json "encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"9router/proxy/internal/constants"
	"9router/proxy/internal/db"
	"9router/proxy/internal/handlers/chat"
	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
	"9router/proxy/internal/models"
	"9router/proxy/internal/providers"
)

// treg is not a vendor: it is a catalog proxy. One team token reaches thousands
// of provider endpoints at https://treg.to/call/<endpoint-id>, and treg injects
// the real provider credential server-side. The gateway exposes its web lanes
// as an ordinary provider entry (ServiceKinds webSearch/webFetch), and the
// dashboard's "add connection" flow works unchanged: one connection per team
// token, rotated by the same account loop every other search provider uses.
//
// Repo web-access rule (CLAUDE.md, docs/TREG.md): only the free TinyFish routes
// are wired — tinyfish.web.search and tinyfish.web.fetch. The paid catalog
// endpoints stay out of a gateway's /v1/search contract, and the routed
// treg.web.* tools (which fall back across paid providers) are never called.
const (
	tregDefaultBase      = "https://treg.to"
	tregSearchEndpointID = "tinyfish.web.search"
	tregFetchEndpointID  = "tinyfish.web.fetch"
)

// tregSearchURL resolves the search URL for one connection. A connection may
// override the host (a self-hosted treg, or a test server) through data.baseUrl
// or providerSpecificData.baseUrl, the same fields every other search provider
// honours; whatever the shape, the endpoint id is appended once.
func tregSearchURL(connData *chat.ConnectionData) (string, error) {
	return tregEndpointURL(connData, tregSearchEndpointID)
}

func tregFetchURL(connData *chat.ConnectionData) (string, error) {
	return tregEndpointURL(connData, tregFetchEndpointID)
}

// tregEndpointURL joins this connection's base with the catalog endpoint id.
//
// The base comes from the connection itself (data.baseUrl, the raw override the
// dashboard writes), then providerSpecificData.baseUrl, then the registry —
// never from GetProviderConfig, which completes a bare host into a
// chat-completions route this lane must not inherit.
//
// A per-connection base is client-controlled, so it is the same SSRF primitive
// every other search lane guards: a private or loopback host is refused unless
// the operator enabled private networking.
func tregEndpointURL(connData *chat.ConnectionData, endpointID string) (string, error) {
	base := ""
	psd := map[string]any(nil)
	if connData != nil {
		base = strings.TrimSpace(connData.BaseURL)
		psd = connData.ProviderSpecificData
	}
	if base == "" {
		base = psdStr(psd, "baseUrl", "baseURL")
	}
	if base == "" {
		if cfg, ok := providers.KnownProviders["treg"]; ok {
			base = cfg.BaseURL
		}
	}
	base = strings.TrimSpace(base)
	if base == "" {
		base = tregDefaultBase
	}
	base = strings.TrimRight(base, "/")
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return "", fmt.Errorf("invalid treg base URL: %q", base)
	}
	// A per-connection base is client-controlled, so it is checked before the
	// dial (matching resolveSearchURL). The one opt-in is the connection's own
	// "allow private networking" toggle — an explicit, per-connection operator
	// decision, not the global dialer switch, which defaults to permissive and
	// would make this check meaningless.
	allowPrivate := connData != nil && connData.AllowPrivateNetworking
	if !allowPrivate && handlerutil.AssertPublicURL(base) != nil {
		return "", fmt.Errorf("treg base URL is not allowed: %q", base)
	}
	if strings.HasSuffix(base, endpointID) {
		return base, nil
	}
	if strings.HasSuffix(base, "/call") {
		return base + "/" + endpointID, nil
	}
	return base + "/call/" + endpointID, nil
}

// tregAuthHeader is the registry's credential location for this provider,
// falling back to the contract's own values if the entry is ever parked.
func tregAuthHeader() (header, scheme string) {
	if cfg, ok := providers.KnownProviders["treg"]; ok && cfg.AuthHeader != "" {
		return cfg.AuthHeader, cfg.AuthScheme
	}
	return "X-Treg-Token", "raw"
}

// tregParkConnection records why a treg account was parked and, for a spent
// balance, sets the ACCOUNT-wide quota cooldown as well as the per-model lock.
//
// Two separate gaps made a broke account look healthy:
//   - only LockConnectionModel was written, so the dashboard had no lastError
//     to read and fell back to the (still green) testStatus; and
//   - the lock was model-scoped, so /v1/search and /v1/web/fetch each parked
//     only their own lane's model while the account stayed selectable.
//
// A spent balance is account-wide by nature: top-up fixes it, a different model
// does not. So the same message the error classifier used to reach
// QuotaExhaustedCooldownMs is what the status derivation reads back
// (LooksLikeQuotaExhausted), and it is written on every failure — quota or not —
// so the dashboard can tell "wait a bit" from "top up".
func tregParkConnection(repo *db.Repo, r *http.Request, connID, model string, classification providers.ErrorClassification, status int, errText string) {
	cooldownSec := max(classification.CooldownMs/1000, 1)
	_ = repo.LockConnectionModel(r.Context(), connID, model, cooldownSec, classification.NewBackoffLevel)
	// Recording the error is what makes it visible: without it the dashboard
	// keeps rendering the previous (healthy) testStatus next to a parked row.
	_ = repo.RecordConnectionScopedError(r.Context(), connID, model, "treg-web", status, errText, classification.NewBackoffLevel)
	if providers.LooksLikeQuotaExhausted(errText) {
		until := time.Now().UTC().Add(time.Duration(cooldownSec) * time.Second)
		_ = repo.LockConnectionRateLimit(r.Context(), connID, until, classification.NewBackoffLevel, status, errText)
	}
}

// tregToken normalises a pasted credential. The token treg itself hands out is
// bare (`eyJ…`), but an operator may paste it as an Authorization value; treg
// rejects a Bearer header on REST and forwards it upstream, so the prefix is
// stripped here rather than becoming a mystery 401.
func tregToken(apiKey string) string {
	token := strings.TrimSpace(apiKey)
	if len(token) > 7 && strings.EqualFold(token[:7], "bearer ") {
		token = strings.TrimSpace(token[7:])
	}
	return token
}

// handleTregSearch serves /v1/search on the treg provider: rotate through every
// active connection (one team token each), locking one that fails a retryable
// error and trying the next, exactly like the other search lanes.
func (h *MediaHandler) handleTregSearch(w http.ResponseWriter, r *http.Request, body []byte, modelInfo *chat.ModelInfo) error {
	var reqBody struct {
		Query      string `json:"query"`
		Prompt     string `json:"prompt"`
		MaxResults int    `json:"max_results"`
		Country    string `json:"country"`
		Language   string `json:"language"`
	}
	_ = json.Unmarshal(body, &reqBody)
	query := sanitizeSearchQuery(reqBody.Query)
	if query == "" {
		query = sanitizeSearchQuery(reqBody.Prompt)
	}
	if query == "" {
		return searchError(http.StatusBadRequest, "missing query in search request")
	}
	limit := reqBody.MaxResults
	if limit <= 0 {
		limit = defaultSearchMaxResults
	}
	if limit > maxSearchMaxResults {
		limit = maxSearchMaxResults
	}

	pinned := modelInfo.ConnectionID
	if pinned == "" {
		pinned = imagePinnedConnectionID(r)
	}
	usePinned := pinned != ""
	excludeIDs := []string{}
	var lastErr *searchUpstreamError
	for {
		conn, connData, err := h.ChatH.GetBestConnectionWithContext(r.Context(), "treg", pinned, excludeIDs, modelInfo.Model)
		if err != nil || conn == nil {
			if lastErr != nil {
				return lastErr
			}
			return searchError(http.StatusBadRequest, fmt.Sprintf("no active connection for provider treg: %v", err))
		}
		attemptErr := h.tryTregSearchConn(w, r, query, limit, reqBody.Country, reqBody.Language, modelInfo.Model, conn, connData)
		if attemptErr == nil {
			return nil
		}
		lastErr = attemptErr
		if usePinned || !attemptErr.Retryable || r.Context().Err() != nil {
			return lastErr
		}
		excludeIDs = append(excludeIDs, conn.ID)
	}
}

func (h *MediaHandler) tryTregSearchConn(w http.ResponseWriter, r *http.Request, query string, limit int, country, language, model string, conn *models.ProviderConnection, connData *chat.ConnectionData) *searchUpstreamError {
	apiKey := tregToken(chat.ExtractAPIKey(connData))
	if apiKey == "" {
		return &searchUpstreamError{
			Status:    http.StatusUnauthorized,
			Message:   "no treg token found for this connection",
			Retryable: true,
		}
	}
	// The credential header is fixed by treg's REST contract (Bearer is the MCP
	// endpoint's, and /call/ would relay it upstream), so the config is read
	// from the registry entry rather than completed by GetProviderConfig: that
	// helper turns a bare connection host into a chat-completions route this
	// lane must not inherit.
	authHeader, authScheme := tregAuthHeader()
	target, err := tregSearchURL(connData)
	if err != nil {
		return searchError(http.StatusBadRequest, err.Error())
	}
	u, err := url.Parse(target)
	if err != nil {
		return searchError(http.StatusBadGateway, fmt.Sprintf("invalid treg search URL: %v", err))
	}
	qp := u.Query()
	qp.Set("query", query)
	qp.Set("domain_type", "web")
	// tinyfish publishes no page-size parameter; `limit` is applied to the rows
	// below, so the upstream request stays within its documented parameters.
	if country != "" {
		qp.Set("location", strings.ToUpper(country))
	}
	if language != "" {
		qp.Set("language", language)
	}
	u.RawQuery = qp.Encode()

	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, u.String(), nil)
	if err != nil {
		return searchError(http.StatusBadGateway, fmt.Sprintf("create treg request: %v", err))
	}
	req.Header.Set(constants.HeaderAccept, constants.ContentTypeJSON)
	handlerutil.SetAuthHeader(req, apiKey, authHeader, authScheme)

	client, clientErr := h.ChatH.GetClientForConnection(connData)
	if clientErr != nil {
		return &searchUpstreamError{Message: clientErr.Error()}
	}
	if client == nil {
		client = h.Client
	}

	upstreamStart := time.Now()
	resp, err := client.Do(req)
	if err != nil && r.Context().Err() == nil {
		// Same direct-retry escape hatch the other lanes use: a proxy pool that
		// refuses the dial must not hide a working public upstream.
		if directReq, rErr := http.NewRequestWithContext(r.Context(), http.MethodGet, u.String(), nil); rErr == nil {
			directReq.Header = req.Header.Clone()
			if resp2, dErr := directHTTPClient.Do(directReq); dErr == nil {
				if resp != nil {
					_ = resp.Body.Close()
				}
				resp = resp2
				err = nil
			}
		}
	}
	if err != nil {
		return &searchUpstreamError{Status: http.StatusBadGateway, Message: fmt.Sprintf("treg upstream request failed: %v", err), Retryable: r.Context().Err() == nil}
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode >= 400 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		errText := strings.TrimSpace(string(errBody))
		if errText == "" {
			errText = resp.Status
		}
		backoff := 0
		if h.Repo != nil {
			backoff = h.Repo.GetConnectionBackoffLevel(r.Context(), conn.ID)
		}
		classification := providers.ClassifyErrorForProvider(resp.StatusCode, errText, backoff, "treg", errBody)
		if classification.ShouldFallback && h.Repo != nil && !handlerutil.IsProbeContext(r.Context()) {
			tregParkConnection(h.Repo, r, conn.ID, model, classification, resp.StatusCode, errText)
			log.Warn("search", "treg account locked, trying next", "conn", conn.ID[:min(8, len(conn.ID))], "status", resp.StatusCode, "cooldown_s", classification.CooldownMs/1000)
		}
		return &searchUpstreamError{Status: resp.StatusCode, Message: fmt.Sprintf("treg upstream error (status %d): %s", resp.StatusCode, errText), Retryable: classification.ShouldFallback}
	}

	var upstream struct {
		Query   string `json:"query"`
		Results []struct {
			Position int    `json:"position"`
			Title    string `json:"title"`
			URL      string `json:"url"`
			Snippet  string `json:"snippet"`
			SiteName string `json:"site_name"`
			Date     string `json:"date"`
		} `json:"results"`
	}
	if err := json.UnmarshalRead(resp.Body, &upstream); err != nil {
		return &searchUpstreamError{Status: http.StatusBadGateway, Message: fmt.Sprintf("decode treg response: %v", err), Retryable: true}
	}

	results := make([]map[string]any, 0, len(upstream.Results))
	for idx, item := range upstream.Results {
		if len(results) >= limit {
			break
		}
		position := item.Position
		if position <= 0 {
			position = idx + 1
		}
		displayURL := item.URL
		if parsed, pErr := url.Parse(item.URL); pErr == nil && parsed.Host != "" {
			displayURL = parsed.Host + parsed.Path
		}
		var publishedAt any
		if item.Date != "" {
			publishedAt = item.Date
		}
		results = append(results, map[string]any{
			"title":        item.Title,
			"url":          item.URL,
			"display_url":  displayURL,
			"snippet":      item.Snippet,
			"position":     position,
			"published_at": publishedAt,
			"favicon_url":  nil,
			"content":      nil,
			"metadata": map[string]any{
				"author":      nil,
				"language":    nil,
				"source_type": "web",
				"image_url":   nil,
				"site_name":   item.SiteName,
			},
			"citation": map[string]any{
				"provider": "treg",
				"rank":     position,
			},
		})
	}

	upstreamLatencyMs := time.Since(upstreamStart).Milliseconds()
	if h.Repo != nil {
		h.Repo.UpdateConnectionLastUsed(conn.ID)
		if !handlerutil.IsProbeContext(r.Context()) {
			_ = h.Repo.UnlockConnectionModel(r.Context(), conn.ID, model)
		}
	}

	effQuery := upstream.Query
	if effQuery == "" {
		effQuery = query
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"provider": "treg",
		"query":    effQuery,
		"results":  results,
		"answer":   nil,
		"usage": map[string]any{
			"queries_used":          1,
			"search_cost_usd":       nil,
			"provider_credits_used": nil,
		},
		"metrics": map[string]any{
			"response_time_ms":        upstreamLatencyMs,
			"upstream_latency_ms":     upstreamLatencyMs,
			"total_results_available": len(upstream.Results),
		},
		"errors": []any{},
	})
	return nil
}

// handleTregFetch serves /v1/web/fetch on the treg provider, normalising the
// TinyFish extract answer (an array of pages) into the gateway's single-page
// fetch contract and rotating accounts like the search lane.
func (h *MediaHandler) handleTregFetch(w http.ResponseWriter, r *http.Request, body []byte, modelInfo *chat.ModelInfo) error {
	var reqBody struct {
		URL    string `json:"url"`
		Format string `json:"format"`
	}
	if err := json.Unmarshal(body, &reqBody); err != nil {
		return searchError(http.StatusBadRequest, "invalid fetch request body")
	}
	target := strings.TrimSpace(reqBody.URL)
	if target == "" {
		return searchError(http.StatusBadRequest, "missing or invalid url")
	}
	parsedTarget, pErr := url.Parse(target)
	if pErr != nil || (parsedTarget.Scheme != "http" && parsedTarget.Scheme != "https") {
		return searchError(http.StatusBadRequest, "invalid url format")
	}
	if targetPrivate(r.Context(), parsedTarget.Hostname()) {
		return searchError(http.StatusForbidden, "private IP blocked by SSRF protection")
	}
	format := strings.ToLower(strings.TrimSpace(reqBody.Format))
	if format == "" {
		format = "markdown"
	}
	// TinyFish publishes markdown (default), html (cleaned semantic HTML) and
	// json. The gateway contract also allows "text"; it is served as markdown,
	// which is what every reader lane returns for a plain-text request.
	sendFormat := format
	switch format {
	case "markdown", "html", "json":
	case "text":
		// TinyFish has no plain-text route and does not strip markdown, so a
		// "text" request is served as markdown and reported as markdown below.
		// Reporting it as "text" told the client it held plain text when it held
		// headings and link syntax.
		sendFormat = "markdown"
		format = "markdown"
	default:
		return searchError(http.StatusBadRequest, fmt.Sprintf("unsupported format for treg: %s (markdown, text, html)", format))
	}

	pinned := modelInfo.ConnectionID
	if pinned == "" {
		pinned = imagePinnedConnectionID(r)
	}
	usePinned := pinned != ""
	excludeIDs := []string{}
	var lastErr *searchUpstreamError
	for {
		conn, connData, err := h.ChatH.GetBestConnectionWithContext(r.Context(), "treg", pinned, excludeIDs, modelInfo.Model)
		if err != nil || conn == nil {
			if lastErr != nil {
				return lastErr
			}
			return searchError(http.StatusBadRequest, fmt.Sprintf("no active connection for provider treg: %v", err))
		}
		attemptErr := h.tryTregFetchConn(w, r, target, sendFormat, format, modelInfo.Model, conn, connData)
		if attemptErr == nil {
			return nil
		}
		lastErr = attemptErr
		if usePinned || !attemptErr.Retryable || r.Context().Err() != nil {
			return lastErr
		}
		excludeIDs = append(excludeIDs, conn.ID)
	}
}

func (h *MediaHandler) tryTregFetchConn(w http.ResponseWriter, r *http.Request, target, sendFormat, reportFormat, model string, conn *models.ProviderConnection, connData *chat.ConnectionData) *searchUpstreamError {
	apiKey := tregToken(chat.ExtractAPIKey(connData))
	if apiKey == "" {
		return &searchUpstreamError{
			Status:    http.StatusUnauthorized,
			Message:   "no treg token found for this connection",
			Retryable: true,
		}
	}
	// The credential header is fixed by treg's REST contract (Bearer is the MCP
	// endpoint's, and /call/ would relay it upstream), so the config is read
	// from the registry entry rather than completed by GetProviderConfig: that
	// helper turns a bare connection host into a chat-completions route this
	// lane must not inherit.
	authHeader, authScheme := tregAuthHeader()
	endpoint, err := tregFetchURL(connData)
	if err != nil {
		return searchError(http.StatusBadRequest, err.Error())
	}

	payload, err := json.Marshal(map[string]any{
		"urls":   []string{target},
		"format": sendFormat,
	})
	if err != nil {
		return searchError(http.StatusBadGateway, fmt.Sprintf("build treg fetch body: %v", err))
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, endpoint, strings.NewReader(string(payload)))
	if err != nil {
		return searchError(http.StatusBadGateway, fmt.Sprintf("create treg request: %v", err))
	}
	req.Header.Set(constants.HeaderContentType, constants.ContentTypeJSON)
	req.Header.Set(constants.HeaderAccept, constants.ContentTypeJSON)
	handlerutil.SetAuthHeader(req, apiKey, authHeader, authScheme)

	client, clientErr := h.ChatH.GetClientForConnection(connData)
	if clientErr != nil {
		return &searchUpstreamError{Message: clientErr.Error()}
	}
	if client == nil {
		client = h.Client
	}

	upstreamStart := time.Now()
	resp, err := client.Do(req)
	if err != nil && r.Context().Err() == nil {
		if directReq, rErr := http.NewRequestWithContext(r.Context(), http.MethodPost, endpoint, strings.NewReader(string(payload))); rErr == nil {
			directReq.Header = req.Header.Clone()
			if resp2, dErr := directHTTPClient.Do(directReq); dErr == nil {
				if resp != nil {
					_ = resp.Body.Close()
				}
				resp = resp2
				err = nil
			}
		}
	}
	if err != nil {
		return &searchUpstreamError{Status: http.StatusBadGateway, Message: fmt.Sprintf("treg upstream request failed: %v", err), Retryable: r.Context().Err() == nil}
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode >= 400 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		errText := strings.TrimSpace(string(errBody))
		if errText == "" {
			errText = resp.Status
		}
		backoff := 0
		if h.Repo != nil {
			backoff = h.Repo.GetConnectionBackoffLevel(r.Context(), conn.ID)
		}
		classification := providers.ClassifyErrorForProvider(resp.StatusCode, errText, backoff, "treg", errBody)
		if classification.ShouldFallback && h.Repo != nil && !handlerutil.IsProbeContext(r.Context()) {
			tregParkConnection(h.Repo, r, conn.ID, model, classification, resp.StatusCode, errText)
			log.Warn("fetch", "treg account locked, trying next", "conn", conn.ID[:min(8, len(conn.ID))], "status", resp.StatusCode, "cooldown_s", classification.CooldownMs/1000)
		}
		return &searchUpstreamError{Status: resp.StatusCode, Message: fmt.Sprintf("treg upstream error (status %d): %s", resp.StatusCode, errText), Retryable: classification.ShouldFallback}
	}

	var upstream struct {
		Results []struct {
			URL         string `json:"url"`
			FinalURL    string `json:"final_url"`
			Title       string `json:"title"`
			Description string `json:"description"`
			Language    string `json:"language"`
			// text is format-dependent: a string for markdown/html, a document
			// tree for json. A string field here failed to decode every json
			// request ("cannot unmarshal JSON object into Go string").
			Text          any      `json:"text"`
			Author        string   `json:"author"`
			PublishedDate string   `json:"published_date"`
			Links         []string `json:"links"`
			LatencyMS     float64  `json:"latency_ms"`
		} `json:"results"`
		Errors []map[string]any `json:"errors"`
	}
	if err := json.UnmarshalRead(resp.Body, &upstream); err != nil {
		return &searchUpstreamError{Status: http.StatusBadGateway, Message: fmt.Sprintf("decode treg response: %v", err), Retryable: true}
	}
	if len(upstream.Results) == 0 {
		// A page listed in `errors` is both unbilled and unanswerable; surface
		// the provider's own reason rather than an empty body.
		if len(upstream.Errors) > 0 {
			if msg, ok := upstream.Errors[0]["error"].(string); ok && msg != "" {
				return searchError(http.StatusBadGateway, fmt.Sprintf("treg could not read %s: %s", target, msg))
			}
		}
		return searchError(http.StatusBadGateway, fmt.Sprintf("treg returned no page for %s", target))
	}
	page := upstream.Results[0]

	upstreamLatencyMs := time.Since(upstreamStart).Milliseconds()
	if h.Repo != nil {
		h.Repo.UpdateConnectionLastUsed(conn.ID)
		if !handlerutil.IsProbeContext(r.Context()) {
			_ = h.Repo.UnlockConnectionModel(r.Context(), conn.ID, model)
		}
	}

	finalURL := page.FinalURL
	if finalURL == "" {
		finalURL = page.URL
	}
	if finalURL == "" {
		finalURL = target
	}
	var links any
	if len(page.Links) > 0 {
		links = page.Links
	}
	var publishedAt any
	if page.PublishedDate != "" {
		publishedAt = page.PublishedDate
	}
	var language any
	if page.Language != "" {
		language = page.Language
	}
	var author any
	if page.Author != "" {
		author = page.Author
	}
	// The gateway contract types content.text as a string, so a json-format
	// document tree is re-serialised rather than passed through as an object
	// (which would break every client typed against that contract).
	var contentText string
	switch v := page.Text.(type) {
	case nil:
	case string:
		contentText = v
	default:
		if encoded, encErr := json.Marshal(v); encErr == nil {
			contentText = string(encoded)
		}
	}
	handlerutil.WriteJSON(w, http.StatusOK, map[string]any{
		"provider": "treg",
		"url":      finalURL,
		"title":    page.Title,
		"content": map[string]any{
			"format": reportFormat,
			"text":   contentText,
			"length": len(contentText),
		},
		"links": links,
		"metadata": map[string]any{
			"author":       author,
			"published_at": publishedAt,
			"language":     language,
			"description":  page.Description,
		},
		"usage": map[string]any{
			"fetch_cost_usd": nil,
		},
		"metrics": map[string]any{
			"response_time_ms":    upstreamLatencyMs,
			"upstream_latency_ms": max(int64(page.LatencyMS), 0),
		},
	})
	return nil
}
