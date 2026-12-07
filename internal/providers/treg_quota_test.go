package providers

import "testing"

// A spent treg balance arrives as HTTP 402 with a machine code in
// `detail.error`, not prose. Before these rules it fell to the generic
// 2-minute status rule, so a broke account re-dialled every two minutes and the
// dashboard kept counting it as connected — the "saldo habis tapi masih nyantol"
// report. The quota verdict must also survive the status derivation, which is
// what makes the dashboard stop calling it active.
func TestTregQuotaRefusalsParkForTheQuotaWindow(t *testing.T) {
	quota := []struct{ name, body string }{
		{"insufficient_balance", `{"detail":{"error":"insufficient_balance","balance_micro":0,"topup_url":"https://treg.to/billing"}}`},
		{"funds_required", `{"detail":{"error":"funds_required"}}`},
		{"own_key_required", `{"detail":{"error":"own_key_required"}}`},
	}
	for _, c := range quota {
		t.Run(c.name, func(t *testing.T) {
			got := ClassifyErrorForProvider(402, c.body, 0, "treg", []byte(c.body))
			if got.CooldownMs != QuotaExhaustedCooldownMs {
				t.Errorf("cooldown = %dms, want the quota window %dms", got.CooldownMs, QuotaExhaustedCooldownMs)
			}
			if !got.ShouldFallback {
				t.Error("a spent account is retryable on ANOTHER account")
			}
			if !LooksLikeQuotaExhausted(c.body) {
				t.Error("the dashboard status derivation must read this as quota_exhausted")
			}
		})
	}
}

// A route cap is not a spent balance: raising the ceiling fixes it, and parking
// the account for an hour would be wrong advice.
func TestTregRouteMaxCostIsNotQuota(t *testing.T) {
	body := `{"detail":{"error":"route_max_cost","max_cost_micro":0,"cheapest_micro":1790,"message":"raise the ceiling"}}`
	got := ClassifyErrorForProvider(402, body, 0, "treg", []byte(body))
	if got.CooldownMs == QuotaExhaustedCooldownMs {
		t.Errorf("route_max_cost must not park the account for the quota window")
	}
	if LooksLikeQuotaExhausted(body) {
		t.Error("route_max_cost must not read as quota_exhausted on the dashboard")
	}
}

// The rules are treg-scoped: another provider returning the same words keeps
// its own classification.
func TestTregQuotaRulesAreProviderScoped(t *testing.T) {
	body := `{"detail":{"error":"insufficient_balance"}}`
	treg := ClassifyErrorForProvider(402, body, 0, "treg", []byte(body))
	other := ClassifyErrorForProvider(402, body, 0, "openai", []byte(body))
	if treg.CooldownMs != QuotaExhaustedCooldownMs {
		t.Errorf("treg = %dms, want %dms", treg.CooldownMs, QuotaExhaustedCooldownMs)
	}
	if other.CooldownMs == QuotaExhaustedCooldownMs {
		t.Errorf("openai inherited the treg-scoped quota rule")
	}
}
