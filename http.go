package atoll

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"uuid"

	"github.com/luminyra/errs"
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
				return errs.New("no bearer token", trans.Status(trans.Unauthenticated))
			}
			result, err := fn(r, token)
			if err != nil {
				return problem(err)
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

// problem gives err the code of its answer and that status's text as the
// public message, nothing of err itself, which stays in the chain for the
// log.
func problem(err error) error {
	code := codeOf(err)
	text := http.StatusText(code.HTTPStatus())
	return errs.Wrap(err, text, trans.Status(code), errs.Public.Attr(text))
}

func codeOf(err error) trans.Code {
	switch {
	case errors.Is(err, authz.ErrDenied):
		return trans.PermissionDenied
	case errors.Is(err, ErrQuota), errors.Is(err, authz.ErrRateLimited):
		return trans.ResourceExhausted
	case errors.Is(err, ErrStale):
		return trans.Aborted
	case errors.Is(err, isle.ErrInvalid), errors.Is(err, isle.ErrUnsupported):
		return trans.InvalidArgument
	default:
		return trans.Unavailable
	}
}
