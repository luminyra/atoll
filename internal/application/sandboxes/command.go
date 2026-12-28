package sandboxes

import (
	"context"
	"encoding/json/v2"
	"errors"
	"log/slog"
	"time"

	"github.com/luminyra/atoll/internal/domain/sandbox"
)

// Start runs a command in the background of the caller's sandbox, or replays
// an earlier Start with the same idempotency key.
func (s *Service) Start(ctx context.Context, token, lease, key string, r sandbox.Run) (sandbox.Command, error) {
	return s.cmd().start.Handle(ctx, startCommand{Token: token, Lease: lease, Key: key, Run: r})
}

// ReserveCommand exposes the reserve transition for tests simulating a crash
// between reserving and dispatching a command.
func (s *Service) ReserveCommand(ctx context.Context, lease, key, hash string, timeout time.Duration) (sandbox.Command, bool, error) {
	r, err := s.cmd().reserve.Handle(ctx, reserveCommand{Lease: lease, Key: key, Hash: hash, Timeout: timeout})
	return r.Command, r.Fresh, err
}

type startCommand struct {
	Token, Lease, Key string
	sandbox.Run
}

func (in startCommand) Bearer() string  { return in.Token }
func (in startCommand) Validate() error { return in.Run.Validate(in.Key) }

type start struct{ s *Service }

func (h start) Handle(ctx context.Context, in startCommand) (sandbox.Command, error) {
	s := h.s
	l, err := s.live(ctx, in.Lease)
	if err != nil {
		return sandbox.Command{}, err
	}
	body, err := json.Marshal(in.Run, json.Deterministic(true))
	if err != nil {
		return sandbox.Command{}, sandbox.ErrInvalid
	}
	timeout := time.Duration(in.TimeoutSeconds) * time.Second
	if timeout == 0 {
		timeout = sandbox.DefaultTimeout
	}
	r, err := s.cmd().reserve.Handle(ctx, reserveCommand{
		Lease: l.ID, Key: in.Key, Hash: sandbox.Digest(l.ID, in.Key, string(body)), Timeout: timeout,
	})
	if err != nil || !r.Fresh {
		return r.Command, err
	}
	// From here on the caller hanging up must not leave the outcome open.
	ctx, stop := context.WithTimeout(context.WithoutCancel(ctx), sandbox.StartTimeout)
	defer stop()
	external, err := s.c.Provider.Start(ctx, l.ExternalID, sandbox.CommandSpec{
		Line: in.Command, Dir: in.Dir, Env: in.Env, Timeout: timeout,
	})
	ctx, stop = context.WithTimeout(context.WithoutCancel(ctx), sandbox.StartTimeout)
	defer stop()
	switch {
	case err == nil:
		return s.cmd().dispatch.Handle(ctx, dispatchCommand{ID: r.ID, External: external})
	case errors.Is(err, sandbox.ErrInvalid), errors.Is(err, sandbox.ErrMissing), errors.Is(err, sandbox.ErrDenied):
		return s.cmd().settle.Handle(ctx, settleCommand{ID: r.ID, State: "failed", Reason: "not_started"})
	default:
		slog.WarnContext(ctx, "atoll does not know whether a command started", slog.String("command", r.ID), slog.Any("error", err))
		return s.cmd().settle.Handle(ctx, settleCommand{ID: r.ID, State: "unknown", Reason: "interrupted"})
	}
}

type reserveCommand struct {
	Lease, Key, Hash string
	Timeout          time.Duration
}

type reserved struct {
	sandbox.Command
	Fresh bool
}

type reserve struct{ s *Service }

func (h reserve) Handle(ctx context.Context, in reserveCommand) (reserved, error) {
	c, fresh, err := h.s.c.Store.ReserveCommand(ctx, in.Lease, in.Key, in.Hash, int64(in.Timeout/time.Second), h.s.c.Limits.Commands)
	return reserved{Command: c, Fresh: fresh}, err
}

type dispatchCommand struct{ ID, External string }

type dispatch struct{ s *Service }

func (h dispatch) Handle(ctx context.Context, in dispatchCommand) (sandbox.Command, error) {
	return h.s.c.Store.DispatchCommand(ctx, in.ID, in.External)
}

type settleCommand struct {
	ID, State, Reason string
	Exit              *int
	Finished          *time.Time
}

type settle struct{ s *Service }

func (h settle) Handle(ctx context.Context, in settleCommand) (sandbox.Command, error) {
	return h.s.c.Store.SettleCommand(ctx, in.ID, in.State, in.Reason, in.Exit, in.Finished)
}

func (s *Service) refresh(ctx context.Context, sbID string, c sandbox.Command) (sandbox.Command, error) {
	if c.State != "running" {
		return c, nil
	}
	x, err := s.c.Provider.Status(ctx, sbID, c.ExternalID)
	if errors.Is(err, sandbox.ErrMissing) {
		return s.cmd().settle.Handle(ctx, settleCommand{ID: c.ID, State: "unknown", Reason: "lost"})
	}
	if err != nil || x.Running {
		return c, err
	}
	in := settleCommand{ID: c.ID, State: "failed", Exit: &x.Exit}
	if c, err = s.c.Store.CommandByID(ctx, c.ID); err != nil {
		return c, err
	}
	// A fast command can finish between watcher ticks. Check the first excess
	// byte before persisting the final state, even if the shell exited cleanly.
	if c.CancelReason == "" {
		over, err := s.c.Provider.Output(ctx, sbID, c.ExternalID, s.c.Limits.OutputBytes, 1)
		if err != nil {
			return c, err
		}
		if len(over) > 0 {
			c.CancelReason = "output_limit"
		}
	}
	switch {
	case c.CancelReason == "output_limit":
		in.Reason = c.CancelReason
	case x.Exit == 0:
		in.State = "succeeded"
	case c.CancelReason != "":
		in.State = "canceled"
	case x.Exit < 0 && x.Finished.Sub(x.Started) >= time.Duration(c.TimeoutSeconds)*time.Second:
		in.State = "timed_out"
	}
	return s.cmd().settle.Handle(ctx, in)
}

func (s *Service) ownCommand(ctx context.Context, leaseID, id string) (sandbox.LeaseRecord, sandbox.Command, error) {
	l, err := s.own(ctx, leaseID)
	if err != nil {
		return l, sandbox.Command{}, err
	}
	c, err := s.c.Store.LeaseCommand(ctx, l.ID, id)
	if err == nil && l.Usable(time.Now()) {
		c, err = s.refresh(ctx, l.ExternalID, c)
	}
	return l, c, err
}

// Poll calls ready until it reports true or fails, wait elapses, or ctx ends.
func Poll(ctx context.Context, wait time.Duration, ready func() (bool, error)) error {
	return poll(ctx, wait, ready)
}

func poll(ctx context.Context, wait time.Duration, ready func() (bool, error)) error {
	deadline := time.Now().Add(min(wait, sandbox.MaxWait))
	for pause := 100 * time.Millisecond; ; pause = min(pause*3/2, time.Second) {
		if ok, err := ready(); ok || err != nil {
			return err
		}
		left := time.Until(deadline)
		if left <= 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(min(pause, left)):
		}
	}
}

// Cancel ends a running command of the caller's sandbox.
func (s *Service) Cancel(ctx context.Context, token, lease, id string) (sandbox.Command, error) {
	return s.cmd().cancel.Handle(ctx, cancelCommand{Token: token, Lease: lease, ID: id})
}

type cancelCommand struct{ Token, Lease, ID string }

func (in cancelCommand) Bearer() string { return in.Token }

type cancel struct{ s *Service }

func (h cancel) Handle(ctx context.Context, in cancelCommand) (sandbox.Command, error) {
	l, c, err := h.s.ownCommand(ctx, in.Lease, in.ID)
	if err != nil || c.Done() {
		return c, err
	}
	if c.State == "starting" {
		return c, sandbox.Refuse(sandbox.ErrStale, "the command is still starting")
	}
	if l, err = h.s.live(ctx, in.Lease); err != nil {
		return c, err
	}
	if err := h.s.kill(ctx, l.ExternalID, c, "requested"); err != nil {
		return c, err
	}
	return h.s.refresh(ctx, l.ExternalID, c)
}

func (s *Service) kill(ctx context.Context, sbID string, c sandbox.Command, reason string) error {
	if err := s.c.Store.SetCommandCancelReason(ctx, c.ID, reason); err != nil {
		return err
	}
	return s.c.Provider.Cancel(ctx, sbID, c.ExternalID)
}

// WatchCommands records finished commands, cancels those over the output limit,
// and marks interrupted starting commands as unknown.
func (s *Service) WatchCommands(ctx context.Context) error {
	if err := s.c.Store.MarkInterruptedCommands(ctx, sandbox.InterruptedAfter.Seconds()); err != nil {
		return err
	}
	list, err := s.c.Store.ListRunningCommands(ctx, s.backend)
	if err != nil {
		return err
	}
	return s.each(ctx, len(list), func(ctx context.Context, i int) error {
		_, err := s.cmd().watch.Handle(ctx, watchCommand{Command: list[i].Command, Sandbox: list[i].Sandbox})
		return err
	})
}

type watchCommand struct{ Command, Sandbox string }

type watch struct{ s *Service }

func (h watch) Handle(ctx context.Context, in watchCommand) (struct{}, error) {
	c, err := h.s.c.Store.CommandByID(ctx, in.Command)
	if err == nil {
		c, err = h.s.refresh(ctx, in.Sandbox, c)
	}
	if err != nil || c.State != "running" {
		return struct{}{}, err
	}
	over, err := h.s.c.Provider.Output(ctx, in.Sandbox, c.ExternalID, h.s.c.Limits.OutputBytes, 1)
	if err != nil || len(over) == 0 {
		return struct{}{}, err
	}
	return struct{}{}, h.s.kill(ctx, in.Sandbox, c, "output_limit")
}
