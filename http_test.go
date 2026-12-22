package atoll

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/luminyra/errs"
	"github.com/luminyra/isle"
	"github.com/luminyra/trans"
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
		if tc.token == "" && !strings.Contains(w.Body.String(), `"code":"UNAUTHENTICATED"`) {
			t.Fatalf("answered %s", w.Body)
		}
	}
}

func TestLeaseID(t *testing.T) {
	s := Service{}
	s.c.Ward = decision(func(context.Context, string, authz.Check) (authz.Decision, error) {
		return authz.Decision{Effect: authz.Deny}, nil
	})
	valid := "0190a1b2-c3d4-7e5f-8a6b-7c8d9e0f1a2b"
	for _, tc := range []struct {
		method, id, suffix string
		want               int
	}{
		{http.MethodGet, "not-a-uuid", "", 400},
		{http.MethodDelete, "1", "", 400},
		{http.MethodPost, "0190A1B2-C3D4-7E5F-8A6B-7C8D9E0F1A2B", "/exec", 400},
		{http.MethodGet, valid, "", 403},
		{http.MethodDelete, valid, "", 403},
	} {
		r := httptest.NewRequest(tc.method, "/v1/leases/"+tc.id+tc.suffix, strings.NewReader(`{"Command":"true"}`))
		r.Header.Set("Authorization", "Bearer test")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Fatalf("%s %s: received %d, want %d", tc.method, tc.id, w.Code, tc.want)
		}
	}
}

// The answer to an error is its status and that status's text: nothing of
// the error itself, not even a public message it carries.
func TestProblem(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
		code   trans.Code
	}{
		{authz.ErrDenied, http.StatusForbidden, trans.PermissionDenied},
		{ErrQuota, http.StatusTooManyRequests, trans.ResourceExhausted},
		{authz.ErrRateLimited, http.StatusTooManyRequests, trans.ResourceExhausted},
		{ErrStale, http.StatusConflict, trans.Aborted},
		{isle.ErrInvalid, http.StatusBadRequest, trans.InvalidArgument},
		{isle.ErrUnsupported, http.StatusBadRequest, trans.InvalidArgument},
		{authz.ErrUnavailable, http.StatusServiceUnavailable, trans.Unavailable},
		{context.DeadlineExceeded, http.StatusServiceUnavailable, trans.Unavailable},
	} {
		err := problem(errs.Wrap(tc.err, "step", errs.Public.Attr("a lower layer's message")))
		want := &trans.Problem{Status: tc.status, Code: tc.code, Message: http.StatusText(tc.status)}
		if got := trans.Public(err); !reflect.DeepEqual(got, want) {
			t.Errorf("%v: answered %+v, want %+v", tc.err, got, want)
		}
		if !errors.Is(err, tc.err) {
			t.Errorf("%v is not in the chain for the log", tc.err)
		}
	}
}
