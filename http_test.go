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

const (
	someLease   = "0190a1b2-c3d4-7e5f-8a6b-7c8d9e0f1a2b"
	someCommand = "0190a1b2-c3d4-7e5f-8a6b-7c8d9e0f1a2c"
)

// bodies are what each endpoint with a body takes.
var bodies = map[string]string{
	"POST /v1/leases":               `{"template":"t"}`,
	"POST /v1/leases/{id}/extend":   `{"ttl_seconds":60}`,
	"POST /v1/leases/{id}/commands": `{"command":"true"}`,
	"PUT /v1/leases/{id}/files":     `content`,
	"POST /v1/leases/{id}/previews": `{"port":3000}`,
}

// request returns a valid request for an endpoint, given as its pattern.
func request(pattern, token, lease, command string) *http.Request {
	method, path, _ := strings.Cut(pattern, " ")
	path = strings.NewReplacer("{id}", lease, "{cid}", command, "{pid}", command).Replace(path)
	switch {
	case strings.HasSuffix(path, "/files"), strings.HasSuffix(path, "/files/real"):
		path += "?path=/work/a"
	case strings.HasSuffix(path, "/files/list"):
		path += "?dir=/work"
	}
	r := httptest.NewRequest(method, path, strings.NewReader(bodies[pattern]))
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	r.Header.Set("Idempotency-Key", "stolen")
	return r
}

func answer(s *Service, r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

// No endpoint answers without a token that is good. None of them may reach the
// database, which this service does not have.
func TestEveryEndpointAuthenticates(t *testing.T) {
	s := &Service{c: Config{Identity: cast()}}
	s.c.Limits.fill()
	if len(s.endpoints()) != 19 {
		t.Errorf("%d endpoints", len(s.endpoints()))
	}
	for pattern := range s.endpoints() {
		for token, want := range map[string]int{"": 401, "stranger": 401, "offline": 503} {
			if w := answer(s, request(pattern, token, someLease, someCommand)); w.Code != want {
				t.Errorf("%s as %q: %d", pattern, token, w.Code)
			}
		}
	}
	for _, pattern := range []string{"POST /v1/leases", "POST /v1/leases/{id}/extend"} {
		if w := answer(s, request(pattern, "retired", someLease, someCommand)); w.Code != 403 {
			t.Errorf("%s without the role: %d", pattern, w.Code)
		}
	}
}

func TestMalformedRequests(t *testing.T) {
	s := &Service{c: Config{Identity: cast()}}
	s.c.Limits.fill()
	for pattern := range s.endpoints() {
		if !strings.Contains(pattern, "{id}") {
			continue
		}
		for _, id := range []string{"not-a-uuid", "1", strings.ToUpper(someLease)} {
			if w := answer(s, request(pattern, "alice", id, someCommand)); w.Code != 400 {
				t.Errorf("%s with lease %s: %d", pattern, id, w.Code)
			}
		}
		if strings.Contains(pattern, "{cid}") || strings.Contains(pattern, "{pid}") {
			if w := answer(s, request(pattern, "alice", someLease, "x")); w.Code != 400 {
				t.Errorf("%s with a malformed command: %d", pattern, w.Code)
			}
		}
	}
	for _, tc := range []struct{ method, path, body string }{
		{"POST", "/v1/leases", `{"template":"t","image":"mine"}`},
		{"POST", "/v1/leases", `{"template":"t"}{}`},
		{"POST", "/v1/leases", ``},
		{"POST", "/v1/leases/" + someLease + "/extend", `{"ttl_seconds":9223372036854775807}`},
		{"GET", "/v1/leases/" + someLease + "/commands/" + someCommand + "?wait=soon", ``},
		{"GET", "/v1/leases/" + someLease + "/commands/" + someCommand + "/output?cursor=x", ``},
		{"PUT", "/v1/leases/" + someLease + "/files?path=x", `a`},
		{"POST", "/v1/leases/" + someLease + "/previews", `{"port":0}`},
		{"POST", "/v1/leases/" + someLease + "/previews", `{"port":65536}`},
		{"POST", "/v1/leases/" + someLease + "/previews", `{"port":80,"ttl_seconds":86401}`},
	} {
		r := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		r.Header.Set("Authorization", "Bearer alice")
		r.Header.Set("Idempotency-Key", "k")
		if w := answer(s, r); w.Code != 400 {
			t.Errorf("%s %s %s: %d", tc.method, tc.path, tc.body, w.Code)
		}
	}
}

// The answer to an error is its status and atoll's own word on it, or that
// status's text: nothing of the error itself, not even a public message it
// carries.
func TestProblem(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
		code   trans.Code
	}{
		{ErrUnauthenticated, http.StatusUnauthorized, trans.Unauthenticated},
		{ErrDenied, http.StatusForbidden, trans.PermissionDenied},
		{ErrQuota, http.StatusTooManyRequests, trans.ResourceExhausted},
		{authz.ErrRateLimited, http.StatusTooManyRequests, trans.ResourceExhausted},
		{ErrStale, http.StatusConflict, trans.Aborted},
		{ErrConflict, http.StatusConflict, trans.Aborted},
		{isle.ErrInvalid, http.StatusBadRequest, trans.InvalidArgument},
		{isle.ErrUnsupported, http.StatusBadRequest, trans.InvalidArgument},
		{isle.ErrMissing, http.StatusNotFound, trans.NotFound},
		{ErrClosed, http.StatusServiceUnavailable, trans.Unavailable},
		{authz.ErrUnavailable, http.StatusServiceUnavailable, trans.Unavailable},
		{authz.ErrDisabled, http.StatusServiceUnavailable, trans.Unavailable},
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
		if got := trans.Public(problem(refuse(tc.err, "why"))); got.Message != "why" || got.Status != tc.status {
			t.Errorf("%v refused: %+v", tc.err, got)
		}
	}
}
