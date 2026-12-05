package executor

import (
	"net/http/httptest"
	"testing"
)

// The executor's whole job is picking the right host for the credential kind.
// A wrong pick sends a bearer to the gateway (or a key to the account API) and
// reports the wrong host's refusal, so the classifier is what has to hold.
func TestFreeMilkIsGatewayKey(t *testing.T) {
	jwt := "eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiIxIn0.c2ln"
	tests := []struct {
		name    string
		token   string
		conn    map[string]any
		wantKey bool
	}{
		{name: "JWT with no recorded kind is an account bearer", token: jwt, wantKey: false},
		{name: "opaque value with no recorded kind is a gateway key", token: "mlq_live_abc", wantKey: true},
		{name: "recorded kind wins over shape", token: jwt, conn: map[string]any{"freemilkCredentialKind": "gateway-key"}, wantKey: true},
		{name: "recorded account kind", token: "mlq_live_abc", conn: map[string]any{"freemilkCredentialKind": "account"}, wantKey: false},
		{name: "two segments is not a JWT", token: "aaa.bbb", wantKey: true},
		{name: "trailing dot is not a JWT", token: "aaa.bbb.", wantKey: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := freemilkIsGatewayKey(tt.token, tt.conn); got != tt.wantKey {
				t.Errorf("freemilkIsGatewayKey(%q, %v) = %v, want %v", tt.token, tt.conn, got, tt.wantKey)
			}
		})
	}
}

// Two failure modes must never become a silent success: an empty credential and
// the client-gate value pasted as a token. Both are refused before any dial.
func TestFreeMilkRefusesBadCredentialsBeforeDial(t *testing.T) {
	cases := map[string]map[string]any{
		"empty":     {"apiKey": ""},
		"gate value": {"apiKey": "phone_code"},
	}
	for name, req := range cases {
		t.Run(name, func(t *testing.T) {
			r := &Request{APIKey: req["apiKey"].(string)}
			err := ForwardFreeMilk(nil, r)
			if err == nil {
				t.Fatal("expected an error, got nil")
			}
		})
	}
}

// The account lane has no captured contract, so it must answer 501 rather than
// pretend a turn succeeded. This pins that decision: if someone later wires the
// lane, this test is the reminder to capture the real response shape first.
func TestFreeMilkAccountLaneIsExplicitlyUnimplemented(t *testing.T) {
	rec := httptest.NewRecorder()
	req := &Request{APIKey: "eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiIxIn0.c2ln", ModelName: "deepseek-v4.1-flash"}
	err := ForwardFreeMilk(rec, req)
	if err == nil {
		t.Fatal("account lane reported success without a response contract")
	}
}
