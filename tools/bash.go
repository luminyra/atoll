package tools

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/luminyra/keel"
	keeltools "github.com/luminyra/keel/tools"

	atoll "github.com/luminyra/atoll/sdk/go"
)

const (
	defaultTimeout, maxTimeout = 2 * time.Minute, 10 * time.Minute
	// maxChars is how much output the model sees: the end of it.
	maxChars = 30000
	// maxProgress is the most output that one progress report carries.
	maxProgress = 4096
)

// BashDetails are the details of a Bash result.
type BashDetails struct {
	// CommandID is atoll's ID of the command, and the ID that BashOutput and
	// KillShell take of one in the background.
	CommandID  string             `json:"command_id"`
	State      atoll.CommandState `json:"state"`
	ExitCode   *int               `json:"exit_code,omitzero"`
	DurationMS int64              `json:"duration_ms,omitzero"`
	Truncated  bool               `json:"truncated,omitzero"`
}

type bashTool struct{ o Options }

type bashArgs struct {
	Command         string `json:"command"`
	Timeout         int    `json:"timeout,omitzero"`
	Description     string `json:"description,omitzero"`
	RunInBackground bool   `json:"run_in_background,omitzero"`
}

func (a bashArgs) Validate() error {
	switch {
	case strings.TrimSpace(a.Command) == "":
		return errors.New("command is empty")
	case a.Timeout < 0:
		return errors.New("timeout must not be negative")
	case a.Timeout > int(maxTimeout/time.Millisecond):
		return fmt.Errorf("timeout must be at most %d milliseconds", maxTimeout.Milliseconds())
	}
	return nil
}

func (t *bashTool) Spec() keel.ToolSpec {
	return keel.ToolSpec{
		Name: "Bash",
		Description: `Runs a shell command line in the sandbox and returns its combined standard output and error, its exit code and how long it took.

- The command runs in the working directory; each call starts a fresh shell, so cd and variables do not carry over to the next call. The shell is the sandbox's, which may be a plain sh.
- timeout is in milliseconds, 120000 (2 minutes) by default, at most 600000. The command and its children are killed when it expires.
- Output longer than 30000 characters is cut to its end. To see all of a long output, write it to a file and Read that.
- Set run_in_background for servers, watchers and long builds: the call returns a shell ID at once. Read new output with BashOutput and stop it with KillShell.
- The network reaches only what the sandbox's template allows, which may be nothing.
- Prefer the Read, Edit, Write, Glob and Grep tools over cat, sed, echo >, find and grep for files.`,
		Schema: []byte(`{"type":"object","properties":{` +
			`"command":{"type":"string","description":"The command line to run."},` +
			`"timeout":{"type":"integer","minimum":0,"maximum":600000,"description":"Timeout in milliseconds; 120000 by default."},` +
			`"description":{"type":"string","description":"What the command does, in five to ten words, for the user."},` +
			`"run_in_background":{"type":"boolean","description":"Run in the background and return a shell ID at once."}},` +
			`"required":["command"],"additionalProperties":false}`),
	}
}

func (t *bashTool) Scope(call *keel.Call) (keel.Scope, error) {
	var a bashArgs
	if err := call.Decode(&a); err != nil {
		return keel.Scope{}, err
	}
	commands, err := keeltools.SplitCommands(a.Command)
	if err != nil {
		return keel.Scope{}, err
	}
	if len(commands) == 0 {
		commands = []string{strings.TrimSpace(a.Command)}
	}
	return keel.Scope{Commands: commands}, nil
}

func (t *bashTool) Run(ctx context.Context, call *keel.Call) (keel.Result, error) {
	var a bashArgs
	if err := call.Decode(&a); err != nil {
		return keel.Result{}, err
	}
	timeout := defaultTimeout
	switch {
	case a.RunInBackground:
		timeout = t.o.BackgroundTimeout
		if timeout == 0 {
			timeout = time.Hour
		}
	case a.Timeout > 0:
		timeout = time.Duration(a.Timeout) * time.Millisecond
	}
	env := map[string]string{"PAGER": "cat", "GIT_PAGER": "cat", "GIT_TERMINAL_PROMPT": "0", "TERM": "dumb"}
	maps.Copy(env, t.o.Env)
	// An abort in the middle of the start must not leave a command behind
	// that nobody knows of.
	startCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer stop()
	c, err := t.o.Sandbox.Start(startCtx, atoll.Run{Command: a.Command, Dir: call.Dir, Env: env, Timeout: timeout})
	if err != nil {
		return keel.Result{}, t.o.hide(startCtx, "Bash", err)
	}
	if a.RunInBackground {
		text := fmt.Sprintf("Started background shell %s. Read its output with BashOutput {\"bash_id\": %q}; stop it with KillShell {\"shell_id\": %q}.", c.ID(), c.ID(), c.ID())
		return keel.Result{Content: keel.Text(text).Content, Details: BashDetails{CommandID: c.ID(), State: atoll.CommandRunning}}, nil
	}

	var out tail
	err = out.follow(ctx, c, call.Progress)
	if ctx.Err() != nil {
		cancelCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer stop()
		note := "The command was aborted."
		if err := c.Cancel(cancelCtx); err != nil {
			note = "The command was aborted, but may still run: " + t.o.hide(cancelCtx, "Bash", err).Error()
		}
		return keel.Errorf("%s\n%s", note, out.text()), nil
	}
	r, resultErr := c.Result(ctx)
	if err := errors.Join(err, resultErr); err != nil {
		return keel.Result{}, fmt.Errorf("the command started, but its outcome is unknown; see BashOutput {\"bash_id\": %q}: %w", c.ID(), t.o.hide(ctx, "Bash", err))
	}
	d := BashDetails{CommandID: c.ID(), State: r.State, ExitCode: r.ExitCode, Truncated: out.cut}
	var b strings.Builder
	if r.ExitCode != nil {
		fmt.Fprintf(&b, "Exit code: %d\n", *r.ExitCode)
	}
	if r.StartedAt != nil && r.FinishedAt != nil {
		took := r.FinishedAt.Sub(*r.StartedAt)
		d.DurationMS = took.Milliseconds()
		fmt.Fprintf(&b, "Wall time: %s\n", took.Round(10*time.Millisecond))
	}
	b.WriteString(note(r))
	b.WriteString(out.text())
	return keel.Result{Content: keel.Text(b.String()).Content, IsError: r.State != atoll.CommandSucceeded, Details: d}, nil
}

// note says what an exit code does not.
func note(r atoll.Result) string {
	switch {
	case r.Reason == "output_limit":
		return "The command was killed because it printed too much. Send its output to a file.\n"
	case r.Reason == "sandbox_ended":
		return "The sandbox ended, and the command with it.\n"
	case r.State == atoll.CommandTimedOut:
		return fmt.Sprintf("The command timed out after %s and was killed.\n", time.Duration(r.TimeoutSeconds)*time.Second)
	case r.State == atoll.CommandCanceled:
		return "The command was killed.\n"
	case r.State == atoll.CommandUnknown:
		return "The outcome of the command is unknown: it may have run, and may still run. Look at what it should have done before you run it again.\n"
	case r.Reason == "not_started":
		return "The sandbox could not start the command. Does the working directory exist?\n"
	}
	return ""
}

// tail keeps the end of an output.
type tail struct {
	b   []byte
	cut bool
}

func (t *tail) write(p []byte) {
	t.b = append(t.b, p...)
	if len(t.b) > 2*maxChars {
		t.b, t.cut = append(t.b[:0], t.b[len(t.b)-maxChars:]...), true
	}
}

func (t *tail) text() string {
	if len(t.b) > maxChars {
		t.b, t.cut = t.b[len(t.b)-maxChars:], true
	}
	s := strings.ToValidUTF8(string(t.b), "\uFFFD")
	switch {
	case t.cut:
		return fmt.Sprintf("Output: (cut to the last %d characters)\n%s", maxChars, s)
	case s == "":
		return "Output:\n(no output)"
	}
	return "Output:\n" + s
}

// follow reads a command's output to its end and reports it as it comes.
func (t *tail) follow(ctx context.Context, c *atoll.Command, progress func(string)) error {
	r := c.Stream(ctx, 0)
	defer r.Close()
	b := make([]byte, 256<<10)
	for {
		n, err := r.Read(b)
		if n > 0 {
			t.write(b[:n])
			if progress != nil {
				progress(strings.ToValidUTF8(string(b[max(0, n-maxProgress):n]), "\uFFFD"))
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// shellKey is the key in keel.State of how far the session read the output
// of a background command. A session that is resumed reads it from the start.
type shellKey struct{ sandbox, command string }

type reading struct {
	sync.Mutex
	cursor int64
}

type bashOutputArgs struct {
	BashID string `json:"bash_id"`
	Filter string `json:"filter,omitzero"`
}

func (a bashOutputArgs) Validate() error {
	if a.BashID == "" {
		return errors.New("bash_id is empty")
	}
	if _, err := regexp.Compile(a.Filter); err != nil {
		return fmt.Errorf("filter: %w", err)
	}
	return nil
}

func bashOutput(o Options) keel.Tool {
	spec := keel.ToolSpec{
		Name: "BashOutput",
		Description: `Returns the output a background shell started with Bash run_in_background produced since the last call, and whether it is still running.

- filter is a regular expression (RE2); only matching lines are shown, though all new output counts as read.`,
		Schema: []byte(`{"type":"object","properties":{` +
			`"bash_id":{"type":"string","description":"The ID of the background shell."},` +
			`"filter":{"type":"string","description":"Only show lines matching this regular expression."}},` +
			`"required":["bash_id"],"additionalProperties":false}`),
		ReadOnly: true,
	}
	return keel.Func(spec, func(ctx context.Context, call *keel.Call, a bashOutputArgs) (keel.Result, error) {
		c, at := o.Sandbox.Command(a.BashID), &reading{}
		if call.State != nil {
			v, _ := call.State.LoadOrStore(shellKey{o.Sandbox.ID(), a.BashID}, at)
			at = v.(*reading)
		}
		at.Lock()
		defer at.Unlock()
		// Before the output, so that what an ended one printed is all there.
		r, err := c.Result(ctx)
		if err != nil {
			return keel.Result{}, o.unknownShell(ctx, "BashOutput", err, a.BashID)
		}
		var out tail
		var part []byte // a line, for the filter
		match := regexp.MustCompile(a.Filter)
		// Bounded, for a command that prints faster than it is read.
		for range 256 {
			next, err := c.Output(ctx, at.cursor, 0)
			if err != nil {
				return keel.Result{}, o.hide(ctx, "BashOutput", err)
			}
			at.cursor = next.Cursor
			if a.Filter == "" {
				out.write(next.Data)
			} else {
				part = append(part, next.Data...)
				last := strings.LastIndexByte(string(part), '\n') + 1
				if next.Done || len(next.Data) == 0 {
					last = len(part)
				}
				for line := range strings.Lines(string(part[:last])) {
					if match.MatchString(strings.TrimSuffix(line, "\n")) {
						out.write([]byte(line))
					}
				}
				part = part[last:]
			}
			if next.Done || len(next.Data) == 0 {
				break
			}
		}
		status := "Status: running\n"
		if r.Done() {
			status = "Status: " + strings.ReplaceAll(string(r.State), "_", " ")
			if r.ExitCode != nil {
				status += fmt.Sprintf(", exit code %d", *r.ExitCode)
			}
			status += "\n" + note(r)
		}
		return keel.Result{
			Content: keel.Text(status + out.text()).Content,
			Details: BashDetails{CommandID: a.BashID, State: r.State, ExitCode: r.ExitCode, Truncated: out.cut},
		}, nil
	})
}

func (o Options) unknownShell(ctx context.Context, tool string, err error, id string) error {
	if errors.Is(err, atoll.ErrDenied) || errors.Is(err, atoll.ErrInvalid) {
		return fmt.Errorf("there is no background shell %q", id)
	}
	return o.hide(ctx, tool, err)
}

type killShellArgs struct {
	ShellID string `json:"shell_id"`
}

func (a killShellArgs) Validate() error {
	if a.ShellID == "" {
		return errors.New("shell_id is empty")
	}
	return nil
}

func killShell(o Options) keel.Tool {
	spec := keel.ToolSpec{
		Name:        "KillShell",
		Description: `Stops a background shell started with Bash run_in_background, with everything it started.`,
		Schema: []byte(`{"type":"object","properties":{` +
			`"shell_id":{"type":"string","description":"The ID of the background shell to stop."}},` +
			`"required":["shell_id"],"additionalProperties":false}`),
		Idempotent: true,
	}
	return keel.Func(spec, func(ctx context.Context, _ *keel.Call, a killShellArgs) (keel.Result, error) {
		if err := o.Sandbox.Command(a.ShellID).Cancel(ctx); err != nil {
			return keel.Result{}, o.unknownShell(ctx, "KillShell", err, a.ShellID)
		}
		return keel.Text(fmt.Sprintf("Killed shell %s.", a.ShellID)), nil
	})
}
