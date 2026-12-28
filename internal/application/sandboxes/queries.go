package sandboxes

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/luminyra/atoll/internal/domain/sandbox"
)

// Queries implements all read operations directly (pure CQS — no writ.Query).
// Tenant reads validate inputs first and verify caller tokens through the
// Identity port without opening write transactions.
type Queries struct {
	s *Service
}

// Offers returns the templates that the caller of token may use now.
func (q *Queries) Offers(ctx context.Context, token string) ([]sandbox.Offer, error) {
	c, err := q.s.authenticateCaller(ctx, token, false)
	if err != nil {
		return nil, err
	}
	rows, err := q.s.c.Store.ListOffers(ctx, c)
	if err != nil {
		return nil, err
	}
	caps, err := q.s.c.Provider.Capabilities(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]sandbox.Offer, 0, len(rows))
	for _, v := range rows {
		if templateCompatibility(q.s.c.Provider, caps, v) == nil {
			out = append(out, v.ToOffer())
		}
	}
	return out, nil
}

// Get returns the lease id of the caller of token.
func (q *Queries) Get(ctx context.Context, token, id string) (sandbox.Lease, error) {
	return q.Await(ctx, token, id, 0)
}

// Await returns the lease id once it is no longer queued or starting, or wait
// (at most 30s) elapses.
func (q *Queries) Await(ctx context.Context, token, id string, wait time.Duration) (sandbox.Lease, error) {
	c, err := q.s.authenticateCaller(ctx, token, false)
	if err != nil {
		return sandbox.Lease{}, err
	}
	ctx = withCaller(ctx, c)
	deadline := time.Now().Add(min(wait, sandbox.MaxWait))
	for pause := 100 * time.Millisecond; ; pause = min(pause*3/2, time.Second) {
		// Asked for before the state, or its end could be missed.
		done := q.s.Dispatched(id)
		l, err := q.s.own(ctx, id)
		out := l.Public()
		left := time.Until(deadline)
		if err != nil || out.State != "queued" && out.State != "starting" || left <= 0 {
			return out, err
		}
		select {
		case <-ctx.Done():
			return sandbox.Lease{}, ctx.Err()
		case <-done:
		case <-time.After(min(pause, left)):
		}
	}
}

// Stats reports one workload sample for a running lease of the caller.
func (q *Queries) Stats(ctx context.Context, token, id string) (sandbox.Stats, error) {
	c, err := q.s.authenticateCaller(ctx, token, false)
	if err != nil {
		return sandbox.Stats{}, err
	}
	ctx = withCaller(ctx, c)
	// Polling metrics must not update last_used_at or wait out a network hold.
	l, err := q.s.own(ctx, id)
	if err != nil {
		return sandbox.Stats{}, err
	}
	if !l.Usable(time.Now()) || l.ExternalID == "" {
		return sandbox.Stats{}, sandbox.ErrStale
	}
	if !q.s.c.Provider.SupportsStats() {
		return sandbox.Stats{}, sandbox.Refuse(sandbox.ErrUnsupported, "container stats unavailable on this backend")
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	x, err := q.s.c.Provider.Get(ctx, l.ExternalID)
	if errors.Is(err, sandbox.ErrMissing) {
		return sandbox.Stats{}, sandbox.ErrStale
	}
	if err != nil {
		return sandbox.Stats{}, err
	}
	if x.Request != l.ID || x.ID != l.ExternalID || x.State != sandbox.StateRunning {
		return sandbox.Stats{}, sandbox.ErrStale
	}
	out, err := q.s.c.Provider.Stats(ctx, x.ID)
	if errors.Is(err, sandbox.ErrMissing) {
		return sandbox.Stats{}, sandbox.ErrStale
	}
	if err != nil {
		return sandbox.Stats{}, err
	}
	// Docker collects two readings. A stop may race the second one.
	current, err := q.s.own(ctx, id)
	if err != nil {
		return sandbox.Stats{}, err
	}
	if !current.Usable(time.Now()) || current.ExternalID != x.ID {
		return sandbox.Stats{}, sandbox.ErrStale
	}
	return out, nil
}

// List returns the latest leases of the caller of token, ended ones too.
func (q *Queries) List(ctx context.Context, token string) ([]sandbox.Lease, error) {
	return q.ListFiltered(ctx, token, false)
}

// ListFiltered returns the latest leases of the caller of token, optionally
// filtered to active leases only.
func (q *Queries) ListFiltered(ctx context.Context, token string, activeOnly bool) ([]sandbox.Lease, error) {
	c, err := q.s.authenticateCaller(ctx, token, false)
	if err != nil {
		return nil, err
	}
	rows, err := q.s.c.Store.ListCallerLeases(ctx, c, q.s.backend, activeOnly, sandbox.MaxList)
	if err != nil {
		return nil, err
	}
	out := make([]sandbox.Lease, len(rows))
	for i, l := range rows {
		out[i] = l.Public()
	}
	return out, nil
}

// Command returns a command of the caller's sandbox, waiting up to wait (at
// most 30s) for it to end.
func (q *Queries) Command(ctx context.Context, token, lease, id string, wait time.Duration) (c sandbox.Command, err error) {
	if err := sandbox.ValidateWait(wait); err != nil {
		return sandbox.Command{}, err
	}
	caller, err := q.s.authenticateCaller(ctx, token, false)
	if err != nil {
		return sandbox.Command{}, err
	}
	ctx = withCaller(ctx, caller)
	err = poll(ctx, wait, func() (bool, error) {
		_, c, err = q.s.ownCommand(ctx, lease, id)
		return c.Done(), err
	})
	return c, err
}

// Commands returns the latest commands of the caller's sandbox.
func (q *Queries) Commands(ctx context.Context, token, lease string) ([]sandbox.Command, error) {
	caller, err := q.s.authenticateCaller(ctx, token, false)
	if err != nil {
		return nil, err
	}
	ctx = withCaller(ctx, caller)
	l, err := q.s.own(ctx, lease)
	if err != nil {
		return nil, err
	}
	return q.s.c.Store.ListCommands(ctx, l.ID, sandbox.MaxList)
}

// Output returns what the command printed from cursor on, waiting up to wait
// (at most 30s) for new output.
func (q *Queries) Output(ctx context.Context, token, lease, id string, cursor int64, wait time.Duration) (sandbox.Output, error) {
	if err := sandbox.ValidateCursor(cursor); err != nil {
		return sandbox.Output{}, err
	}
	if err := sandbox.ValidateWait(wait); err != nil {
		return sandbox.Output{}, err
	}
	caller, err := q.s.authenticateCaller(ctx, token, false)
	if err != nil {
		return sandbox.Output{}, err
	}
	ctx = withCaller(ctx, caller)
	out := sandbox.Output{Data: []byte{}, Cursor: cursor}
	err = poll(ctx, wait, func() (bool, error) {
		l, c, err := q.s.ownCommand(ctx, lease, id)
		if err != nil {
			return false, err
		}
		if c.ExternalID == "" {
			out.Done = c.Done()
			return out.Done, nil
		}
		now := time.Now()
		if l.Held(now) {
			return false, nil
		}
		if !l.Usable(now) {
			return false, sandbox.Refuse(sandbox.ErrStale, "the output went with the sandbox")
		}
		remaining := q.s.c.Limits.OutputBytes - cursor
		if remaining <= 0 {
			out.Done = c.Done()
			return out.Done, nil
		}
		b, err := q.s.c.Provider.Output(ctx, l.ExternalID, c.ExternalID, cursor, int(min(remaining, sandbox.Chunk)))
		if err != nil {
			return false, err
		}
		out.Data, out.Cursor = append([]byte{}, b...), cursor+int64(len(b))
		out.Done = c.Done() && (len(b) < sandbox.Chunk || out.Cursor == q.s.c.Limits.OutputBytes)
		return out.Done || len(b) > 0, nil
	})
	return out, err
}

// Download returns the content of a file of the caller's sandbox, capped at
// Limits.FileBytes.
func (q *Queries) Download(ctx context.Context, token, lease, path string) (io.ReadCloser, error) {
	if err := sandbox.ValidatePath(path); err != nil {
		return nil, err
	}
	caller, err := q.s.authenticateCaller(ctx, token, false)
	if err != nil {
		return nil, err
	}
	ctx = withCaller(ctx, caller)
	l, err := q.s.live(ctx, lease)
	if err != nil {
		return nil, err
	}
	body, err := q.s.c.Provider.Download(ctx, l.ExternalID, path)
	if err != nil {
		return nil, err
	}
	return struct {
		io.Reader
		io.Closer
	}{&sandbox.CappedReader{R: body, Left: q.s.c.Limits.FileBytes}, body}, nil
}

// Files returns the entries of a directory in the caller's sandbox.
func (q *Queries) Files(ctx context.Context, token, lease, dir string) ([]sandbox.File, error) {
	if err := sandbox.ValidatePath(dir); err != nil {
		return nil, err
	}
	caller, err := q.s.authenticateCaller(ctx, token, false)
	if err != nil {
		return nil, err
	}
	ctx = withCaller(ctx, caller)
	l, err := q.s.live(ctx, lease)
	if err != nil {
		return nil, err
	}
	list, err := q.s.c.Provider.List(ctx, l.ExternalID, dir)
	if errors.Is(err, sandbox.ErrTooLarge) {
		return nil, sandbox.Refuse(sandbox.ErrInvalid, "the directory holds too much to list; run ls or find in the sandbox")
	}
	return list, err
}

// RealPath resolves symlinks for path inside the caller's sandbox.
func (q *Queries) RealPath(ctx context.Context, token, lease, path string) (string, error) {
	if err := sandbox.ValidatePath(path); err != nil {
		return "", err
	}
	caller, err := q.s.authenticateCaller(ctx, token, false)
	if err != nil {
		return "", err
	}
	ctx = withCaller(ctx, caller)
	l, err := q.s.live(ctx, lease)
	if err != nil {
		return "", err
	}
	out, err := q.s.c.Provider.Exec(ctx, l.ExternalID, sandbox.Resolver(path))
	if failed, ok := errors.AsType[*sandbox.CommandError](err); ok {
		if failed.Exit == sandbox.LeadsNowhere {
			return "", sandbox.Refuse(sandbox.ErrMissing, "the path leads through a link to nowhere")
		}
		return "", sandbox.Refuse(sandbox.ErrInvalid, "the sandbox cannot tell where the path leads; its image needs readlink")
	}
	if err != nil {
		return "", err
	}
	if !sandbox.ValidPath(out) {
		return "", sandbox.Refuse(sandbox.ErrInvalid, "the path leads to one that is not valid")
	}
	return out, nil
}

// Previews returns the open previews of the caller's sandbox, without URLs.
func (q *Queries) Previews(ctx context.Context, token, lease string) ([]sandbox.Preview, error) {
	caller, err := q.s.authenticateCaller(ctx, token, false)
	if err != nil {
		return nil, err
	}
	ctx = withCaller(ctx, caller)
	l, err := q.s.own(ctx, lease)
	if err != nil {
		return nil, err
	}
	return q.s.c.Store.ListPreviews(ctx, l.ID)
}

// Visit looks up the preview opened by secret and its owning lease.
func (q *Queries) Visit(ctx context.Context, id, secret string) (sandbox.Visited, error) {
	return q.s.c.Store.VisitPreview(ctx, id, sandbox.Digest(id, secret), q.s.backend)
}

// PreviewRoute resolves the backend route for a sandbox preview port.
func (q *Queries) PreviewRoute(ctx context.Context, externalID string, port int) (Route, error) {
	return q.s.c.Provider.Port(ctx, externalID, port)
}

// Templates lists every template with its versions (operator read).
func (q *Queries) Templates(ctx context.Context) ([]sandbox.Template, error) {
	return q.s.c.Store.ListTemplates(ctx)
}

// Leases lists active leases matching f (operator read).
func (q *Queries) Leases(ctx context.Context, f sandbox.LeaseFilter) ([]sandbox.ActiveLease, error) {
	if err := f.Validate(); err != nil {
		return nil, err
	}
	return q.s.c.Store.ListActiveLeases(ctx, q.s.backend, f)
}

// Review lists unresolved creation attempts (operator read).
func (q *Queries) Review(ctx context.Context) ([]sandbox.Unresolved, error) {
	return q.s.c.Store.ListUnresolvedLeases(ctx, q.s.backend, sandbox.ReviewThreshold)
}

// Callers returns active or quota-holding caller IDs for app (operator read).
func (q *Queries) Callers(ctx context.Context, app string) ([]string, error) {
	return q.s.c.Store.ListCallers(ctx, app, sandbox.Caller{App: app}.Tenant())
}

// Holdings returns the active lease count and custom quota flag for a caller.
func (q *Queries) Holdings(ctx context.Context, app, id string) (sandbox.Holdings, error) {
	return q.s.c.Store.CallerHoldings(ctx, app, id, sandbox.Caller{App: app, ID: id}.Tenant())
}

// Admits returns nil when atoll would admit a lease that fits, else why not.
func (q *Queries) Admits(ctx context.Context) error {
	return q.s.open(ctx)
}

// FreeDisk returns the latest free disk reading in MiB, if fresh.
func (q *Queries) FreeDisk(ctx context.Context) (mib int64, known bool, err error) {
	return q.s.c.Store.FreeDisk(ctx, q.s.backend, 3*q.s.c.Disk.Interval.Seconds())
}

// Counts returns active lease counts by state for metrics.
func (q *Queries) Counts(ctx context.Context) (sandbox.Counts, error) {
	return q.s.c.Store.LeaseCounts(ctx, q.s.backend)
}
