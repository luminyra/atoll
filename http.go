package atoll

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"uuid"

	"github.com/luminyra/isle"
	"github.com/luminyra/trans"
	"github.com/luminyra/ward/authz"
)

// Handler serves the lease API. Errors are application/problem+json
// responses with the status codes below; a panic in a handler becomes a 500
// problem.
func (s *Service) Handler() http.Handler {
	mux := http.NewServeMux()
	serve := func(pattern string, fn func(*http.Request, string) (any, error)) {
		mux.Handle(pattern, trans.HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
			token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
			if !ok || token == "" {
				return statusError{http.StatusUnauthorized, nil}
			}
			result, err := fn(r, token)
			if err != nil {
				return statusError{statusOf(err), err}
			}
			w.Header().Set("Content-Type", "application/json")
			return json.NewEncoder(w).Encode(result)
		}))
	}
	serve("POST /v1/leases", func(r *http.Request, t string) (any, error) {
		return s.Apply(r.Context(), t, r.Header.Get("Idempotency-Key"))
	})
	serve("GET /v1/leases/{id}", func(r *http.Request, t string) (any, error) {
		id, err := leaseID(r)
		if err != nil {
			return nil, err
		}
		return s.Get(r.Context(), t, id)
	})
	serve("DELETE /v1/leases/{id}", func(r *http.Request, t string) (any, error) {
		id, err := leaseID(r)
		if err != nil {
			return nil, err
		}
		return nil, s.Stop(r.Context(), t, id)
	})
	serve("POST /v1/leases/{id}/exec", func(r *http.Request, t string) (any, error) {
		id, err := leaseID(r)
		if err != nil {
			return nil, err
		}
		var in struct{ Command string }
		if json.NewDecoder(http.MaxBytesReader(nil, r.Body, 16384)).Decode(&in) != nil || in.Command == "" {
			return nil, isle.ErrInvalid
		}
		return s.Exec(r.Context(), t, id, in.Command)
	})
	return trans.Chain(mux, trans.Recover(nil))
}

// leaseID returns the lease id of the path, which must be a UUID in its
// canonical form, so that a malformed id is a bad request rather than a
// database error.
func leaseID(r *http.Request) (string, error) {
	id := r.PathValue("id")
	if u, err := uuid.Parse(id); err != nil || u.String() != id {
		return "", isle.ErrInvalid
	}
	return id, nil
}

// statusOf returns the HTTP status of a failed request.
func statusOf(err error) int {
	switch {
	case errors.Is(err, authz.ErrDenied):
		return http.StatusForbidden
	case errors.Is(err, ErrQuota), errors.Is(err, authz.ErrRateLimited):
		return http.StatusTooManyRequests
	case errors.Is(err, ErrStale):
		return http.StatusConflict
	case errors.Is(err, isle.ErrInvalid), errors.Is(err, isle.ErrUnsupported):
		return http.StatusBadRequest
	default:
		return http.StatusServiceUnavailable
	}
}

// statusError gives err the public form of its status: the status text and
// the canonical code, nothing of err itself, which stays in the chain for
// the log.
type statusError struct {
	status int
	err    error
}

func (e statusError) Error() string {
	if e.err == nil {
		return http.StatusText(e.status)
	}
	return http.StatusText(e.status) + ": " + e.err.Error()
}

func (e statusError) Unwrap() error { return e.err }

func (e statusError) Problem() *trans.Problem {
	code := map[int]trans.Code{
		http.StatusBadRequest:      trans.InvalidArgument,
		http.StatusUnauthorized:    trans.Unauthenticated,
		http.StatusForbidden:       trans.PermissionDenied,
		http.StatusConflict:        trans.Aborted,
		http.StatusTooManyRequests: trans.ResourceExhausted,
	}[e.status]
	if code == trans.OK {
		code = trans.Unavailable
	}
	return &trans.Problem{Status: e.status, Code: code, Message: http.StatusText(e.status)}
}
