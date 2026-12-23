package atoll

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"
)

// CommandState is that of a command.
type CommandState string

const (
	CommandStarting  CommandState = "starting"
	CommandRunning   CommandState = "running"
	CommandSucceeded CommandState = "succeeded"
	// CommandFailed ended with another exit code than 0, or could not start.
	CommandFailed   CommandState = "failed"
	CommandTimedOut CommandState = "timed_out"
	CommandCanceled CommandState = "canceled"
	// CommandUnknown is a command that atoll lost track of. It may have run,
	// and may still. atoll does not run it again: look at what it should
	// have done before you do.
	CommandUnknown CommandState = "unknown"
)

// Result is a command as it is now.
type Result struct {
	ID    string       `json:"id"`
	State CommandState `json:"state"`
	// Reason adds why: not_started, output_limit, interrupted, lost or
	// sandbox_ended.
	Reason string `json:"reason"`
	// ExitCode is that of a command that ended, -1 when a signal ended it.
	ExitCode       *int       `json:"exit_code"`
	TimeoutSeconds int64      `json:"timeout_seconds"`
	CreatedAt      time.Time  `json:"created_at"`
	StartedAt      *time.Time `json:"started_at"`
	FinishedAt     *time.Time `json:"finished_at"`
}

// Done reports whether the command will not change any more.
func (r Result) Done() bool { return r.State != CommandStarting && r.State != CommandRunning }

// Run is a command to start.
type Run struct {
	// Command is a line for the sandbox's shell. atoll does not keep it.
	Command string
	// Dir is the working directory; empty means the image's.
	Dir string
	Env map[string]string
	// Timeout ends the command and its children; zero means ten minutes.
	Timeout time.Duration
	// Key makes a start that is repeated with it, also by another process,
	// return the first one's command. Empty uses one of its own.
	Key string
}

// Command is a command of a sandbox. It is safe for concurrent use.
type Command struct {
	s  *Sandbox
	id string
}

// Start runs a command in the background. It goes on when the caller does
// not: get it back with Sandbox.Command.
func (s *Sandbox) Start(ctx context.Context, r Run) (*Command, error) {
	in := struct {
		Command        string            `json:"command"`
		Dir            string            `json:"dir,omitzero"`
		Env            map[string]string `json:"env,omitzero"`
		TimeoutSeconds int64             `json:"timeout_seconds,omitzero"`
	}{r.Command, r.Dir, r.Env, seconds(r.Timeout)}
	var out Result
	if err := s.c.call(ctx, http.MethodPost, s.path("/commands"), keyOr(r.Key), in, &out, 0); err != nil {
		return nil, err
	}
	return s.Command(out.ID), nil
}

// Command returns the sandbox's command of an ID, without asking atoll.
func (s *Sandbox) Command(id string) *Command { return &Command{s, id} }

// Commands returns the sandbox's latest commands. Those that run are as
// atoll last saw them.
func (s *Sandbox) Commands(ctx context.Context) ([]Result, error) {
	var out struct{ Commands []Result }
	err := s.c.call(ctx, http.MethodGet, s.path("/commands"), "", nil, &out, 0)
	return out.Commands, err
}

// ID returns the command's ID.
func (c *Command) ID() string { return c.id }

func (c *Command) path(rest string) string {
	return c.s.path("/commands/" + url.PathEscape(c.id) + rest)
}

// maxWait is the longest a request waits.
const maxWait = 30 * time.Second

// Result returns the command as it is now.
func (c *Command) Result(ctx context.Context) (Result, error) { return c.result(ctx, 0) }

func (c *Command) result(ctx context.Context, wait time.Duration) (Result, error) {
	var out Result
	err := c.s.c.call(ctx, http.MethodGet, c.path("?wait="+wait.String()), "", nil, &out, wait)
	return out, err
}

// Wait returns the command once it ended. A command that failed is no error.
func (c *Command) Wait(ctx context.Context) (Result, error) {
	for {
		if r, err := c.result(ctx, maxWait); err != nil || r.Done() {
			return r, err
		}
	}
}

// Cancel ends the command and the processes it started. It may still run for
// a moment.
func (c *Command) Cancel(ctx context.Context) error {
	return c.s.c.call(ctx, http.MethodPost, c.path("/cancel"), "", nil, nil, 0)
}

// Output is a piece of what a command printed, standard output and error in
// one.
type Output struct {
	Data []byte `json:"data"`
	// Cursor is where the next piece starts.
	Cursor int64 `json:"cursor"`
	// Done says that the command ended and this was the rest.
	Done bool `json:"done"`
}

// Output returns what the command printed from cursor on, waiting up to
// wait, at most 30 seconds, for something. The output goes with the sandbox.
func (c *Command) Output(ctx context.Context, cursor int64, wait time.Duration) (Output, error) {
	wait = min(wait, maxWait)
	var out Output
	err := c.s.c.call(ctx, http.MethodGet, c.path("/output?cursor="+strconv.FormatInt(cursor, 10)+"&wait="+wait.String()), "", nil, &out, wait)
	return out, err
}

// Stream reads the command's output from cursor on, as it comes, up to its
// end. Reads fail when ctx ends; closing the stream does not touch the
// command.
func (c *Command) Stream(ctx context.Context, cursor int64) io.ReadCloser {
	ctx, cancel := context.WithCancel(ctx)
	return &stream{c: c, ctx: ctx, cancel: cancel, cursor: cursor}
}

type stream struct {
	c      *Command
	ctx    context.Context
	cancel context.CancelFunc

	mu     sync.Mutex
	rest   []byte
	cursor int64
	done   bool
	next   time.Time
}

func (s *stream) Read(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for len(s.rest) == 0 {
		if s.done {
			return 0, io.EOF
		}
		if len(p) == 0 {
			return 0, nil
		}
		// A command that prints all the time answers at once: let its output
		// gather for a moment.
		select {
		case <-s.ctx.Done():
			return 0, s.ctx.Err()
		case <-time.After(time.Until(s.next)):
		}
		out, err := s.c.Output(s.ctx, s.cursor, maxWait)
		if err != nil {
			return 0, err
		}
		if len(out.Data) < 64<<10 {
			s.next = time.Now().Add(200 * time.Millisecond)
		}
		s.rest, s.cursor, s.done = out.Data, out.Cursor, out.Done
	}
	n := copy(p, s.rest)
	s.rest = s.rest[n:]
	return n, nil
}

func (s *stream) Close() error {
	s.cancel()
	return nil
}
