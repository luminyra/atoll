package sandbox

import (
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"time"
)

const (
	// DefaultTimeout is the default command timeout when none is specified.
	DefaultTimeout = 10 * time.Minute
	// MaxCommand bounds the shell command length in bytes.
	MaxCommand = 128 << 10
	// Chunk is the maximum bytes returned in one Output call.
	Chunk = 256 << 10
	// StartTimeout bounds the start of a command.
	StartTimeout = 30 * time.Second
	// InterruptedAfter is when a starting command without an outcome counts as lost.
	InterruptedAfter = 2 * time.Minute
	// LeadsNowhere is the exit code of Resolver when a symlink leads nowhere.
	LeadsNowhere = 3
)

// Command is a command of a sandbox as its caller sees it.
type Command struct {
	ID             string     `json:"id"`
	State          string     `json:"state"`
	Reason         string     `json:"reason,omitempty"`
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

// Run is a command to start.
type Run struct {
	Command        string            `json:"command"`
	Dir            string            `json:"dir,omitzero"`
	Env            map[string]string `json:"env,omitzero"`
	TimeoutSeconds int64             `json:"timeout_seconds,omitzero"`
}

// Validate checks a Run request together with its idempotency key.
func (r Run) Validate(key string) error {
	if err := ValidateKey(key); err != nil {
		return err
	}
	if r.Command == "" || strings.ContainsRune(r.Command, 0) || len(r.Command) > MaxCommand || (r.Dir != "" && !ValidPath(r.Dir)) {
		return Refuse(ErrInvalid, "a command of at most 128 KiB is required, and dir must be an absolute, clean path")
	}
	if r.TimeoutSeconds < 0 || r.TimeoutSeconds > 86400 {
		return Refuse(ErrInvalid, "timeout_seconds must be 1 to 86400")
	}
	return ValidateEnv(r.Env)
}

// CommandSpec is a command to execute in a backend sandbox.
type CommandSpec struct {
	Line    string
	Dir     string
	Env     map[string]string
	Timeout time.Duration
}

// CommandStatus is a background command's status as reported by the backend.
type CommandStatus struct {
	Running           bool
	Exit              int
	Started, Finished time.Time
}

// Output is a piece of what a command printed.
type Output struct {
	Data   []byte `json:"data"`
	Cursor int64  `json:"cursor"`
	Done   bool   `json:"done"`
}

// File is a file or directory of a sandbox.
type File struct {
	Path     string    `json:"path"`
	Dir      bool      `json:"dir"`
	Size     int64     `json:"size"`
	Modified time.Time `json:"modified_at"`
}

// ValidateWait checks a long-poll wait duration.
func ValidateWait(d time.Duration) error {
	if d < 0 {
		return Refuse(ErrInvalid, "wait must not be negative")
	}
	return nil
}

// ValidateCursor checks an output cursor offset.
func ValidateCursor(cursor int64) error {
	if cursor < 0 {
		return Refuse(ErrInvalid, "cursor must not be negative")
	}
	return nil
}

// ValidatePath checks that a sandbox file path is absolute and clean.
func ValidatePath(p string) error {
	if !ValidPath(p) {
		return Refuse(ErrInvalid, "a path must be absolute and clean")
	}
	return nil
}

// Resolver returns a shell script that resolves path inside a sandbox.
func Resolver(path string) string {
	return "p='" + strings.ReplaceAll(path, "'", `'\''`) + `'; rest=
command -v readlink >/dev/null || exit 127
while [ "$p" != / ] && [ ! -e "$p" ] && [ ! -L "$p" ]; do rest=/${p##*/}$rest; p=${p%/*}; p=${p:-/}; done
r=$(readlink -f "$p") && [ -n "$r" ] || exit 3
[ "$r" != / ] || r=
r=$r$rest
printf '%s\n' "${r:-/}"`
}

// ErrFileOverLimit is returned by CappedReader once more than its allowed bytes arrive.
var ErrFileOverLimit = errors.New("atoll: file too large")

// CappedReader fails, rather than returning EOF, once more than Left bytes arrive.
type CappedReader struct {
	R    io.Reader
	Left int64
	Over atomic.Bool
}

func (c *CappedReader) Read(p []byte) (int, error) {
	if c.Over.Load() {
		return 0, ErrFileOverLimit
	}
	if int64(len(p)) > c.Left+1 {
		p = p[:c.Left+1]
	}
	n, err := c.R.Read(p)
	if int64(n) > c.Left {
		n = int(c.Left)
		c.Over.Store(true)
		err = ErrFileOverLimit
	}
	c.Left -= int64(n)
	return n, err
}
