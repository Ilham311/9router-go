package handlers

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"9router/proxy/internal/auth"
	"9router/proxy/internal/db"

	"github.com/go-chi/chi/v5"
)

// TestSetupServerRouter_TregLoginRoutesAreLive pins the treg sign-in endpoints
// to the router the server actually mounts (SetupServerRouter), not the
// tests-only dashboard.RegisterRoutes table. A route added to that table alone
// answers 404 on a real boot — the trap the skills and jailbreak routes hit.
func TestSetupServerRouter_TregLoginRoutesAreLive(t *testing.T) {
	t.Setenv("JWT_SECRET", "treg-router-test-secret")
	database, cleanup := setupTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)

	r := chi.NewRouter()
	SetupServerRouter(r, repo, nil)

	token, err := auth.Sign("treg-router-test-secret", time.Now())
	if err != nil {
		t.Fatalf("sign session token: %v", err)
	}

	cases := []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/providers/treg/login/start"},
		{http.MethodGet, "/api/providers/treg/login/poll?login_id=missing"},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code == http.StatusNotFound {
			t.Errorf("%s %s is not registered on the production router: %s", tc.method, tc.path, rec.Body.String())
		}
	}
}
