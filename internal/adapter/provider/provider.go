// Package provider adapts github.com/luminyra/isle backends to the
// sandboxes.Provider outbound port.
package provider

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/luminyra/atoll/internal/adapter/provider/atomicfile"
	"github.com/luminyra/atoll/internal/adapter/provider/islecompat"
	"github.com/luminyra/atoll/internal/application/sandboxes"
	"github.com/luminyra/atoll/internal/domain/sandbox"
	"github.com/luminyra/isle"
	"github.com/luminyra/isle/opensandbox"
	osbdocker "github.com/luminyra/isle/opensandbox/docker"
)

// Backend is the full isle provider contract required by atoll.
type Backend interface {
	isle.Provider
	isle.Commander
	isle.Files
	isle.Executor
	isle.Extender
	isle.EgressChecker
	isle.Versioner
}

var _ sandboxes.Provider = (*Adapter)(nil)

// Adapter wraps an isle Backend to implement sandboxes.Provider.
type Adapter struct {
	p Backend
}

// New wraps p as a sandboxes.Provider. Returns nil if p is nil.
func New(p Backend) *Adapter {
	if p == nil {
		return nil
	}
	return &Adapter{p: p}
}

func mapErr(err error) error {
	if err == nil {
		return nil
	}
	// A lost acknowledgement or failed rollback takes precedence over the
	// error that originally triggered cleanup. Keep quota reserved until lookup.
	if errors.Is(err, isle.ErrUnknown) {
		return fmt.Errorf("%w: %w", sandbox.ErrUnknown, err)
	}
	if ce, ok := errors.AsType[*isle.CommandError](err); ok {
		return &sandbox.CommandError{Exit: ce.Exit, Stdout: ce.Stdout, Stderr: ce.Stderr}
	}
	switch {
	case errors.Is(err, isle.ErrInvalid):
		return fmt.Errorf("%w: %w", sandbox.ErrInvalid, err)
	case errors.Is(err, isle.ErrMissing):
		return fmt.Errorf("%w: %w", sandbox.ErrMissing, err)
	case errors.Is(err, isle.ErrDenied):
		return fmt.Errorf("%w: %w", sandbox.ErrDenied, err)
	case errors.Is(err, isle.ErrUnsupported):
		return fmt.Errorf("%w: %w", sandbox.ErrUnsupported, err)
	case errors.Is(err, isle.ErrTooLarge):
		return fmt.Errorf("%w: %w", sandbox.ErrTooLarge, err)
	default:
		return err
	}
}

func (a *Adapter) toIsleSpec(s sandbox.Spec) isle.Spec {
	var egress *isle.Egress
	if s.Egress != nil {
		e := isle.Egress{Public: s.Egress.Public, Allow: s.Egress.Allow, Deny: s.Egress.Deny}
		egress = &e
	}
	var creds []isle.Credential
	if len(s.Credentials) > 0 {
		creds = make([]isle.Credential, len(s.Credentials))
		for i, c := range s.Credentials {
			creds[i] = isle.Credential{
				Name: c.Name, Host: c.Host, Methods: c.Methods, Paths: c.Paths, Header: c.Header, Value: c.Value,
			}
		}
	}
	spec := isle.Spec{
		Request: s.Request, Template: s.Template, Image: s.Image,
		CPU: s.CPU, MemoryMiB: s.MemoryMiB, DiskMiB: s.DiskMiB,
		Env: s.Env, Egress: egress, Credentials: creds, Expires: s.Expires,
	}
	switch a.p.(type) {
	case *opensandbox.Provider, *osbdocker.Provider:
		return islecompat.WireSpec(spec)
	default:
		return spec
	}
}

func fromIsleInstance(x isle.Instance) sandbox.Instance {
	return sandbox.Instance{ID: x.ID, Request: x.Request, State: x.State}
}

func (a *Adapter) Capabilities(ctx context.Context) (sandbox.Capabilities, error) {
	c, err := a.p.Capabilities(ctx)
	if err != nil {
		return sandbox.Capabilities{}, mapErr(err)
	}
	return sandbox.Capabilities{
		Isolation: c.Isolation, Network: c.Network, Commands: c.Commands, AutoDelete: c.AutoDelete,
		Background: c.Background, Files: c.Files, Extend: c.Extend, Egress: c.Egress,
		Ports: c.Ports, Credentials: c.Credentials,
	}, nil
}

func (a *Adapter) Create(ctx context.Context, spec sandbox.Spec) (sandbox.Instance, error) {
	x, err := a.p.Create(ctx, a.toIsleSpec(spec))
	return fromIsleInstance(x), mapErr(err)
}

func (a *Adapter) Get(ctx context.Context, id string) (sandbox.Instance, error) {
	x, err := a.p.Get(ctx, id)
	return fromIsleInstance(x), mapErr(err)
}

func (a *Adapter) FindByRequest(ctx context.Context, request string) (sandbox.Instance, error) {
	x, err := a.p.FindByRequest(ctx, request)
	return fromIsleInstance(x), mapErr(err)
}

func (a *Adapter) Delete(ctx context.Context, id string) error {
	return mapErr(a.p.Delete(ctx, id))
}

func (a *Adapter) Start(ctx context.Context, id string, cmd sandbox.CommandSpec) (string, error) {
	out, err := a.p.Start(ctx, id, isle.Command{Line: cmd.Line, Dir: cmd.Dir, Env: cmd.Env, Timeout: cmd.Timeout})
	return out, mapErr(err)
}

func (a *Adapter) Status(ctx context.Context, id, command string) (sandbox.CommandStatus, error) {
	st, err := a.p.Status(ctx, id, command)
	return sandbox.CommandStatus{Running: st.Running, Exit: st.Exit, Started: st.Started, Finished: st.Finished}, mapErr(err)
}

func (a *Adapter) Output(ctx context.Context, id, command string, offset int64, limit int) ([]byte, error) {
	b, err := a.p.Output(ctx, id, command, offset, limit)
	return b, mapErr(err)
}

func (a *Adapter) Cancel(ctx context.Context, id, command string) error {
	return mapErr(a.p.Cancel(ctx, id, command))
}

func (a *Adapter) Upload(ctx context.Context, id, path string, r io.Reader) error {
	if u, ok := a.p.(atomicfile.Uploader); ok {
		return mapErr(u.UploadAtomic(ctx, id, path, r))
	}
	return mapErr(atomicfile.Replace(ctx, id, path, r, a.p.Exec, a.p.Upload))
}

func (a *Adapter) Download(ctx context.Context, id, path string) (io.ReadCloser, error) {
	rc, err := a.p.Download(ctx, id, path)
	return rc, mapErr(err)
}

func (a *Adapter) List(ctx context.Context, id, dir string) ([]sandbox.File, error) {
	list, err := a.p.List(ctx, id, dir)
	if err != nil {
		return nil, mapErr(err)
	}
	out := make([]sandbox.File, len(list))
	for i, f := range list {
		out[i] = sandbox.File{Path: f.Path, Dir: f.Dir, Size: f.Size, Modified: f.Modified}
	}
	return out, nil
}

func (a *Adapter) Remove(ctx context.Context, id, path string) error {
	return mapErr(a.p.Remove(ctx, id, path))
}

func (a *Adapter) Exec(ctx context.Context, id, line string) (string, error) {
	out, err := a.p.Exec(ctx, id, line)
	return out, mapErr(err)
}

func (a *Adapter) Extend(ctx context.Context, id string, expires time.Time) error {
	return mapErr(a.p.Extend(ctx, id, expires))
}

func (a *Adapter) CheckEgress(ctx context.Context, id string, e sandbox.Egress) error {
	return mapErr(a.p.CheckEgress(ctx, id, isle.Egress{Public: e.Public, Allow: e.Allow, Deny: e.Deny}))
}

func (a *Adapter) Version(ctx context.Context) (string, error) {
	v, err := a.p.Version(ctx)
	return v, mapErr(err)
}

func (a *Adapter) BackendID() (string, bool) {
	if id, ok := a.p.(isle.Identifier); ok {
		return id.BackendID(), true
	}
	return "", false
}

func (a *Adapter) SupportsPorts() bool {
	_, ok := a.p.(isle.Porter)
	return ok
}

func (a *Adapter) Port(ctx context.Context, id string, port int) (sandboxes.Route, error) {
	porter, ok := a.p.(isle.Porter)
	if !ok {
		return sandboxes.Route{}, sandbox.ErrUnsupported
	}
	r, err := porter.Port(ctx, id, port)
	if err != nil {
		return sandboxes.Route{}, mapErr(err)
	}
	return sandboxes.Route{URL: r.URL, Header: map[string][]string(r.Header)}, nil
}

func (a *Adapter) SupportsStats() bool {
	_, ok := a.p.(isle.StatsProvider)
	return ok
}

func (a *Adapter) Stats(ctx context.Context, id string) (sandbox.Stats, error) {
	sp, ok := a.p.(isle.StatsProvider)
	if !ok {
		return sandbox.Stats{}, sandbox.ErrUnsupported
	}
	st, err := sp.Stats(ctx, id)
	if err != nil {
		return sandbox.Stats{}, mapErr(err)
	}
	return sandbox.Stats{
		At: st.At, CPU: st.CPU, CPULimit: st.CPULimit, Memory: st.Memory,
		MemoryLimit: st.MemoryLimit, PIDs: st.PIDs, ReadBytes: st.ReadBytes, WriteBytes: st.WriteBytes,
	}, nil
}

func (a *Adapter) SupportsWarm() bool {
	_, ok := a.p.(isle.Warmer)
	return ok
}

func (a *Adapter) Warm(ctx context.Context, list []sandbox.Spare) error {
	w, ok := a.p.(isle.Warmer)
	if !ok {
		return nil
	}
	if list == nil {
		return mapErr(w.Warm(ctx, nil))
	}
	spares := make([]isle.Spare, len(list))
	for i, sp := range list {
		spares[i] = isle.Spare{Spec: a.toIsleSpec(sp.Spec), Count: sp.Count}
	}
	return mapErr(w.Warm(ctx, spares))
}

func (a *Adapter) SupportsReap() bool {
	_, ok := a.p.(isle.Reaper)
	return ok
}

func (a *Adapter) Reap(ctx context.Context) error {
	r, ok := a.p.(isle.Reaper)
	if !ok {
		return nil
	}
	return mapErr(r.Reap(ctx))
}
