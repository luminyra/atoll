package atoll

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/luminyra/ward/authz"
)

type decision func(context.Context, string, authz.Check) (authz.Decision, error)

func (d decision) Check(ctx context.Context, t string, q authz.Check) (authz.Decision, error) {
	return d(ctx, t, q)
}

func TestAdmission(t *testing.T) {
	s := Service{}
	s.c.Template.Template = "test"
	s.c.Ward = decision(func(_ context.Context, token string, q authz.Check) (authz.Decision, error) {
		if q.Target != "atoll" || q.Action != authz.CreateSandbox || q.Resource != "test" {
			t.Fatal(q)
		}
		if token == "offline" {
			return authz.Decision{}, authz.ErrUnavailable
		}
		return authz.Decision{Effect: authz.Deny}, nil
	})
	for _, tc := range []struct {
		token, key string
		want       int
	}{
		{"", "req", 401}, {"test", "", 400}, {"test", strings.Repeat("a", 129), 400}, {"test", "req", 403}, {"offline", "req", 503},
	} {
		r := httptest.NewRequest(http.MethodPost, "/v1/leases", nil)
		if tc.token != "" {
			r.Header.Set("Authorization", "Bearer "+tc.token)
		}
		r.Header.Set("Idempotency-Key", tc.key)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Fatalf("received %d, want %d", w.Code, tc.want)
		}
	}
}
