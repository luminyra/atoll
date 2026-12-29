// Package http implements atoll's inbound HTTP port: the tenant REST API and
// the browser preview reverse proxy, delegating to application commands and
// pure Queries.
package http

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"uuid"

	"github.com/luminyra/atoll/internal/application/sandboxes"
	"github.com/luminyra/atoll/internal/domain/sandbox"
	"github.com/luminyra/errs"
	"github.com/luminyra/trans"
)

// maxRequest bounds the JSON a request may send.
const maxRequest = 256 << 10

// idle is how long an answer or a file may make no progress.
const idle = time.Minute

// Endpoint handles one authenticated tenant HTTP route.
type Endpoint func(w http.ResponseWriter, r *http.Request, token string) (any, error)

// written is the sentinel returned by an endpoint that wrote its own response.
var written any = new(int)

// Handler serves the 20 tenant API routes backed by svc's commands and queries.
func Handler(svc *sandboxes.Service) http.Handler {
	mux := http.NewServeMux()
	for pattern, fn := range Endpoints(svc) {
		mux.Handle(pattern, trans.HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
			w.Header().Set("Cache-Control", "no-store")
			token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
			if !ok || token == "" {
				return errs.New("no bearer token", trans.Status(trans.Unauthenticated))
			}
			for _, name := range []string{"id", "cid", "pid"} {
				if err := pathID(r, name); err != nil {
					return Problem(err)
				}
			}
			result, err := fn(w, r, token)
			if err != nil {
				return Problem(err)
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

// Endpoints returns the 20 route patterns and handlers of the tenant API.
func Endpoints(svc *sandboxes.Service) map[string]Endpoint {
	q := svc.Queries()
	return map[string]Endpoint{
		"GET /v1/templates": func(_ http.ResponseWriter, r *http.Request, t string) (any, error) {
			list, err := q.Offers(r.Context(), t)
			return map[string]any{"templates": list}, err
		},
		"POST /v1/leases": func(w http.ResponseWriter, r *http.Request, t string) (any, error) {
			var in sandbox.Order
			if err := decode(r, &in); err != nil {
				return nil, err
			}
			return svc.Apply(r.Context(), t, r.Header.Get("Idempotency-Key"), in)
		},
		"GET /v1/leases": func(_ http.ResponseWriter, r *http.Request, t string) (any, error) {
			switch r.URL.Query().Get("active") {
			case "true":
				list, err := q.ListFiltered(r.Context(), t, true)
				return map[string]any{"leases": list, "active_only": true}, err
			case "", "false":
			default:
				return nil, sandbox.Refuse(sandbox.ErrInvalid, "active must be true or false")
			}
			list, err := q.List(r.Context(), t)
			return map[string]any{"leases": list}, err
		},
		"GET /v1/leases/{id}": func(w http.ResponseWriter, r *http.Request, t string) (any, error) {
			wait, err := waitOf(w, r)
			if err != nil {
				return nil, err
			}
			return q.Await(r.Context(), t, r.PathValue("id"), wait)
		},
		"GET /v1/leases/{id}/stats": func(_ http.ResponseWriter, r *http.Request, t string) (any, error) {
			return q.Stats(r.Context(), t, r.PathValue("id"))
		},
		"DELETE /v1/leases/{id}": func(_ http.ResponseWriter, r *http.Request, t string) (any, error) {
			return nil, svc.Stop(r.Context(), t, r.PathValue("id"))
		},
		"POST /v1/leases/{id}/extend": func(w http.ResponseWriter, r *http.Request, t string) (any, error) {
			var in struct {
				TTLSeconds int64 `json:"ttl_seconds"`
			}
			if err := decode(r, &in); err != nil {
				return nil, err
			}
			if in.TTLSeconds < 0 || in.TTLSeconds > 86400 {
				in.TTLSeconds = 0
			}
			return svc.Extend(r.Context(), t, r.PathValue("id"), time.Duration(in.TTLSeconds)*time.Second)
		},
		"POST /v1/leases/{id}/commands": func(w http.ResponseWriter, r *http.Request, t string) (any, error) {
			var in sandbox.Run
			if err := decode(r, &in); err != nil {
				return nil, err
			}
			return svc.Start(r.Context(), t, r.PathValue("id"), r.Header.Get("Idempotency-Key"), in)
		},
		"GET /v1/leases/{id}/commands": func(_ http.ResponseWriter, r *http.Request, t string) (any, error) {
			list, err := q.Commands(r.Context(), t, r.PathValue("id"))
			return map[string]any{"commands": list}, err
		},
		"GET /v1/leases/{id}/commands/{cid}": func(w http.ResponseWriter, r *http.Request, t string) (any, error) {
			wait, err := waitOf(w, r)
			if err != nil {
				return nil, err
			}
			return q.Command(r.Context(), t, r.PathValue("id"), r.PathValue("cid"), wait)
		},
		"GET /v1/leases/{id}/commands/{cid}/output": func(w http.ResponseWriter, r *http.Request, t string) (any, error) {
			wait, err := waitOf(w, r)
			if err != nil {
				return nil, err
			}
			var cursor int64
			if raw := r.URL.Query().Get("cursor"); raw != "" {
				if cursor, err = strconv.ParseInt(raw, 10, 64); err != nil {
					return nil, sandbox.Refuse(sandbox.ErrInvalid, "cursor must be a number")
				}
			}
			return q.Output(r.Context(), t, r.PathValue("id"), r.PathValue("cid"), cursor, wait)
		},
		"POST /v1/leases/{id}/commands/{cid}/cancel": func(_ http.ResponseWriter, r *http.Request, t string) (any, error) {
			return svc.Cancel(r.Context(), t, r.PathValue("id"), r.PathValue("cid"))
		},
		"PUT /v1/leases/{id}/files": func(w http.ResponseWriter, r *http.Request, t string) (any, error) {
			limits := svc.Limits()
			if r.ContentLength > limits.FileBytes {
				return nil, limits.TooLargeError()
			}
			p := progress{http.NewResponseController(w)}
			return nil, svc.Upload(r.Context(), t, r.PathValue("id"), r.URL.Query().Get("path"), p.reader(r.Body))
		},
		"GET /v1/leases/{id}/files": func(w http.ResponseWriter, r *http.Request, t string) (any, error) {
			body, err := q.Download(r.Context(), t, r.PathValue("id"), r.URL.Query().Get("path"))
			if err != nil {
				return nil, err
			}
			defer body.Close()
			p := progress{http.NewResponseController(w)}
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Content-Disposition", "attachment")
			if _, err := io.Copy(w, p.reader(body)); err != nil {
				panic(http.ErrAbortHandler)
			}
			return written, nil
		},
		"DELETE /v1/leases/{id}/files": func(_ http.ResponseWriter, r *http.Request, t string) (any, error) {
			return nil, svc.Remove(r.Context(), t, r.PathValue("id"), r.URL.Query().Get("path"))
		},
		"GET /v1/leases/{id}/files/list": func(_ http.ResponseWriter, r *http.Request, t string) (any, error) {
			list, err := q.Files(r.Context(), t, r.PathValue("id"), r.URL.Query().Get("dir"))
			return map[string]any{"files": list}, err
		},
		"GET /v1/leases/{id}/files/real": func(_ http.ResponseWriter, r *http.Request, t string) (any, error) {
			p, err := q.RealPath(r.Context(), t, r.PathValue("id"), r.URL.Query().Get("path"))
			return map[string]string{"path": p}, err
		},
		"POST /v1/leases/{id}/previews": func(w http.ResponseWriter, r *http.Request, t string) (any, error) {
			var in struct {
				Port       int   `json:"port"`
				TTLSeconds int64 `json:"ttl_seconds"`
			}
			if err := decode(r, &in); err != nil {
				return nil, err
			}
			if in.TTLSeconds < 0 || in.TTLSeconds > 86400 {
				in.TTLSeconds = -1
			}
			created, err := svc.Preview(r.Context(), t, r.PathValue("id"), in.Port, time.Duration(in.TTLSeconds)*time.Second)
			if err != nil {
				return nil, err
			}
			return map[string]any{
				"id":         created.ID,
				"port":       created.Port,
				"url":        created.URL,
				"created_at": created.Created,
				"expires_at": created.Expires,
				"mode":       svc.PreviewMode(),
			}, nil
		},
		"GET /v1/leases/{id}/previews": func(_ http.ResponseWriter, r *http.Request, t string) (any, error) {
			list, err := q.Previews(r.Context(), t, r.PathValue("id"))
			if list == nil {
				list = []sandbox.Preview{}
			}
			return map[string]any{"previews": list, "mode": svc.PreviewMode()}, err
		},
		"DELETE /v1/leases/{id}/previews/{pid}": func(_ http.ResponseWriter, r *http.Request, t string) (any, error) {
			return nil, svc.ClosePreview(r.Context(), t, r.PathValue("id"), r.PathValue("pid"))
		},
	}
}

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
	p.extend(idle)
	return n, err
}

func waitOf(w http.ResponseWriter, r *http.Request) (time.Duration, error) {
	q := r.URL.Query().Get("wait")
	if q == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(q)
	if err != nil {
		return 0, sandbox.Refuse(sandbox.ErrInvalid, "wait must be a duration such as 30s")
	}
	progress{http.NewResponseController(w)}.extend(sandbox.MaxWait + idle)
	return d, nil
}

func decode(r *http.Request, dst any) error {
	body := trans.JSONBody{MaxBytes: maxRequest, DisallowUnknownFields: true}
	if body.Decode(r.Body, dst) != nil {
		return sandbox.Refuse(sandbox.ErrInvalid, "the body must be one JSON object of the documented fields")
	}
	return nil
}

func pathID(r *http.Request, name string) error {
	id := r.PathValue(name)
	if id == "" {
		return nil
	}
	if u, err := uuid.Parse(id); err != nil || u.String() != id {
		return sandbox.Refuse(sandbox.ErrInvalid, "malformed ID")
	}
	return nil
}

// Problem wraps err with its transport status code and caller-safe public message.
func Problem(err error) error {
	code := CodeOf(err)
	text := http.StatusText(code.HTTPStatus())
	if msg, ok := sandbox.RefusalText(err); ok {
		text = msg
	}
	return errs.Wrap(err, http.StatusText(code.HTTPStatus()), trans.Status(code), errs.Public.Attr(text))
}

// CodeOf maps domain errors to transport status codes.
func CodeOf(err error) trans.Code {
	switch {
	case errors.Is(err, sandbox.ErrUnauthenticated):
		return trans.Unauthenticated
	case errors.Is(err, sandbox.ErrDenied):
		return trans.PermissionDenied
	case errors.Is(err, sandbox.ErrQuota), errors.Is(err, sandbox.ErrRateLimited):
		return trans.ResourceExhausted
	case errors.Is(err, sandbox.ErrStale), errors.Is(err, sandbox.ErrConflict):
		return trans.Aborted
	case errors.Is(err, sandbox.ErrInvalid), errors.Is(err, sandbox.ErrUnsupported):
		return trans.InvalidArgument
	case errors.Is(err, sandbox.ErrMissing):
		return trans.NotFound
	default:
		return trans.Unavailable
	}
}
