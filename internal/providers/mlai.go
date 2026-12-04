package providers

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
