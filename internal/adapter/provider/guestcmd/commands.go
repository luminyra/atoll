// Package guestcmd runs resumable shell commands over sandbox transports.
package guestcmd

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"uuid"

	"github.com/luminyra/isle"
)

var _ isle.Commander = (*Commands)(nil)
var _ isle.Executor = (*Commands)(nil)

// Run executes a bounded foreground helper and reports its stdout, stderr and exit code.
type Run func(context.Context, string, []string, int) ([]byte, []byte, int, error)

// Detach starts a supervisor that will outlive its request.
type Detach func(context.Context, string, []string) error

// Commands stores no per-command state in the controller.
type Commands struct {
	run         Run
	detach      Detach
	outputBytes int64
}

// New uses the same guest process supervisor for both transports.
func New(run Run, detach Detach, outputBytes int64) *Commands {
	return &Commands{run: run, detach: detach, outputBytes: outputBytes}
}

// The detached supervisor coordinates its own children. A controller restart
// does not lose the command. No PID supplied by a caller or a file is signaled.
const supervise = `
set -u
umask 077
d=$1; seconds=$2; cap=$3; dir=$4; shift 4
mkdir "$d" || exit 1
mkfifo "$d/pipe" || exit 1
: >"$d/out" || exit 1
date +%s >"$d/start" || exit 1
head -c "$cap" <"$d/pipe" >"$d/out" & reader=$!
setsid /bin/sh -c 'cd "$1" || exit 126; shift; exec env -- "$@"' cmd "$dir" "$@" >"$d/pipe" 2>&1 & child=$!
sleep "$seconds" & timer=$!
reason=normal
while kill -0 "$child" 2>/dev/null; do
 if [ -f "$d/cancel" ]; then reason=cancel; break; fi
 if ! kill -0 "$reader" 2>/dev/null && [ "$(wc -c <"$d/out")" -ge "$cap" ]; then reason=full; break; fi
 if ! kill -0 "$timer" 2>/dev/null; then reason=timeout; break; fi
 sleep 0.05
done
kill -KILL "-$child" 2>/dev/null || true
kill "$timer" 2>/dev/null || true
wait "$timer" 2>/dev/null || true
wait "$child" 2>/dev/null; code=$?
# Drain the pipe, but do not let a detached descendant holding stdout keep
# this command running after its process group has ended.
for i in 1 2 3 4 5 6 7 8 9 10; do kill -0 "$reader" 2>/dev/null || break; sleep 0.025; done
kill "$reader" 2>/dev/null || true
wait "$reader" 2>/dev/null || true
[ "$(wc -c <"$d/out")" -lt "$cap" ] || reason=full
[ "$reason" = normal ] || code=-1
date +%s >"$d/finish"
printf '%s %s\n' "$code" "$reason" >"$d/result.tmp" && mv "$d/result.tmp" "$d/result"
`

var nativeCommandID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func cmdDir(command string) string { return "/tmp/.atoll-command-" + command }
func (p *Commands) Start(ctx context.Context, id string, c isle.Command) (string, error) {
	if err := c.Validate(); err != nil {
		return "", err
	}
	cmd := uuid.NewV7().String()
	dir := c.Dir
	if dir == "" {
		dir = "/work"
	}
	secs := strconv.FormatFloat(c.Timeout.Seconds(), 'f', 3, 64)
	argv := []string{"/bin/sh", "-c", supervise, "supervisor", cmdDir(cmd), secs, strconv.FormatInt(p.outputBytes+1, 10), dir}
	for k, v := range c.Env {
		argv = append(argv, k+"="+v)
	}
	argv = append(argv, "/bin/sh", "-c", c.Line)
	if err := p.detach(ctx, id, argv); err != nil {
		return "", err
	}
	ready, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for {
		_, _, code, err := p.run(ready, id, []string{"/bin/sh", "-c", `test -s "$1/start"`, "ready", cmdDir(cmd)}, 1024)
		if err != nil {
			return "", fmt.Errorf("%w: %w", isle.ErrUnknown, err)
		}
		if code == 0 {
			return cmd, nil
		}
		select {
		case <-ready.Done():
			return "", fmt.Errorf("%w: %w", isle.ErrUnknown, ready.Err())
		case <-time.After(25 * time.Millisecond):
		}
	}
}
func (p *Commands) commandHelper(ctx context.Context, id, cmd, script string, limit int, args ...string) ([]byte, error) {
	if !nativeCommandID.MatchString(cmd) {
		return nil, isle.ErrInvalid
	}
	argv := []string{"/bin/sh", "-c", `d=$1; shift; [ -s "$d/start" ] || exit 2; ` + script, "command", cmdDir(cmd)}
	out, _, code, err := p.run(ctx, id, append(argv, args...), limit)
	if err != nil {
		return nil, err
	}
	if code == 2 {
		return nil, isle.ErrMissing
	}
	if code != 0 {
		return nil, isle.ErrUnknown
	}
	return out, nil
}
func (p *Commands) Status(ctx context.Context, id, cmd string) (isle.CommandStatus, error) {
	out, err := p.commandHelper(ctx, id, cmd, `cat "$d/start" && if [ -f "$d/result" ]; then cat "$d/finish" "$d/result"; else echo running; fi`, 512)
	if err != nil {
		return isle.CommandStatus{}, err
	}
	return parseCommandStatus(out)
}

func parseCommandStatus(out []byte) (isle.CommandStatus, error) {
	f := strings.Fields(string(out))
	if len(f) != 2 && len(f) != 4 {
		return isle.CommandStatus{}, isle.ErrUnknown
	}
	start, err := strconv.ParseInt(f[0], 10, 64)
	if err != nil {
		return isle.CommandStatus{}, isle.ErrUnknown
	}
	s := isle.CommandStatus{Started: time.Unix(start, 0).UTC()}
	if len(f) == 2 {
		if f[1] != "running" {
			return s, isle.ErrUnknown
		}
		s.Running = true
		return s, nil
	}
	finish, e := strconv.ParseInt(f[1], 10, 64)
	code, e2 := strconv.Atoi(f[2])
	if e != nil || e2 != nil || finish < start {
		return s, isle.ErrUnknown
	}
	switch f[3] {
	case "normal":
		if code < 0 || code > 255 {
			return s, isle.ErrUnknown
		}
	case "cancel", "timeout", "full":
		if code != -1 {
			return s, isle.ErrUnknown
		}
	default:
		return s, isle.ErrUnknown
	}
	s.Finished = time.Unix(finish, 0).UTC()
	s.Exit = code
	return s, nil
}
func (p *Commands) Cancel(ctx context.Context, id, cmd string) error {
	// A successful cancel means the supervisor has reaped the process group.
	_, err := p.commandHelper(ctx, id, cmd, `[ -f "$d/result" ] && exit 0
touch "$d/cancel" || exit 1
i=0; while [ ! -f "$d/result" ]; do
 i=$((i+1)); [ "$i" -le 100 ] || exit 1; sleep 0.05
done`, 512)
	return err
}
func (p *Commands) Output(ctx context.Context, id, cmd string, offset int64, limit int) ([]byte, error) {
	if offset < 0 || limit < 0 {
		return nil, isle.ErrInvalid
	}
	if limit > 32<<20 {
		return nil, isle.ErrTooLarge
	}
	if offset > p.outputBytes {
		offset = p.outputBytes + 1
	}
	return p.commandHelper(ctx, id, cmd, `tail -c "+$1" "$d/out" | head -c "$2"`, limit, strconv.FormatUint(uint64(offset)+1, 10), strconv.Itoa(limit))
}
func (p *Commands) Exec(ctx context.Context, id, line string) (string, error) {
	if line == "" {
		return "", isle.ErrInvalid
	}
	// Keep the same foreground execution window as the OpenSandbox adapter.
	out, diag, code, err := p.run(ctx, id, []string{"timeout", "-s", "KILL", "15", "/bin/sh", "-c", line}, 1<<20)
	if err != nil {
		return "", err
	}
	if code != 0 {
		return "", &isle.CommandError{Exit: code, Stdout: string(out), Stderr: string(diag[:min(len(diag), 64<<10)])}
	}
	return strings.TrimSuffix(string(out), "\n"), nil
}
