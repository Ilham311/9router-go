package providers

import (
	"strings"
	"testing"
)

func TestMLAICredentialProblem(t *testing.T) {
	// The device token is the only credential the gateway should store.
	if got := MLAICredentialProblem("mlaid_abc123"); got != "" {
		t.Errorf("a device token was refused: %q", got)
	}
	if got := MLAICredentialProblem("  mlaid_abc123  "); got != "" {
		t.Errorf("a device token with padding was refused: %q", got)
	}

	// A run token is minted per model and dies in ~12h; storing it works until
	// it expires and then the provider fails with 401. The message has to name
	// the right file, because the guide that recommends mlrun_ is wrong.
	got := MLAICredentialProblem("mlrun_xyz")
	if got == "" {
		t.Fatal("a run token was accepted as an account credential")
	}
	if !strings.Contains(got, "mlaid_") || !strings.Contains(got, ".device-token") || !strings.Contains(got, "mlai login") {
		t.Errorf("the run-token message does not point at the device token: %q", got)
	}

	if got := MLAICredentialProblem(""); got == "" {
		t.Error("an empty credential was accepted")
	}
	if got := MLAICredentialProblem("   "); got == "" {
		t.Error("a blank credential was accepted")
	}

	// Unknown shapes pass through rather than guessing at a format.
	if got := MLAICredentialProblem("some-future-token"); got != "" {
		t.Errorf("an unrecognised token shape was refused: %q", got)
	}
}
