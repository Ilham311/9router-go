package providers

import "strings"

// FreeMilk (freemilk.ai, Mac/iOS app "Milq") wire contract.
//
// Everything here is a fact about the FreeMilk account API that more than one
// layer needs: the OAuth handler exchanges an Apple/Google identity token for
// the account's bearer pair, the executor builds the chat request from it, and
// the dashboard names the models the account can use. Keeping the literals in
// one file (rather than re-typing them per package) is what lets the contract
// test pin them against what the app actually sends.
//
// Provenance, per value (audited 2026-12-05 from FreeMilk 2.4.0 build 1179,
// bundle ai.milq.mobile, macOS DMG):
//   - The account API origin is the app's Info.plist MILQ_API_BASE_URL.
//   - The client gate is the Swift request builder at __text 0x1000070c0,
//     which assembles X-Client-Type: phone_code inline (movz/movk pairs).
//   - The identity-token exchange shape comes from the app's own auth path and
//     from the web portal's /account/auth/{google,apple} calls in account.js.
//   - The LLM gateway (ai.milq.ai) speaks three wires: OpenAI
//     /chat/completions, Anthropic /anthropic/v1/messages and /responses.
const (
	// FreeMilkProviderID is the registry id; FreeMilkAlias is the published
	// prefix (fm/<model> and freemilk/<model> both resolve here).
	FreeMilkProviderID = "freemilk"
	FreeMilkAlias      = "fm"

	// FreeMilkAPIOrigin is the account API root. The app reads it from
	// MILQ_API_BASE_URL in Info.plist.
	FreeMilkAPIOrigin = "https://api.milq.ai"

	// FreeMilkGatewayOrigin is the LLM gateway. It is a separate host from the
	// account API and authenticates with a key of its own, not the account
	// bearer: a request to the gateway without x-api-key answers
	// `authentication_error: Missing API key` regardless of account headers.
	FreeMilkGatewayOrigin = "https://ai.milq.ai"

	// FreeMilkChatURL is the OpenAI Chat Completions lane on the gateway.
	FreeMilkChatURL = FreeMilkGatewayOrigin + "/chat/completions"
	// FreeMilkMessagesURL is the Anthropic Messages lane on the same gateway.
	FreeMilkMessagesURL = FreeMilkGatewayOrigin + "/anthropic/v1/messages"
	// FreeMilkResponsesURL is the OpenAI Responses lane.
	FreeMilkResponsesURL = FreeMilkGatewayOrigin + "/responses"

	// FreeMilkClientType is the value of the X-Client-Type header the account
	// API accepts. Without it every app route answers 403 "This client is not
	// supported. Please use the Milq iOS app." It is a plain header check, not
	// App Attest: `mobile` is accepted with equal effect.
	FreeMilkClientType = "phone_code"

	// FreeMilkClientTypeHeader is the header the gate reads.
	FreeMilkClientTypeHeader = "X-Client-Type"

	// FreeMilkGoogleClientID is the web-portal Google OAuth client id, served
	// publicly by GET /account/api/login-config. It is a restricted web client:
	// only its registered redirect URI is accepted, so a CLI cannot complete a
	// code flow with it. It is recorded here so a future direct-sign-in attempt
	// starts from the real value rather than a guess.
	FreeMilkGoogleClientID = "682587638607-0i56v9dho4f19mmhh692plr49404ms7e.apps.googleusercontent.com"

	// FreeMilkAppleServiceID is the Apple Sign In service id, also served by
	// login-config. Apple returns name and email only on the first
	// authorization, which is why the exchange body carries an optional
	// user_info object.
	FreeMilkAppleServiceID = "ai.milq.web"

	// FreeMilkDefaultModel is the free-tier model the app ships first
	// (HostedModels.swift). It is seeded into the static catalogue only so a
	// freshly added connection is routable before /auth/models is fetched.
	FreeMilkDefaultModel = "deepseek-v4.1-flash"
)

// FreeMilkModels are the ids the 2.4.0 build names, free tier first. The live
// list is authoritative (GET /auth/models behind the account bearer); this is
// the seed a new connection can offer before that call succeeds.
var FreeMilkModels = []string{
	FreeMilkDefaultModel,
	"gpt-6-luna",
	"gpt-6-sol",
	"gpt-6-astra",
	"claude-opus-5-5",
}

// FreeMilkCredentialProblem reports why a pasted credential cannot be used, or
// "" when it looks like the account token the executor needs.
//
// Two credentials exist and only one is an account token:
//
//   - the account bearer `POST /auth/{apple,google}` returns (access_token), a
//     JWT-shaped string that /auth/me, /auth/configs and /chat accept;
//   - a gateway API key, which the gateway alone accepts and which the account
//     API rejects.
//
// A bare value is allowed through: the platform has shipped more than one
// shape, and refusing an unrecognised one would be a guess. Only the obvious
// mistake — pasting the client gate value itself — is named.
func FreeMilkCredentialProblem(token string) string {
	t := strings.TrimSpace(token)
	switch {
	case t == "":
		return "FreeMilk credential is empty"
	case t == "phone_code" || t == "mobile":
		return "that is the X-Client-Type header value, not an account token: " +
			"sign in to FreeMilk on a Mac or iPhone and copy the access token from the connection"
	}
	return ""
}
