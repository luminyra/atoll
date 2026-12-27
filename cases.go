package atoll

import (
	"context"
	"errors"
	"slices"

	"github.com/luminyra/crew"
	"github.com/luminyra/trans"
	"github.com/luminyra/writ"
)

// atoll's use cases are commands and queries of github.com/luminyra/writ: an
// input and its handler. The exported methods of Service and the HTTP handler
// call them, so every caller gets the same trace, log line and checks. There
// are two kinds.
//
// The use cases, such as Apply, Stop, Reconcile or Publish, are what tenants,
// the reconciler, a Crew gateway and operators ask for. Their layers are
// Config.Layers, such as otelwrit's, then writ.Log, which logs what atoll
// refuses at info level, then, for the tenant API, the input's Validate
// method and the check of the caller's token. Those that only change the
// database run in one transaction. The others run in none: a provider or Crew
// call must not hold a lock, and what is about to be asked of the provider is
// recorded before it is asked.
//
// The transitions, such as Claim, Observe or Settle, move one lease or
// command from one state to the next, as a use case decided after asking the
// provider. Each is one guarded statement, or one transaction, that changes
// the row only while it is still in the state it was read in, so that a stop,
// an attach or another controller racing it cannot be overwritten. Their
// layers are Config.Layers only; the use case that runs them logs.
//
// No input is logged: commands, variables and files may hold secrets.

// cases are the use cases and transitions, built once with their layers.
type cases struct {
	templates     writ.Query[listTemplates, []Offer]
	apply         writ.Command[applyLease, Lease]
	get           writ.Query[getLease, Lease]
	stats         writ.Query[readStats, Stats]
	list          writ.Query[listLeases, []Lease]
	extend        writ.Command[extendLease, Lease]
	stop          writ.Command[stopLease, struct{}]
	start         writ.Command[startCommand, Command]
	command       writ.Query[getCommand, Command]
	commands      writ.Query[listCommands, []Command]
	output        writ.Query[readOutput, Output]
	cancel        writ.Command[cancelCommand, Command]
	upload        writ.Command[uploadFile, struct{}]
	download      writ.Query[downloadFile, download]
	files         writ.Query[listFiles, []File]
	realPath      writ.Query[findRealPath, string]
	remove        writ.Command[removeFile, struct{}]
	preview       writ.Command[createPreview, Preview]
	previews      writ.Query[listPreviews, []Preview]
	closePreview  writ.Command[closePreview, struct{}]
	attach        writ.Command[attachSession, crew.Opened]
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
	verify        writ.Command[verifyBackend, Verification]

	expire        writ.Command[expireLease, lease]
	retire        writ.Command[retireLease, struct{}]
	claim         writ.Command[claimLease, bool]
	abandon       writ.Command[abandonLease, struct{}]
	observe       writ.Command[observeLease, struct{}]
	deferLookup   writ.Command[deferLookup, struct{}]
	distrust      writ.Command[distrustLease, struct{}]
	markMissing   writ.Command[markMissing, struct{}]
	release       writ.Command[releaseLease, struct{}]
	confirmAbsent writ.Command[confirmAbsent, struct{}]
	prolong       writ.Command[prolongLease, Lease]
	reserve       writ.Command[reserveCommand, reserved]
	dispatch      writ.Command[dispatchCommand, Command]
	settle        writ.Command[settleCommand, Command]
	openPreview   writ.Command[openPreview, Preview]
	visit         writ.Query[visitPreview, visited]
}

// cmd returns the use cases, built when first used.
func (s *Service) cmd() *cases {
	s.once.Do(s.build)
	return &s.cases
}

func (s *Service) build() {
	log := writ.Log(nil, writ.RefusedWhen(refused))
	useCase := func(extra ...writ.Layer) []writ.Layer {
		return append(append(slices.Clone(s.c.Layers), log), extra...)
	}
	transition := func(extra ...writ.Layer) []writ.Layer {
		return append(slices.Clone(s.c.Layers), extra...)
	}
	validate, tx := writ.Validate(), writ.Transaction(s.db)
	// known checks the token alone, and builder asks Ward besides.
	known, builder := s.authenticate(false), s.authenticate(true)
	s.cases = cases{
		// Validation first, so that an invalid request costs no Ward call.
		templates: writ.NewQuery("templates.List", offers{s}, useCase(known)...),
		apply:     writ.NewCommand("leases.Apply", apply{s}, useCase(validate, builder)...),
		get:       writ.NewQuery("leases.Get", get{s}, useCase(known)...),
		stats:     writ.NewQuery("leases.Stats", stats{s}, useCase(known)...),
		list:      writ.NewQuery("leases.List", list{s}, useCase(known)...),
		extend:    writ.NewCommand("leases.Extend", extend{s}, useCase(validate, builder)...),
		// Whoever lost the role may still stop what they started.
		stop:          writ.NewCommand("leases.Stop", stop{s}, useCase(known)...),
		start:         writ.NewCommand("commands.Start", start{s}, useCase(validate, known)...),
		command:       writ.NewQuery("commands.Get", command{s}, useCase(validate, known)...),
		commands:      writ.NewQuery("commands.List", commandList{s}, useCase(known)...),
		output:        writ.NewQuery("commands.Output", output{s}, useCase(validate, known)...),
		cancel:        writ.NewCommand("commands.Cancel", cancel{s}, useCase(known)...),
		upload:        writ.NewCommand("files.Upload", upload{s}, useCase(validate, known)...),
		download:      writ.NewQuery("files.Download", downloads{s}, useCase(validate, known)...),
		files:         writ.NewQuery("files.List", files{s}, useCase(validate, known)...),
		realPath:      writ.NewQuery("files.RealPath", realPath{s}, useCase(validate, known)...),
		remove:        writ.NewCommand("files.Remove", remove{s}, useCase(validate, known)...),
		preview:       writ.NewCommand("previews.Create", preview{s}, useCase(validate, known)...),
		previews:      writ.NewQuery("previews.List", previewList{s}, useCase(known)...),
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
		// A page asks for many files: visits are not worth a line in the log.
		visit: writ.NewQuery("previews.Visit", visit{s}, transition()...),
	}
}

// bearer is an input that carries the caller's Ward token.
type bearer interface{ bearer() string }

type callerKey struct{}

// callerOf returns the caller that authenticate put in ctx.
func callerOf(ctx context.Context) Caller {
	c, _ := ctx.Value(callerKey{}).(Caller)
	return c
}

// authenticate finds out who the input's token is of and puts them in the
// context. With online, Ward must confirm that they may create sandboxes now,
// and must mean the same caller as the token.
func (s *Service) authenticate(online bool) writ.Middleware {
	return func(ctx context.Context, call writ.Call, next func(context.Context) error) error {
		in, ok := call.Input.(bearer)
		if !ok {
			return errors.New("atoll: " + call.Operation + " has no token")
		}
		c, err := s.c.Identity.Verify(ctx, in.bearer())
		if err != nil {
			return err
		}
		if c.App == "" || c.ID == "" {
			return ErrUnauthenticated
		}
		if online {
			now, err := s.c.Identity.Builder(ctx, in.bearer())
			if err != nil {
				return err
			}
			if now != c {
				return ErrDenied
			}
		}
		return next(context.WithValue(ctx, callerKey{}, c))
	}
}

// refused reports whether err is one that atoll refuses, such as a denied
// token, a full quota or a stale lease, rather than a failure, for
// writ.Log: an error the HTTP API answers with a 4xx status.
func refused(err error) bool {
	return codeOf(err) != trans.Unavailable
}
