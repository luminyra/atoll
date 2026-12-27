package atoll

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"uuid"

	"github.com/luminyra/errs"
	"github.com/luminyra/isle"
	"github.com/luminyra/trans"
	"github.com/luminyra/ward/authz"
)

// maxRequest bounds the JSON a request may send.
const maxRequest = 256 << 10

// idle is how long an answer or a file may make no progress. The server's own
// timeouts, set for short requests, give way to it.
const idle = time.Minute

type endpoint func(w http.ResponseWriter, r *http.Request, token string) (any, error)

// Handler serves the tenant API. Errors are application/problem+json
// responses with the status codes below; a panic in a handler becomes a 500
// problem. An answer of nil is 204.
func (s *Service) Handler() http.Handler {
	mux := http.NewServeMux()
	for pattern, fn := range s.endpoints() {
		mux.Handle(pattern, trans.HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
			w.Header().Set("Cache-Control", "no-store")
			token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
			if !ok || token == "" {
				return errs.New("no bearer token", trans.Status(trans.Unauthenticated))
			}
			for _, name := range []string{"id", "cid", "pid"} {
				if err := pathID(r, name); err != nil {
					return problem(err)
				}
			}
			result, err := fn(w, r, token)
			if err != nil {
				return problem(err)
			}
			switch result {
			case written:
				return nil
			case nil:
				w.WriteHeader(http.StatusNoContent)
				return nil
			}
			w.Header().Set("Content-Type", "application/json")
			return json.NewEncoder(w).Encode(result)
		}))
	}
	return trans.Chain(mux, trans.Recover(nil))
}

// written is the result of an endpoint that wrote its answer itself.
var written any = new(int)

// endpoints is the whole tenant API. Each goes through a use case that
// authenticates the token, and through own or live for a lease of the path.
func (s *Service) endpoints() map[string]endpoint {
	return map[string]endpoint{
		"GET /v1/templates": func(_ http.ResponseWriter, r *http.Request, t string) (any, error) {
			list, err := s.Offers(r.Context(), t)
			return map[string]any{"templates": list}, err
		},
		"POST /v1/leases": func(w http.ResponseWriter, r *http.Request, t string) (any, error) {
			var in Order
			if err := decode(w, r, &in); err != nil {
				return nil, err
			}
			return s.Apply(r.Context(), t, r.Header.Get("Idempotency-Key"), in)
		},
		"GET /v1/leases": func(_ http.ResponseWriter, r *http.Request, t string) (any, error) {
			switch r.URL.Query().Get("active") {
			case "true":
				list, err := s.cmd().list.Handle(r.Context(), listLeases{Token: t, Active: true})
				return map[string]any{"leases": list, "active_only": true}, err
			case "", "false":
			default:
				return nil, refuse(isle.ErrInvalid, "active must be true or false")
			}
			list, err := s.List(r.Context(), t)
			return map[string]any{"leases": list}, err
		},
		"GET /v1/leases/{id}": func(w http.ResponseWriter, r *http.Request, t string) (any, error) {
			wait, err := waitOf(w, r)
			if err != nil {
				return nil, err
			}
			return s.Await(r.Context(), t, r.PathValue("id"), wait)
		},
		"GET /v1/leases/{id}/stats": func(_ http.ResponseWriter, r *http.Request, t string) (any, error) {
			return s.Stats(r.Context(), t, r.PathValue("id"))
		},
		"DELETE /v1/leases/{id}": func(_ http.ResponseWriter, r *http.Request, t string) (any, error) {
			return nil, s.Stop(r.Context(), t, r.PathValue("id"))
		},
		"POST /v1/leases/{id}/extend": func(w http.ResponseWriter, r *http.Request, t string) (any, error) {
			var in struct {
				TTLSeconds int64 `json:"ttl_seconds"`
			}
			if err := decode(w, r, &in); err != nil {
				return nil, err
			}
			if in.TTLSeconds < 0 || in.TTLSeconds > 86400 {
				in.TTLSeconds = 0
			}
			return s.Extend(r.Context(), t, r.PathValue("id"), time.Duration(in.TTLSeconds)*time.Second)
		},
		"POST /v1/leases/{id}/commands": func(w http.ResponseWriter, r *http.Request, t string) (any, error) {
			var in Run
			if err := decode(w, r, &in); err != nil {
				return nil, err
			}
			return s.Start(r.Context(), t, r.PathValue("id"), r.Header.Get("Idempotency-Key"), in)
		},
		"GET /v1/leases/{id}/commands": func(_ http.ResponseWriter, r *http.Request, t string) (any, error) {
			list, err := s.Commands(r.Context(), t, r.PathValue("id"))
			return map[string]any{"commands": list}, err
		},
		"GET /v1/leases/{id}/commands/{cid}": func(w http.ResponseWriter, r *http.Request, t string) (any, error) {
			wait, err := waitOf(w, r)
			if err != nil {
				return nil, err
			}
			return s.Command(r.Context(), t, r.PathValue("id"), r.PathValue("cid"), wait)
		},
		"GET /v1/leases/{id}/commands/{cid}/output": func(w http.ResponseWriter, r *http.Request, t string) (any, error) {
			wait, err := waitOf(w, r)
			if err != nil {
				return nil, err
			}
			var cursor int64
			if q := r.URL.Query().Get("cursor"); q != "" {
				if cursor, err = strconv.ParseInt(q, 10, 64); err != nil {
					return nil, refuse(isle.ErrInvalid, "cursor must be a number")
				}
			}
			return s.Output(r.Context(), t, r.PathValue("id"), r.PathValue("cid"), cursor, wait)
		},
		"POST /v1/leases/{id}/commands/{cid}/cancel": func(_ http.ResponseWriter, r *http.Request, t string) (any, error) {
			return s.Cancel(r.Context(), t, r.PathValue("id"), r.PathValue("cid"))
		},
		"PUT /v1/leases/{id}/files": func(w http.ResponseWriter, r *http.Request, t string) (any, error) {
			if r.ContentLength > s.c.Limits.FileBytes {
				return nil, s.tooLarge()
			}
			p := progress{http.NewResponseController(w)}
			return nil, s.Upload(r.Context(), t, r.PathValue("id"), r.URL.Query().Get("path"), p.reader(r.Body))
		},
		"GET /v1/leases/{id}/files": func(w http.ResponseWriter, r *http.Request, t string) (any, error) {
			body, err := s.Download(r.Context(), t, r.PathValue("id"), r.URL.Query().Get("path"))
			if err != nil {
				return nil, err
			}
			defer body.Close()
			p := progress{http.NewResponseController(w)}
			// The content is the sandbox's: a browser must not run it here.
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Content-Disposition", "attachment")
			if _, err := io.Copy(w, p.reader(body)); err != nil {
				// The status is sent; only a broken connection says that the
				// file is not whole.
				panic(http.ErrAbortHandler)
			}
			return written, nil
		},
		"DELETE /v1/leases/{id}/files": func(_ http.ResponseWriter, r *http.Request, t string) (any, error) {
			return nil, s.Remove(r.Context(), t, r.PathValue("id"), r.URL.Query().Get("path"))
		},
		"GET /v1/leases/{id}/files/list": func(_ http.ResponseWriter, r *http.Request, t string) (any, error) {
			list, err := s.Files(r.Context(), t, r.PathValue("id"), r.URL.Query().Get("dir"))
			return map[string]any{"files": list}, err
		},
		"GET /v1/leases/{id}/files/real": func(_ http.ResponseWriter, r *http.Request, t string) (any, error) {
			p, err := s.RealPath(r.Context(), t, r.PathValue("id"), r.URL.Query().Get("path"))
			return map[string]string{"path": p}, err
		},
		"POST /v1/leases/{id}/previews": func(w http.ResponseWriter, r *http.Request, t string) (any, error) {
			var in struct {
				Port       int   `json:"port"`
				TTLSeconds int64 `json:"ttl_seconds"`
			}
			if err := decode(w, r, &in); err != nil {
				return nil, err
			}
			if in.TTLSeconds < 0 || in.TTLSeconds > 86400 {
				in.TTLSeconds = -1
			}
			return s.Preview(r.Context(), t, r.PathValue("id"), in.Port, time.Duration(in.TTLSeconds)*time.Second)
		},
		"GET /v1/leases/{id}/previews": func(_ http.ResponseWriter, r *http.Request, t string) (any, error) {
			list, err := s.Previews(r.Context(), t, r.PathValue("id"))
			return map[string]any{"previews": list}, err
		},
		"DELETE /v1/leases/{id}/previews/{pid}": func(_ http.ResponseWriter, r *http.Request, t string) (any, error) {
			return nil, s.ClosePreview(r.Context(), t, r.PathValue("id"), r.PathValue("pid"))
		},
	}
}

// progress moves the deadlines of a connection as bytes pass. It ignores
// connections without deadlines, as in tests.
type progress struct{ c *http.ResponseController }

func (p progress) extend(d time.Duration) {
	_ = p.c.SetReadDeadline(time.Now().Add(d))
	_ = p.c.SetWriteDeadline(time.Now().Add(d))
}

func (p progress) reader(r io.Reader) io.Reader { return progressReader{p, r} }

type progressReader struct {
	progress
	r io.Reader
}

func (p progressReader) Read(b []byte) (int, error) {
	p.extend(idle)
	n, err := p.r.Read(b)
	// The write, or the backend's answer, that follows has as long again.
	p.extend(idle)
	return n, err
}

// waitOf reads the time a request is ready to wait, such as wait=30s, and
// lets its connection last that long.
func waitOf(w http.ResponseWriter, r *http.Request) (time.Duration, error) {
	q := r.URL.Query().Get("wait")
	if q == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(q)
	if err != nil {
		return 0, refuse(isle.ErrInvalid, "wait must be a duration such as 30s")
	}
	progress{http.NewResponseController(w)}.extend(maxWait + idle)
	return d, nil
}

// decode reads the JSON of a request, which must have no unknown fields. A
// client that misspells one should hear of it.
func decode(w http.ResponseWriter, r *http.Request, dst any) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRequest))
	dec.DisallowUnknownFields()
	if dec.Decode(dst) != nil || dec.Decode(new(any)) != io.EOF {
		return refuse(isle.ErrInvalid, "the body must be one JSON object of the documented fields")
	}
	return nil
}

// pathID checks an ID of the path, which must be a UUID in its canonical
// form, so that a malformed one is a bad request rather than a database
// error.
func pathID(r *http.Request, name string) error {
	id := r.PathValue(name)
	if id == "" {
		return nil
	}
	if u, err := uuid.Parse(id); err != nil || u.String() != id {
		return refuse(isle.ErrInvalid, "malformed ID")
	}
	return nil
}

// problem gives err the code of its answer. The public message is atoll's
// own word on a refusal, or else the status's text: nothing of err itself,
// which stays in the chain for the log.
func problem(err error) error {
	code := codeOf(err)
	text := http.StatusText(code.HTTPStatus())
	if r, ok := errors.AsType[*refusal](err); ok {
		text = r.text
	}
	return errs.Wrap(err, http.StatusText(code.HTTPStatus()), trans.Status(code), errs.Public.Attr(text))
}

func codeOf(err error) trans.Code {
	switch {
	case errors.Is(err, ErrUnauthenticated):
		return trans.Unauthenticated
	case errors.Is(err, ErrDenied):
		return trans.PermissionDenied
	case errors.Is(err, ErrQuota), errors.Is(err, authz.ErrRateLimited):
		return trans.ResourceExhausted
	case errors.Is(err, ErrStale), errors.Is(err, ErrConflict):
		return trans.Aborted
	case errors.Is(err, isle.ErrInvalid), errors.Is(err, isle.ErrUnsupported):
		return trans.InvalidArgument
	case errors.Is(err, isle.ErrMissing):
		return trans.NotFound
	default:
		return trans.Unavailable
	}
}
