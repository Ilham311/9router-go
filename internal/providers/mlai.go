package providers

import "strings"

// ML AI Code (code.ml.ai) catalog constants.
//
// These live in the providers package because three layers read them and none
// may own the others: the registry (id), the executor (wire model and the
// frontier gate) and the dashboard's models-listing handler (which has no
// executor import and must still answer with sendable ids).

// MLAIProviderID is this provider's registry id.
const MLAIProviderID = "mlai"

// MLAIWireModel is the model id the upstream chat endpoint expects in the body.
// The platform binds a run to a model, but the request body names this constant
// regardless (mlai-proxy WIRE_MODEL).
const MLAIWireModel = "mlai-code"

// MLAIFreeModels are the models that need no frontier credits, in the order the
// dashboard lists them.
var MLAIFreeModels = []string{"pixis-opus", "pixis", "pixis-sol", "ml-ai-forge"}

// MLAIFrontierModels need credits the upstream refuses with 402. Recorded (not
// served) so a request naming one gets the upstream's own refusal rather than
// "unknown model".
var MLAIFrontierModels = map[string]string{
	"gpt-6-astra":       "GPT 6 Astra",
	"grok-4.7":          "Grok 4.7",
	"kimi-k3":           "ML.ai Coder",
	"mlai-coder":        "ML.ai Coder",
	"glm-5.3":           "GLM 5.3",
	"claude-sonnet-5.5": "Claude Sonnet 5.5",
	"claude-fable-5.2":  "Claude Fable 5.2",
}

// MLAICredentialProblem reports why a pasted credential cannot be used, or ""
// when it looks like the device token the executor needs.
//
// Two token kinds exist and only one is an account credential:
//
//   - `mlaid_…` — the device token `mlai login` writes to ~/.mlai/.device-token.
//     Long-lived, one per account, and what this gateway stores.
//   - `mlrun_…` — a *run token*, minted per model and valid ~12h. Guides and
//     proxy wrappers surface it because it is the `Authorization` header they
//     send, but it is not the account credential: storing it works for a few
//     hours and then the provider dies with 401 run_token_invalid. The gateway
//     mints run tokens itself, so accepting one here buys nothing.
//
// A plain (non-prefixed) value is allowed through: the platform has shipped
// more than one token format, and refusing an unrecognised shape would be a
// guess. Only the two known kinds are classified.
func MLAICredentialProblem(token string) string {
	t := strings.TrimSpace(token)
	switch {
	case t == "":
		return "ML AI Code credential is empty"
	case strings.HasPrefix(t, "mlrun_"):
		return "that is a run token (mlrun_…), not the account device token (mlaid_…): " +
			"it expires in about 12 hours. Paste the token from ~/.mlai/.device-token after `mlai login`"
	case strings.HasPrefix(t, "mlaid_"):
		return ""
	default:
		return ""
	}
}
