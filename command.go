package atoll

import (
	"context"
	"encoding/json/v2"
	"errors"
	"log/slog"
	"strconv"
	"time"
	"uuid"

	"github.com/luminyra/cask"
	"github.com/luminyra/isle"
	"github.com/luminyra/tick"
)

// Command is a command of a sandbox as its caller sees it. atoll keeps
// neither what it runs nor what it prints.
type Command struct {
	ID string `json:"id"`
	// State is starting, running, succeeded, failed, timed_out, canceled or
	// unknown. A command that ended with another exit code than 0 failed.
	// Unknown means that atoll lost track of it, for instance because it
	// stopped between asking for the command and noting its ID: the command
	// may have run, and atoll never runs it again by itself.
	State string `json:"state"`
	// Reason adds why: not_started, output_limit, interrupted, lost or
	// sandbox_ended.
	Reason string `json:"reason,omitempty"`
	// ExitCode is that of a command that ended, -1 when a signal ended it.
	ExitCode       *int       `json:"exit_code,omitempty"`
	TimeoutSeconds int64      `json:"timeout_seconds"`
	CreatedAt      time.Time  `json:"created_at"`
	StartedAt      *time.Time `json:"started_at,omitempty"`
	FinishedAt     *time.Time `json:"finished_at,omitempty"`

	LeaseID      string `json:"-"`
	InputHash    string `json:"-"`
	ExternalID   string `json:"-"`
	CancelReason string `json:"-"`
}

// Done reports whether the command will not change any more.
func (c Command) Done() bool { return c.State != "starting" && c.State != "running" }

const commandColumns = "id,lease_id,input_hash,state,reason,external_id,timeout_seconds,exit_code,cancel_reason,created_at,started_at,finished_at"

// Run is a command to start.
type Run struct {
	// Command is a line for the sandbox's shell.
	Command string `json:"command"`
	// Dir is the working directory; empty means the image's.
	Dir string            `json:"dir,omitzero"`
	Env map[string]string `json:"env,omitzero"`
	// TimeoutSeconds ends the command and its children; zero means ten
	// minutes. The end of the lease ends it in any case.
	TimeoutSeconds int64 `json:"timeout_seconds,omitzero"`
}

const (
	defaultTimeout = 10 * time.Minute
	maxCommand     = 128 << 10
	// maxWait is the longest a request waits for news of a command.
	maxWait = 30 * time.Second
	// startTimeout bounds the start of a command, and interruptedAfter is
	// when one without an outcome counts as lost with the atoll that
	// started it.
	startTimeout     = 30 * time.Second
	interruptedAfter = 2 * time.Minute
)

// Start runs a command in the background of the caller's sandbox, or returns
// the one that an earlier Start with the same idempotency key started. A
// command the sandbox could not start has the state failed, and one whose
// start got no answer unknown.
func (s *Service) Start(ctx context.Context, token, lease, key string, r Run) (Command, error) {
	return s.cmd().start.Handle(ctx, startCommand{Token: token, Lease: lease, Key: key, Run: r})
}

// startCommand is the input of Start.
type startCommand struct {
	Token, Lease, Key string
	Run
}

func (in startCommand) bearer() string { return in.Token }

func (in startCommand) Validate() error {
	if err := validKey(in.Key); err != nil {
		return err
	}
	c := isle.Command{Line: in.Command, Dir: in.Dir, Timeout: time.Second}
	if c.Validate() != nil || len(in.Command) > maxCommand {
		return refuse(isle.ErrInvalid, "a command of at most 128 KiB is required, and dir must be an absolute, clean path")
	}
	if in.TimeoutSeconds < 0 || in.TimeoutSeconds > 86400 {
		return refuse(isle.ErrInvalid, "timeout_seconds must be 1 to 86400")
	}
	return validEnv(in.Env)
}

type start struct{ s *Service }

func (h start) Handle(ctx context.Context, in startCommand) (Command, error) {
	s := h.s
	l, err := s.live(ctx, in.Lease)
	if err != nil {
		return Command{}, err
	}
	body, err := json.Marshal(in.Run, json.Deterministic(true))
	if err != nil {
		return Command{}, isle.ErrInvalid
	}
	timeout := time.Duration(in.TimeoutSeconds) * time.Second
	if timeout == 0 {
		timeout = defaultTimeout
	}
	// The lease and the key make the hashes of equal commands differ.
	r, err := s.cmd().reserve.Handle(ctx, reserveCommand{Lease: l.ID, Key: in.Key, Hash: digest(l.ID, in.Key, string(body)), Timeout: timeout})
	if err != nil || !r.Fresh {
		return r.Command, err
	}
	// From here on the caller hanging up must not leave the outcome open.
	ctx, stop := context.WithTimeout(context.WithoutCancel(ctx), startTimeout)
	defer stop()
	external, err := s.c.Provider.Start(ctx, l.ExternalID, isle.Command{Line: in.Command, Dir: in.Dir, Env: in.Env, Timeout: timeout})
	ctx, stop = context.WithTimeout(context.WithoutCancel(ctx), startTimeout)
	defer stop()
	switch {
	case err == nil:
		return s.cmd().dispatch.Handle(ctx, dispatchCommand{ID: r.ID, External: external})
	case errors.Is(err, isle.ErrInvalid), errors.Is(err, isle.ErrMissing), errors.Is(err, isle.ErrDenied):
		return s.cmd().settle.Handle(ctx, settleCommand{ID: r.ID, State: "failed", Reason: "not_started"})
	default:
		slog.WarnContext(ctx, "atoll does not know whether a command started", slog.String("command", r.ID), slog.Any("error", err))
		return s.cmd().settle.Handle(ctx, settleCommand{ID: r.ID, State: "unknown", Reason: "interrupted"})
	}
}

// reserveCommand is the input of Reserve.
type reserveCommand struct {
	Lease, Key, Hash string
	Timeout          time.Duration
}

type reserved struct {
	Command
	// Fresh is false for a command that an earlier request reserved.
	Fresh bool
}

// reserve records a command before the provider is asked to start it, in a
// transaction that locks its lease: the lease still runs, and holds no more
// commands than allowed. One with an unknown outcome counts for as long as it
// could still run.
type reserve struct{ s *Service }

func (h reserve) Handle(ctx context.Context, in reserveCommand) (reserved, error) {
	db := h.s.db
	args := cask.Args{"lease": in.Lease, "request": in.Key}
	running, err := db.Get[bool](ctx, "SELECT desired='running' AND actual='running' AND expires>now() FROM leases WHERE id=@lease FOR UPDATE", args)
	if err != nil {
		return reserved{}, err
	}
	old, err := db.Get[Command](ctx, "SELECT "+commandColumns+" FROM commands WHERE lease_id=@lease AND request=@request", args)
	if err == nil {
		if old.InputHash != in.Hash {
			return reserved{}, refuse(ErrConflict, "the Idempotency-Key was used for another command")
		}
		return reserved{Command: old}, nil
	}
	if !errors.Is(err, cask.ErrNotFound) {
		return reserved{}, err
	}
	if !running {
		return reserved{}, refuse(ErrStale, "the sandbox ended")
	}
	open, err := db.Get[int](ctx, `SELECT count(*) FROM commands WHERE lease_id=@lease AND (state IN ('starting','running')
 OR state='unknown' AND created_at+timeout_seconds*interval '1 second'>now())`, args)
	if err != nil {
		return reserved{}, err
	}
	if open >= h.s.c.Limits.Commands {
		return reserved{}, refuse(ErrQuota, "the sandbox already runs "+strconv.Itoa(open)+" commands")
	}
	c, err := db.Get[Command](ctx, "INSERT INTO commands(id,lease_id,request,input_hash,state,timeout_seconds) VALUES(@id,@lease,@request,@hash,'starting',@timeout) RETURNING "+commandColumns,
		cask.Args{"id": uuid.NewV7().String(), "lease": in.Lease, "request": in.Key, "hash": in.Hash, "timeout": int64(in.Timeout / time.Second)})
	return reserved{Command: c, Fresh: true}, err
}

// dispatchCommand is the input of Dispatch.
type dispatchCommand struct{ ID, External string }

// dispatch records the provider's ID of a command that started.
type dispatch struct{ s *Service }

func (h dispatch) Handle(ctx context.Context, in dispatchCommand) (Command, error) {
	c, err := h.s.db.Get[Command](ctx, "UPDATE commands SET state='running',external_id=@external,started_at=now() WHERE id=@id AND state='starting' RETURNING "+commandColumns,
		cask.Args{"id": in.ID, "external": in.External})
	if errors.Is(err, cask.ErrNotFound) {
		return h.s.commandByID(ctx, in.ID)
	}
	return c, err
}

func (s *Service) commandByID(ctx context.Context, id string) (Command, error) {
	return s.db.Get[Command](ctx, "SELECT "+commandColumns+" FROM commands WHERE id=@id", cask.Args{"id": id})
}

// settleCommand is the input of Settle.
type settleCommand struct {
	ID, State, Reason string
	Exit              *int
	Finished          *time.Time
}

// settle records how a command ended, once.
type settle struct{ s *Service }

func (h settle) Handle(ctx context.Context, in settleCommand) (Command, error) {
	c, err := h.s.db.Get[Command](ctx, `UPDATE commands SET state=@state,reason=@reason,exit_code=@exit,finished_at=coalesce(@finished,now())
 WHERE id=@id AND state IN ('starting','running') RETURNING `+commandColumns,
		cask.Args{"id": in.ID, "state": in.State, "reason": in.Reason, "exit": in.Exit, "finished": in.Finished})
	if errors.Is(err, cask.ErrNotFound) {
		return h.s.commandByID(ctx, in.ID)
	}
	return c, err
}

// refresh asks the provider about a command that ran when last seen, and
// records its end.
func (s *Service) refresh(ctx context.Context, sandbox string, c Command) (Command, error) {
	if c.State != "running" {
		return c, nil
	}
	x, err := s.c.Provider.Status(ctx, sandbox, c.ExternalID)
	if errors.Is(err, isle.ErrMissing) {
		return s.cmd().settle.Handle(ctx, settleCommand{ID: c.ID, State: "unknown", Reason: "lost"})
	}
	if err != nil || x.Running {
		return c, err
	}
	in := settleCommand{ID: c.ID, State: "failed", Exit: &x.Exit}
	// A cancel is recorded before it is sent.
	if c, err = s.commandByID(ctx, c.ID); err != nil {
		return c, err
	}
	switch {
	case x.Exit == 0:
		in.State = "succeeded"
	case c.CancelReason == "output_limit":
		in.Reason = c.CancelReason
	case c.CancelReason != "":
		in.State = "canceled"
	case x.Exit < 0 && x.Finished.Sub(x.Started) >= time.Duration(c.TimeoutSeconds)*time.Second:
		in.State = "timed_out"
	}
	return s.cmd().settle.Handle(ctx, in)
}

// ownCommand returns a command of the caller's lease, brought up to date
// while the sandbox lives.
func (s *Service) ownCommand(ctx context.Context, leaseID, id string) (lease, Command, error) {
	l, err := s.own(ctx, leaseID)
	if err != nil {
		return l, Command{}, err
	}
	c, err := s.db.Get[Command](ctx, "SELECT "+commandColumns+" FROM commands WHERE id=@id AND lease_id=@lease", cask.Args{"id": id, "lease": l.ID})
	if errors.Is(err, cask.ErrNotFound) {
		return l, c, ErrDenied
	}
	if err == nil && l.usable() {
		c, err = s.refresh(ctx, l.ExternalID, c)
	}
	return l, c, err
}

// poll calls ready until it reports true or fails, wait is over or ctx
// ends, less and less often.
func poll(ctx context.Context, wait time.Duration, ready func() (bool, error)) error {
	deadline := time.Now().Add(min(wait, maxWait))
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

// Command returns a command of the caller's sandbox, waiting up to wait, at
// most 30 seconds, for it to end.
func (s *Service) Command(ctx context.Context, token, lease, id string, wait time.Duration) (Command, error) {
	return s.cmd().command.Handle(ctx, getCommand{Token: token, Lease: lease, ID: id, Wait: wait})
}

// getCommand is the input of Command.
type getCommand struct {
	Token, Lease, ID string
	Wait             time.Duration
}

func (in getCommand) bearer() string { return in.Token }

func (in getCommand) Validate() error { return validWait(in.Wait) }

func validWait(d time.Duration) error {
	if d < 0 {
		return refuse(isle.ErrInvalid, "wait must not be negative")
	}
	return nil
}

type command struct{ s *Service }

func (h command) Handle(ctx context.Context, in getCommand) (c Command, err error) {
	err = poll(ctx, in.Wait, func() (bool, error) {
		_, c, err = h.s.ownCommand(ctx, in.Lease, in.ID)
		return c.Done(), err
	})
	return c, err
}

// Commands returns the latest commands of the caller's sandbox. Those that
// run are as atoll last saw them.
func (s *Service) Commands(ctx context.Context, token, lease string) ([]Command, error) {
	return s.cmd().commands.Handle(ctx, listCommands{Token: token, Lease: lease})
}

// listCommands is the input of Commands.
type listCommands struct{ Token, Lease string }

func (in listCommands) bearer() string { return in.Token }

type commandList struct{ s *Service }

func (h commandList) Handle(ctx context.Context, in listCommands) ([]Command, error) {
	l, err := h.s.own(ctx, in.Lease)
	if err != nil {
		return nil, err
	}
	return h.s.db.List[Command](ctx, "SELECT "+commandColumns+" FROM commands WHERE lease_id=@lease ORDER BY created_at DESC, id LIMIT @limit", cask.Args{"lease": l.ID, "limit": maxList})
}

// Output is a piece of what a command printed, standard output and error in
// one. JSON carries Data in base64, for it need not be text.
type Output struct {
	Data []byte `json:"data"`
	// Cursor is where the next piece starts.
	Cursor int64 `json:"cursor"`
	// Done says that the command ended and this was the rest.
	Done bool `json:"done"`
}

// chunk is the most a piece of output holds.
const chunk = 256 << 10

// Output returns what the command printed from cursor on, waiting up to
// wait, at most 30 seconds, for something. The sandbox keeps the output, so
// it goes with the sandbox.
func (s *Service) Output(ctx context.Context, token, lease, id string, cursor int64, wait time.Duration) (Output, error) {
	return s.cmd().output.Handle(ctx, readOutput{Token: token, Lease: lease, ID: id, Cursor: cursor, Wait: wait})
}

// readOutput is the input of Output.
type readOutput struct {
	Token, Lease, ID string
	Cursor           int64
	Wait             time.Duration
}

func (in readOutput) bearer() string { return in.Token }

func (in readOutput) Validate() error {
	if in.Cursor < 0 {
		return refuse(isle.ErrInvalid, "cursor must not be negative")
	}
	return validWait(in.Wait)
}

type output struct{ s *Service }

func (h output) Handle(ctx context.Context, in readOutput) (Output, error) {
	out := Output{Data: []byte{}, Cursor: in.Cursor}
	err := poll(ctx, in.Wait, func() (bool, error) {
		// The state first: what a command that ended printed is all there.
		l, c, err := h.s.ownCommand(ctx, in.Lease, in.ID)
		if err != nil {
			return false, err
		}
		if c.ExternalID == "" {
			out.Done = c.Done()
			return out.Done, nil
		}
		if l.held() {
			return false, nil
		}
		if !l.usable() {
			return false, refuse(ErrStale, "the output went with the sandbox")
		}
		b, err := h.s.c.Provider.Output(ctx, l.ExternalID, c.ExternalID, in.Cursor, chunk)
		if err != nil {
			return false, err
		}
		out.Data, out.Cursor = append([]byte{}, b...), in.Cursor+int64(len(b))
		out.Done = c.Done() && len(b) < chunk
		return out.Done || len(b) > 0, nil
	})
	return out, err
}

// Cancel ends a command of the caller's sandbox and the processes it
// started. The command it returns may still be running for a moment; one
// that ended already stays as it is.
func (s *Service) Cancel(ctx context.Context, token, lease, id string) (Command, error) {
	return s.cmd().cancel.Handle(ctx, cancelCommand{Token: token, Lease: lease, ID: id})
}

// cancelCommand is the input of Cancel.
type cancelCommand struct{ Token, Lease, ID string }

func (in cancelCommand) bearer() string { return in.Token }

type cancel struct{ s *Service }

func (h cancel) Handle(ctx context.Context, in cancelCommand) (Command, error) {
	l, c, err := h.s.ownCommand(ctx, in.Lease, in.ID)
	if err != nil || c.Done() {
		return c, err
	}
	if c.State == "starting" {
		return c, refuse(ErrStale, "the command is still starting")
	}
	if l, err = h.s.live(ctx, in.Lease); err != nil {
		return c, err
	}
	if err := h.s.kill(ctx, l.ExternalID, c, "requested"); err != nil {
		return c, err
	}
	return h.s.refresh(ctx, l.ExternalID, c)
}

// kill notes why a command is canceled, then cancels it.
func (s *Service) kill(ctx context.Context, sandbox string, c Command, reason string) error {
	if _, err := s.db.Exec(ctx, "UPDATE commands SET cancel_reason=@reason WHERE id=@id AND state='running' AND cancel_reason=''", cask.Args{"id": c.ID, "reason": reason}); err != nil {
		return err
	}
	return s.c.Provider.Cancel(ctx, sandbox, c.ExternalID)
}

// WatchJob keeps the commands' states current every interval, whether or not
// anyone asks.
func (s *Service) WatchJob(interval time.Duration) tick.Job {
	return tick.Job{Name: "atoll.commands", Schedule: tick.Every(interval), Run: s.WatchCommands}
}

// WatchCommands records the end of commands, cancels those that printed more
// than allowed, and gives up on those whose start has no outcome.
func (s *Service) WatchCommands(ctx context.Context) error {
	if _, err := s.db.Exec(ctx, `UPDATE commands SET state='unknown',reason='interrupted',finished_at=now()
 WHERE state='starting' AND created_at<now()-@after*interval '1 second'`, cask.Args{"after": interruptedAfter.Seconds()}); err != nil {
		return err
	}
	list, err := s.db.List[watchCommand](ctx, `SELECT c.id AS command, l.external_id AS sandbox FROM commands c JOIN leases l ON l.id=c.lease_id
 WHERE c.state='running' AND l.backend=@backend AND l.desired='running' AND l.actual IN ('starting','running') ORDER BY c.created_at`, cask.Args{"backend": s.backend})
	if err != nil {
		return err
	}
	return s.each(ctx, list, func(ctx context.Context, in watchCommand) error {
		_, err := s.cmd().watch.Handle(ctx, in)
		return err
	})
}

// watchCommand is the input of Watch.
type watchCommand struct{ Command, Sandbox string }

type watch struct{ s *Service }

func (h watch) Handle(ctx context.Context, in watchCommand) (struct{}, error) {
	c, err := h.s.commandByID(ctx, in.Command)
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
