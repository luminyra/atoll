package atoll

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/luminyra/isle"
	"github.com/luminyra/ward/authz"
)

func (s *Service) Handler() http.Handler {
	mux := http.NewServeMux()
	serve := func(pattern string, fn func(*http.Request, string) (any, error)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
			if !ok || token == "" {
				w.WriteHeader(401)
				return
			}
			result, err := fn(r, token)
			switch {
			case errors.Is(err, authz.ErrDenied):
				w.WriteHeader(403)
			case errors.Is(err, ErrQuota):
				w.WriteHeader(429)
			case errors.Is(err, ErrStale):
				w.WriteHeader(409)
			case errors.Is(err, isle.ErrInvalid), errors.Is(err, isle.ErrUnsupported):
				w.WriteHeader(400)
			case err != nil:
				w.WriteHeader(503)
			default:
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(result)
			}
		})
	}
	serve("POST /v1/leases", func(r *http.Request, t string) (any, error) {
		return s.Apply(r.Context(), t, r.Header.Get("Idempotency-Key"))
	})
	serve("GET /v1/leases/{id}", func(r *http.Request, t string) (any, error) { return s.Get(r.Context(), t, r.PathValue("id")) })
	serve("DELETE /v1/leases/{id}", func(r *http.Request, t string) (any, error) { return nil, s.Stop(r.Context(), t, r.PathValue("id")) })
	serve("POST /v1/leases/{id}/exec", func(r *http.Request, t string) (any, error) {
		var in struct{ Command string }
		if json.NewDecoder(http.MaxBytesReader(nil, r.Body, 16384)).Decode(&in) != nil || in.Command == "" {
			return nil, isle.ErrInvalid
		}
		return s.Exec(r.Context(), t, r.PathValue("id"), in.Command)
	})
	return mux
}
