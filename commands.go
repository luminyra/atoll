package atoll

import (
	"context"
	"errors"
	"slices"

	"github.com/luminyra/crew"
	"github.com/luminyra/trans"
	"github.com/luminyra/writ"
)

// atoll's use cases are commands and queries of github.com/luminyra/writ,
// each in a file of its own: an input and its handler. The exported
// methods of Service and the HTTP handler call them, so every caller gets
// the same trace, log line and checks. There are two kinds.
//
// The use cases, such as Apply, Stop, Reconcile or ResolveAbsent, are what
// tenants, the reconciler, a Crew gateway and operators ask for. Their
// layers are Config.Layers, such as otelwrit's, then writ.Log, which logs
// what atoll refuses at info level, then, for the tenant API, the input's
// Validate method and the Ward decision for the caller's token. Apply
// admits a lease in one transaction. The others run in none: a provider or
// Crew call must not hold a lock, and the claim of a lease is recorded
// before the provider is asked to create its sandbox.
//
// The transitions, such as Claim, Observe or Release, move one lease from
// one state to the next, as a use case decided after asking the provider.
// Each is one guarded statement, or one transaction, that changes the lease
// only while it is still in the state it was read in, so that a stop, an
// attach or another controller racing it cannot be overwritten. Their
// layers are Config.Layers only; the use case that runs them logs.

// commands are the use cases and transitions, built once with their layers.
type commands struct {
	apply         writ.Command[applyLease, Lease]
	get           writ.Query[getLease, Lease]
	stop          writ.Command[stopLease, struct{}]
	exec          writ.Command[execLease, string]
	attach        writ.Command[attachSession, crew.Opened]
	record        writ.Command[recordResult, struct{}]
	reconcile     writ.Command[reconcileLease, struct{}]
	resolveAbsent writ.Command[resolveAbsent, struct{}]
	bind          writ.Command[bindController, struct{}]

	expire        writ.Command[expireLease, Lease]
	retire        writ.Command[retireLease, struct{}]
	claim         writ.Command[claimLease, bool]
	abandon       writ.Command[abandonLease, struct{}]
	observe       writ.Command[observeLease, struct{}]
	deferLookup   writ.Command[deferLookup, struct{}]
	markMissing   writ.Command[markMissing, struct{}]
	release       writ.Command[releaseLease, struct{}]
	confirmAbsent writ.Command[confirmAbsent, struct{}]
}

// cmd returns the commands, building them on first use.
func (s *Service) cmd() *commands {
	s.once.Do(s.build)
	return &s.commands
}

func (s *Service) build() {
	log := writ.Log(nil, writ.RefusedWhen(refused))
	useCase := func(extra ...writ.Layer) []writ.Layer {
		return append(append(slices.Clone(s.c.Layers), log), extra...)
	}
	transition := func(extra ...writ.Layer) []writ.Layer {
		return append(slices.Clone(s.c.Layers), extra...)
	}
	validate, authorize, tx := writ.Validate(), s.authorize(), writ.Transaction(s.db)
	s.commands = commands{
		// Validation first, so that an invalid request costs no Ward call.
		apply:         writ.NewCommand("leases.Apply", apply{s}, useCase(validate, authorize, tx)...),
		get:           writ.NewQuery("leases.Get", get{s}, useCase(authorize)...),
		stop:          writ.NewCommand("leases.Stop", stop{s}, useCase(authorize)...),
		exec:          writ.NewCommand("leases.Exec", execute{s}, useCase()...),
		attach:        writ.NewCommand("sessions.Attach", attach{s}, useCase()...),
		record:        writ.NewCommand("sessions.Record", record{s}, useCase(validate)...),
		reconcile:     writ.NewCommand("leases.Reconcile", reconcile{s}, useCase()...),
		resolveAbsent: writ.NewCommand("leases.ResolveAbsent", resolve{s}, useCase(validate)...),
		bind:          writ.NewCommand("controller.Bind", bind{s}, useCase(tx)...),

		expire:        writ.NewCommand("leases.Expire", expire{s}, transition()...),
		retire:        writ.NewCommand("leases.Retire", retire{s}, transition()...),
		claim:         writ.NewCommand("leases.Claim", claim{s}, transition()...),
		abandon:       writ.NewCommand("leases.Abandon", abandon{s}, transition()...),
		observe:       writ.NewCommand("leases.Observe", observe{s}, transition()...),
		deferLookup:   writ.NewCommand("leases.DeferLookup", postpone{s}, transition()...),
		markMissing:   writ.NewCommand("leases.MarkMissing", missing{s}, transition()...),
		release:       writ.NewCommand("leases.Release", release{s}, transition()...),
		confirmAbsent: writ.NewCommand("leases.ConfirmAbsent", confirm{s}, transition(tx)...),
	}
}

// bearer is an input that carries the caller's Ward token.
type bearer interface{ bearer() string }

// grant is what Ward allowed the caller of a tenant use case.
type grant struct {
	// tenant is the app and the organization, or the user, whose quota the
	// lease counts against; actor is the user and decision Ward's decision.
	tenant, actor, decision string
}

type grantKey struct{}

// grantOf returns the grant that authorize put in ctx.
func grantOf(ctx context.Context) grant {
	g, _ := ctx.Value(grantKey{}).(grant)
	return g
}

// authorize asks Ward whether the input's token may create sandboxes of
// the template, and puts the caller's grant in the context.
func (s *Service) authorize() writ.Middleware {
	return func(ctx context.Context, call writ.Call, next func(context.Context) error) error {
		in, ok := call.Input.(bearer)
		if !ok {
			return errors.New("atoll: " + call.Operation + " has no token")
		}
		g, err := s.actor(ctx, in.bearer())
		if err != nil {
			return err
		}
		return next(context.WithValue(ctx, grantKey{}, g))
	}
}

// refused reports whether err is one that atoll refuses, such as a denied
// token, a full quota or a stale lease, rather than a failure, for
// writ.Log: an error the HTTP API answers with a 4xx status.
func refused(err error) bool {
	return codeOf(err) != trans.Unavailable
}
