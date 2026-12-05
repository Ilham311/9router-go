package executor

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"9router/proxy/internal/log"
	"9router/proxy/internal/providers"
	"9router/proxy/internal/proxy"
)

// ForwardFreeMilk serves the FreeMilk lane (freemilk.ai, the "Milq" app).
//
// FreeMilk is two hosts, and the credential decides which one a request may
// reach:
//
//   - The ACCOUNT API (api.milq.ai) accepts the account bearer that sign-in
//     returns, and only behind a plain `X-Client-Type: phone_code` header. It
//     serves /auth/me, /auth/configs, /auth/models and /chat. That gate is a
//     header check, not App Attest — verified on the binary's own request
//     builder.
//   - The LLM GATEWAY (ai.milq.ai) is what answers completions properly and
//     wants an x-api-key of its own, which the account API does not accept.
//
// So this executor must not ride the shared passthrough: the passthrough
// applies the registry's static header map to whatever BaseURL names, which
// would send an account bearer to the gateway (or a gateway key to the account
// API) and report the wrong host's refusal. It picks a lane from the credential
// shape and dials only the matching host.
//
// NOT IMPLEMENTED YET, deliberately: no credential has been captured from a
// signed-in account, so the account API's response schema for /chat is unknown.
// The account lane therefore refuses with a clear message rather than guessing a
// response shape; a wrong guess would look like a working turn and silently drop
// the answer. Filling that in needs one captured /chat exchange (see the Freemilk
// audit in the operator notes) — the transport below already carries the gate
// header and the bearer, so it is only the decode that is missing.
func ForwardFreeMilk(w http.ResponseWriter, req *Request) error {
	ctx := req.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	if req.Config == nil {
		return errors.New("freemilk: no provider config")
	}
	token := strings.TrimSpace(req.APIKey)
	if token == "" {
		return errors.New("freemilk: access token is required")
	}
	if problem := providers.FreeMilkCredentialProblem(token); problem != "" {
		return fmt.Errorf("freemilk: %s", problem)
	}
	if freemilkIsGatewayKey(token, req.ConnData) {
		return freemilkForwardGateway(ctx, w, req, token)
	}
	return freemilkForwardAccount(ctx, w, req, token)
}

// freemilkIsGatewayKey reports whether the stored credential is a gateway API
// key rather than the account bearer.
//
// The connection records which kind it holds at save time (the OAuth handler
// sets providerSpecificData.freemilkCredentialKind). A connection saved before
// that field existed is classified by shape: the account bearer is a JWT
// (three dot-separated segments), and a gateway key is anything else.
func freemilkIsGatewayKey(token string, connData map[string]any) bool {
	if kind, ok := connData["freemilkCredentialKind"].(string); ok && kind != "" {
		return kind == "gateway-key"
	}
	return !freemilkLooksLikeJWT(token)
}

// freemilkLooksLikeJWT reports the coarse shape only: three non-empty segments
// separated by dots. It does not verify a signature — that would be the
// upstream's verdict to give, not this gateway's.
func freemilkLooksLikeJWT(token string) bool {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return false
	}
	for _, p := range parts {
		if p == "" {
			return false
		}
	}
	return true
}

// freemilkForwardGateway dials the LLM gateway (ai.milq.ai), which speaks the
// OpenAI Chat Completions wire. The body is forwarded unchanged: the gateway
// takes a standard OpenAI request, and the translator already put the client's
// shape into that form.
func freemilkForwardGateway(ctx context.Context, w http.ResponseWriter, req *Request, key string) error {
	headers := map[string]string{
		"x-api-key":    key,
		"Content-Type": "application/json",
	}
	if req.IsStream {
		headers["Accept"] = "text/event-stream"
	}
	for k, v := range req.Config.StaticHeaders {
		// The account gate header is meaningless to the gateway and would only
		// advertise the wrong client; skip it on this lane.
		if strings.EqualFold(k, providers.FreeMilkClientTypeHeader) {
			continue
		}
		headers[k] = v
	}

	target := providers.FreeMilkChatURL
	if req.ClaudeClient {
		// A /v1/messages client is still served from the gateway's OpenAI lane:
		// the gateway has a native Anthropic lane, but its request shape (and
		// whether the key is entitled to it) is unverified, so the OpenAI lane
		// plus the existing response translation is the honest default.
		log.Debug("freemilk", "serving a Claude client from the OpenAI gateway lane")
	}

	resp, err := proxy.DoRequest(ctx, req.Client, http.MethodPost, target, headers, req.Body)
	if err != nil {
		return fmt.Errorf("freemilk gateway upstream: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	forwardUpstreamResponseHeaders(w, resp.Header)
	if req.IsStream {
		stallReader := proxy.NewStallReaderWithContext(ctx, resp.Body, 0, "freemilk")
		defer func() { _ = stallReader.Close() }()
		return execSSEStream(w, stallReader, req)
	}
	return jsonResponse(ctx, w, resp.Body, req.TranslateResp, req.ResponseBuf)
}

// freemilkForwardAccount dials the account API (api.milq.ai) with the account
// bearer and the client gate header.
//
// This lane exists so a connection added from the app's own token has a clear,
// honest outcome instead of a generic "bad request" from the wrong host. The
// refusal below is a real limitation of the captured contract, not a stub that
// pretends to work: /chat's request and response schema was never observed, and
// a guessed decode would relay a malformed turn as if it had succeeded.
func freemilkForwardAccount(ctx context.Context, w http.ResponseWriter, req *Request, token string) error {
	log.Warn("freemilk", "account-lane chat is not implemented: no captured /chat contract",
		"model", req.ModelName)
	return proxy.UpstreamFailure(http.StatusNotImplemented,
		"FreeMilk account-lane chat is not implemented yet: the account API's /chat request and "+
			"response schema has not been captured. Add a FreeMilk gateway API key to use the gateway "+
			"lane, or capture one /chat exchange so this lane can be completed.")
}
