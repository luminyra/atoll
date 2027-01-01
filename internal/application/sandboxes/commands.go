package sandboxes

import (
	"context"
	"errors"
	"slices"

	"github.com/luminyra/atoll/internal/domain/sandbox"
	"github.com/luminyra/writ"
)

// Every write use case and state transition is a writ.Command built once with
// its middleware layers:
//
//   - Use cases: Config.Layers, writ.Log (with RefusedWhen(sandbox.IsRefusal)),
//     then writ.Validate, authenticate (for tenant API), and transaction
//     (where the whole write runs in one DB transaction).
//   - Transitions: Config.Layers only, plus transaction where transactional.
//
// Reads are NOT writ commands or writ queries — they live as direct methods on
// Queries in queries.go.
type commands struct {
	// Write use cases (24).
	apply         writ.Command[applyLease, sandbox.Lease]
	extend        writ.Command[extendLease, sandbox.Lease]
	stop          writ.Command[stopLease, struct{}]
	start         writ.Command[startCommand, sandbox.Command]
	cancel        writ.Command[cancelCommand, sandbox.Command]
	upload        writ.Command[uploadFile, struct{}]
	remove        writ.Command[removeFile, struct{}]
	preview       writ.Command[createPreview, sandbox.Preview]
	closePreview  writ.Command[closePreview, struct{}]
	attach        writ.Command[attachSession, sandbox.OpenedSession]
	record        writ.Command[recordResult, struct{}]
	reconcile     writ.Command[reconcileLease, struct{}]
	watch         writ.Command[watchCommand, struct{}]
	readDisk      writ.Command[readDisk, struct{}]
	bind          writ.Command[bindController, struct{}]
	resolveAbsent writ.Command[resolveAbsent, struct{}]
	publish       writ.Command[publishTemplate, int]
	rollback      writ.Command[rollbackTemplate, struct{}]
	disable       writ.Command[disableTemplate, struct{}]
	revoke        writ.Command[revokeVersion, int]
	stopLeases    writ.Command[stopLeases, int]
	deleteCaller  writ.Command[deleteCaller, struct{}]
	setQuota      writ.Command[setQuota, struct{}]
	verify        writ.Command[verifyBackend, sandbox.Verification]

	// State transitions (15).
	expire        writ.Command[expireLease, sandbox.LeaseRecord]
	retire        writ.Command[retireLease, struct{}]
	claim         writ.Command[claimLease, bool]
	abandon       writ.Command[abandonLease, struct{}]
	observe       writ.Command[observeLease, struct{}]
	deferLookup   writ.Command[deferLookup, struct{}]
	distrust      writ.Command[distrustLease, struct{}]
	markMissing   writ.Command[markMissing, struct{}]
	release       writ.Command[releaseLease, struct{}]
	confirmAbsent writ.Command[confirmAbsent, struct{}]
	prolong       writ.Command[prolongLease, sandbox.Lease]
	reserve       writ.Command[reserveCommand, reserved]
	dispatch      writ.Command[dispatchCommand, sandbox.Command]
	settle        writ.Command[settleCommand, sandbox.Command]
	openPreview   writ.Command[openPreview, sandbox.Preview]
}

func (s *Service) cmd() *commands {
	s.once.Do(s.build)
	return &s.cases
}

func (s *Service) build() {
	log := writ.Log(nil, writ.RefusedWhen(sandbox.IsRefusal))
	useCase := func(extra ...writ.Layer) []writ.Layer {
		return append(append(slices.Clone(s.c.Layers), log), extra...)
	}
	transition := func(extra ...writ.Layer) []writ.Layer {
		return append(slices.Clone(s.c.Layers), extra...)
	}
	validate := writ.Validate()
	tx := s.txLayer()
	known, builder := s.AuthenticateMiddleware(false), s.AuthenticateMiddleware(true)

	s.cases = commands{
		// Write use cases (24).
		apply:         writ.NewCommand("leases.Apply", apply{s}, useCase(validate, builder)...),
		extend:        writ.NewCommand("leases.Extend", extend{s}, useCase(validate, builder)...),
		stop:          writ.NewCommand("leases.Stop", stop{s}, useCase(known)...),
		start:         writ.NewCommand("commands.Start", start{s}, useCase(validate, known)...),
		cancel:        writ.NewCommand("commands.Cancel", cancel{s}, useCase(known)...),
		upload:        writ.NewCommand("files.Upload", upload{s}, useCase(validate, known)...),
		remove:        writ.NewCommand("files.Remove", remove{s}, useCase(validate, known)...),
		preview:       writ.NewCommand("previews.Create", preview{s}, useCase(validate, known)...),
		closePreview:  writ.NewCommand("previews.Close", closer{s}, useCase(known)...),
		attach:        writ.NewCommand("sessions.Attach", attach{s}, useCase()...),
		record:        writ.NewCommand("sessions.Record", record{s}, useCase(validate)...),
		reconcile:     writ.NewCommand("leases.Reconcile", reconcile{s}, useCase()...),
		watch:         writ.NewCommand("commands.Watch", watch{s}, useCase()...),
		readDisk:      writ.NewCommand("backend.ReadDisk", diskReader{s}, useCase()...),
		bind:          writ.NewCommand("controller.Bind", bind{s}, useCase(tx)...),
		resolveAbsent: writ.NewCommand("leases.ResolveAbsent", resolve{s}, useCase(validate)...),
		publish:       writ.NewCommand("templates.Publish", publish{s}, useCase(validate, tx)...),
		rollback:      writ.NewCommand("templates.Rollback", rollback{s}, useCase(tx)...),
		disable:       writ.NewCommand("templates.Disable", disable{s}, useCase(tx)...),
		revoke:        writ.NewCommand("templates.Revoke", revoke{s}, useCase(tx)...),
		stopLeases:    writ.NewCommand("leases.StopMany", stopper{s}, useCase(validate, tx)...),
		deleteCaller:  writ.NewCommand("callers.Delete", callerDeletion{s}, useCase(validate, tx)...),
		setQuota:      writ.NewCommand("quotas.Set", quota{s}, useCase(validate, tx)...),
		verify:        writ.NewCommand("backend.Verify", verify{s}, useCase()...),

		// State transitions (15).
		expire:        writ.NewCommand("leases.Expire", expire{s}, transition()...),
		retire:        writ.NewCommand("leases.Retire", retire{s}, transition()...),
		claim:         writ.NewCommand("leases.Claim", claim{s}, transition()...),
		abandon:       writ.NewCommand("leases.Abandon", abandon{s}, transition()...),
		observe:       writ.NewCommand("leases.Observe", observe{s}, transition()...),
		deferLookup:   writ.NewCommand("leases.DeferLookup", postpone{s}, transition(tx)...),
		distrust:      writ.NewCommand("leases.Distrust", distrust{s}, transition()...),
		markMissing:   writ.NewCommand("leases.MarkMissing", missing{s}, transition()...),
		release:       writ.NewCommand("leases.Release", release{s}, transition(tx)...),
		confirmAbsent: writ.NewCommand("leases.ConfirmAbsent", confirm{s}, transition(tx)...),
		prolong:       writ.NewCommand("leases.Prolong", prolong{s}, transition()...),
		reserve:       writ.NewCommand("commands.Reserve", reserve{s}, transition(tx)...),
		dispatch:      writ.NewCommand("commands.Dispatch", dispatch{s}, transition()...),
		settle:        writ.NewCommand("commands.Settle", settle{s}, transition()...),
		openPreview:   writ.NewCommand("previews.Open", opener{s}, transition(tx)...),
	}
}

func (s *Service) txLayer() writ.Middleware {
	return func(ctx context.Context, _ writ.Call, next func(context.Context) error) error {
		return s.c.Store.Tx(ctx, next)
	}
}

// Bearer is an input that carries the caller's token.
type Bearer interface{ Bearer() string }

type callerKey struct{}

// CallerOf returns the authenticated caller stored in ctx.
func CallerOf(ctx context.Context) sandbox.Caller {
	c, _ := ctx.Value(callerKey{}).(sandbox.Caller)
	return c
}

func callerOf(ctx context.Context) sandbox.Caller { return CallerOf(ctx) }

func withCaller(ctx context.Context, c sandbox.Caller) context.Context {
	return context.WithValue(ctx, callerKey{}, c)
}

func (s *Service) authenticateCaller(ctx context.Context, token string, online bool) (sandbox.Caller, error) {
	if s.c.Identity == nil {
		return sandbox.Caller{}, sandbox.ErrUnauthenticated
	}
	c, err := s.c.Identity.Verify(ctx, token)
	if err != nil {
		return sandbox.Caller{}, err
	}
	if !c.Valid() {
		return sandbox.Caller{}, sandbox.ErrUnauthenticated
	}
	if online {
		now, err := s.c.Identity.Builder(ctx, token)
		if err != nil {
			return sandbox.Caller{}, err
		}
		if now != c {
			return sandbox.Caller{}, sandbox.ErrDenied
		}
	}
	return c, nil
}

// Authenticate returns whom token is of, or ErrUnauthenticated.
func (s *Service) Authenticate(ctx context.Context, token string) (sandbox.Caller, error) {
	return s.authenticateCaller(ctx, token, false)
}

// AuthenticateMiddleware returns a writ.Middleware that verifies the input's
// bearer token (and online builder role when online is true) and stores the
// Caller in ctx.
func (s *Service) AuthenticateMiddleware(online bool) writ.Middleware {
	return func(ctx context.Context, call writ.Call, next func(context.Context) error) error {
		in, ok := call.Input.(Bearer)
		if !ok {
			return errors.New("atoll: " + call.Operation + " has no token")
		}
		c, err := s.authenticateCaller(ctx, in.Bearer(), online)
		if err != nil {
			return err
		}
		return next(withCaller(ctx, c))
	}
}
