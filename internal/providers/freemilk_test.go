package providers

import "testing"

// FreeMilk's contract is mostly strings the executor and the OAuth handler both
// read. These pin the ones a silent edit would break without any compile error.
func TestFreeMilkContract(t *testing.T) {
	if FreeMilkProviderID != "freemilk" {
		t.Errorf("provider id = %q", FreeMilkProviderID)
	}
	if FreeMilkAPIOrigin != "https://api.milq.ai" {
		t.Errorf("account origin = %q", FreeMilkAPIOrigin)
	}
	if FreeMilkGatewayOrigin != "https://ai.milq.ai" {
		t.Errorf("gateway origin = %q", FreeMilkGatewayOrigin)
	}
	// The gate header is what a request without it turns into a 403; a typo here
	// would look like "the provider is down".
	if FreeMilkClientTypeHeader != "X-Client-Type" || FreeMilkClientType != "phone_code" {
		t.Errorf("client gate = %s: %s", FreeMilkClientTypeHeader, FreeMilkClientType)
	}
	// The three gateway lanes must hang off the gateway origin, never the
	// account host: a bearer sent there is rejected outright.
	for _, u := range []string{FreeMilkChatURL, FreeMilkMessagesURL, FreeMilkResponsesURL} {
		if len(u) < len(FreeMilkGatewayOrigin) || u[:len(FreeMilkGatewayOrigin)] != FreeMilkGatewayOrigin {
			t.Errorf("lane %q is not under the gateway origin", u)
		}
	}
	if FreeMilkChatURL != "https://ai.milq.ai/chat/completions" {
		t.Errorf("chat lane = %q", FreeMilkChatURL)
	}
	// The seed catalogue must contain the default model, or a fresh connection
	// advertises a list that cannot route the model the app ships first.
	found := false
	for _, m := range FreeMilkModels {
		if m == FreeMilkDefaultModel {
			found = true
		}
	}
	if !found {
		t.Errorf("FreeMilkModels %v does not contain %q", FreeMilkModels, FreeMilkDefaultModel)
	}
}

// The credential classifier is the only thing standing between "paste the
// wrong thing" and a confusing upstream 401, so its two easy mistakes are
// pinned: the gate value itself, and an empty string.
func TestFreeMilkCredentialProblem(t *testing.T) {
	for _, bad := range []string{"", "  ", "phone_code", "mobile"} {
		if FreeMilkCredentialProblem(bad) == "" {
			t.Errorf("credential %q was accepted", bad)
		}
	}
	for _, ok := range []string{"eyJhbGciOi.eyJzdWIi.sig", "some_gateway_key"} {
		if problem := FreeMilkCredentialProblem(ok); problem != "" {
			t.Errorf("credential %q refused: %s", ok, problem)
		}
	}
}

// The provider must resolve through both published prefixes, and the alias must
// not collide with an existing provider that the dashboard also shows.
func TestFreeMilkResolvesAndPublishes(t *testing.T) {
	if got := GetProviderAlias(FreeMilkProviderID); got != "fm" {
		t.Errorf("published prefix = %q, want fm", got)
	}
	for _, alias := range []string{"fm", "freemilk", "milk", FreeMilkProviderID} {
		if got := ResolveAlias(alias); got != FreeMilkProviderID {
			t.Errorf("alias %q resolved to %q", alias, got)
		}
	}
	if _, ok := KnownProviders[FreeMilkProviderID]; !ok {
		t.Fatal("freemilk missing from KnownProviders")
	}
	cfg := KnownProviders[FreeMilkProviderID]
	if cfg.StaticHeaders[FreeMilkClientTypeHeader] != FreeMilkClientType {
		t.Errorf("static headers lost the client gate: %v", cfg.StaticHeaders)
	}
	if cfg.ValidateURL != FreeMilkAPIOrigin+"/auth/me" {
		t.Errorf("validate URL = %q", cfg.ValidateURL)
	}
}
