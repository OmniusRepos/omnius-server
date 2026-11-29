package handlers

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRequireToken(t *testing.T) {
	called := 0
	next := func(w http.ResponseWriter, r *http.Request) { called++; w.WriteHeader(http.StatusOK) }
	defer SetAdminSessionChecker(nil)

	do := func(token, authHeader string, session bool) int {
		SetAdminSessionChecker(func(*http.Request) bool { return session })
		req := httptest.NewRequest(http.MethodPost, "/api/v2/sync_movies", nil)
		if authHeader != "" {
			req.Header.Set("Authorization", authHeader)
		}
		rec := httptest.NewRecorder()
		RequireToken(token, next)(rec, req)
		return rec.Code
	}

	cases := []struct {
		name          string
		token, header string
		session       bool
		want          int
	}{
		{"no token configured, anonymous: closed", "", "", false, http.StatusUnauthorized},
		{"no token configured, bearer of empty token: closed", "", "Bearer ", false, http.StatusUnauthorized},
		{"no token configured, admin session: open", "", "", true, http.StatusOK},
		{"token configured, anonymous", "s3cret", "", false, http.StatusUnauthorized},
		{"token configured, wrong token", "s3cret", "Bearer nope", false, http.StatusUnauthorized},
		{"token configured, right token", "s3cret", "Bearer s3cret", false, http.StatusOK},
		{"token configured, admin session without token", "s3cret", "", true, http.StatusOK},
	}
	for _, c := range cases {
		before := called
		got := do(c.token, c.header, c.session)
		if got != c.want {
			t.Errorf("%s: status %d, want %d", c.name, got, c.want)
		}
		if (got == http.StatusOK) != (called == before+1) {
			t.Errorf("%s: handler call mismatch", c.name)
		}
	}
}
