package sandbox

import (
	"net/netip"
	"strings"
	"time"
	"uuid"
)

const (
	// ReviewThreshold is the number of unsuccessful lookups after which an
	// uncertain lease is listed for review.
	ReviewThreshold = 3
	// AbsentAfter is how long after a lease expired, in seconds, its sandbox
	// counts as gone when lookups in a row found none.
	AbsentAfter = 600
	// PollEvery is how often the reconciler looks at a sandbox that runs, in
	// seconds.
	PollEvery = 30
	// GraceStarting and GraceRunning bound consecutive failed checks before
	// deleting a sandbox.
	GraceStarting = 15
	GraceRunning  = 3
	// HeldFor is how long a call waits for a lease that is held.
	HeldFor = 10 * time.Second
	// MaxList is how many leases, or commands of one, a list returns.
	MaxList = 100
	// MaxWait is the longest a request waits for news of a lease or command.
	MaxWait = 30 * time.Second
	// MaxEnv and MaxEnvBytes bound caller-provided environment variables.
	MaxEnv      = 64
	MaxEnvBytes = 32 << 10
	// LeaseTimeout bounds the work on one lease in a sweep.
	LeaseTimeout = 2 * time.Minute
)

// Instance states reported by a sandbox backend.
const (
	StatePending    = "pending"
	StateRunning    = "running"
	StatePaused     = "paused"
	StateStopped    = "stopped"
	StateTerminated = "terminated"
	StateFailed     = "failed"
)

// Lease is a sandbox as its caller sees it.
type Lease struct {
	ID         string     `json:"id"`
	Template   string     `json:"template"`
	Version    int        `json:"version"`
	State      string     `json:"state"`
	EndReason  string     `json:"end_reason,omitempty"`
	CPU        int        `json:"cpu"`
	MemoryMiB  int        `json:"memory_mib"`
	DiskMiB    int        `json:"disk_mib,omitempty"`
	Created    time.Time  `json:"created_at"`
	Started    *time.Time `json:"started_at,omitempty"`
	Ended      *time.Time `json:"ended_at,omitempty"`
	Expires    time.Time  `json:"expires_at"`
	MaxExpires time.Time  `json:"max_expires_at"`

	Generation int64  `json:"-"`
	Result     string `json:"-"`
}

// LeaseRecord is the persisted aggregate state of a lease.
type LeaseRecord struct {
	ID, Tenant, Actor, InputHash, Template string
	Version                                int
	CPU                                    int
	MemoryMiB                              int
	DiskMiB                                int
	Env                                    map[string]string
	Desired, Actual, EndReason, Backend    string
	ExternalID                             string
	Expires, MaxExpires, CreatedAt         time.Time
	StartedAt, EndedAt                     *time.Time
	Checks, Absent                         int
	CheckedAt                              *time.Time
	Failure                                string
	Generation                             int64
	Result                                 string
}

// Public projects the internal lease state onto the caller-visible Lease.
func (l LeaseRecord) Public() Lease {
	out := Lease{
		ID: l.ID, Template: l.Template, Version: l.Version, EndReason: l.EndReason,
		CPU: l.CPU, MemoryMiB: l.MemoryMiB, DiskMiB: l.DiskMiB,
		Created: l.CreatedAt, Started: l.StartedAt, Ended: l.EndedAt, Expires: l.Expires, MaxExpires: l.MaxExpires,
		Generation: l.Generation, Result: l.Result,
	}
	switch {
	case l.Actual == "gone":
		out.State = "ended"
	case l.Desired == "gone":
		out.State = "stopping"
	case l.Actual == "uncertain":
		out.State = "starting"
	default:
		out.State = l.Actual
	}
	return out
}

// Usable reports whether the lease currently has a running, unexpired sandbox.
func (l LeaseRecord) Usable(now time.Time) bool {
	return l.Desired == "running" && l.Actual == "running" && l.Expires.After(now)
}

// Held reports whether a lease that was in use is momentarily held while its
// network policy is re-verified.
func (l LeaseRecord) Held(now time.Time) bool {
	return l.Desired == "running" && l.Actual == "starting" && l.StartedAt != nil && l.Expires.After(now)
}

// Order asks for a sandbox.
type Order struct {
	Template   string            `json:"template"`
	TTLSeconds int64             `json:"ttl_seconds,omitzero"`
	Env        map[string]string `json:"env,omitzero"`
}

// ValidateEnv checks caller-provided environment variables and rejects
// reserved backend prefixes.
func ValidateEnv(env map[string]string) error {
	size := 0
	for k, v := range env {
		size += len(k) + len(v)
		u := strings.ToUpper(k)
		if !ValidEnv(k, v) {
			return Refuse(ErrInvalid, "invalid environment variable")
		}
		if strings.HasPrefix(u, "OPENSANDBOX") || strings.HasPrefix(u, "OPEN_SANDBOX") || strings.HasPrefix(u, "EXECD") {
			return Refuse(ErrInvalid, "names starting with OPENSANDBOX and EXECD are reserved")
		}
	}
	if len(env) > MaxEnv || size > MaxEnvBytes {
		return Refuse(ErrInvalid, "too many or too large environment variables")
	}
	return nil
}

// ValidateKey checks an Idempotency-Key header value.
func ValidateKey(key string) error {
	if key == "" || len(key) > 128 {
		return Refuse(ErrInvalid, "an Idempotency-Key of 1 to 128 bytes is required")
	}
	return nil
}

// Validate checks an Order together with its idempotency key.
func (o Order) Validate(key string) error {
	if err := ValidateKey(key); err != nil {
		return err
	}
	if o.Template == "" || len(o.Template) > 128 || o.TTLSeconds < 0 {
		return Refuse(ErrInvalid, "a template is required")
	}
	return ValidateEnv(o.Env)
}

// LeaseFilter names leases by what is not empty: those that match all of it.
type LeaseFilter struct {
	ID            string
	Actor, Tenant string
}

// Validate checks LeaseFilter fields.
func (f LeaseFilter) Validate() error {
	if f.ID != "" {
		if u, err := uuid.Parse(f.ID); err != nil || u.String() != f.ID {
			return Refuse(ErrInvalid, "a lease's ID is a UUID, not "+f.ID)
		}
	}
	return nil
}

// ActiveLease is a lease as operators see it.
type ActiveLease struct {
	ID       string     `json:"id"`
	Tenant   string     `json:"tenant"`
	Actor    string     `json:"actor"`
	Template string     `json:"template"`
	Version  int        `json:"version"`
	State    string     `json:"state"`
	Created  time.Time  `json:"created_at"`
	Started  *time.Time `json:"started_at"`
	Expires  time.Time  `json:"expires_at"`
	Sandbox  string     `json:"sandbox"`
	Commands int        `json:"running_commands"`
}

// Unresolved is a lease that may or may not have a sandbox.
type Unresolved struct {
	ID        string     `json:"id"`
	Tenant    string     `json:"tenant"`
	Template  string     `json:"template"`
	Checks    int        `json:"checks"`
	CheckedAt *time.Time `json:"checked_at"`
	Failure   string     `json:"failure"`
	Expires   time.Time  `json:"expires_at"`
}

// Counts is how many leases of the backend are in each state, for metrics.
type Counts struct{ Queued, Uncertain, Starting, Running, Stopping int64 }

// Holdings are what a caller has: active leases, and whether an operator gave
// them a quota of their own.
type Holdings struct {
	Leases int
	Quota  bool
}

// Egress says which connections a sandbox may open.
type Egress struct {
	Public bool
	Allow  []string
	Deny   []netip.Prefix
}

// Spec describes a sandbox instance to create on a backend.
type Spec struct {
	Request, Template string
	Image             string
	CPU, MemoryMiB    int
	DiskMiB           int
	Env               map[string]string
	Egress            *Egress
	Credentials       []ResolvedCredential
	Expires           time.Time
}

// Instance is a backend sandbox instance as last observed.
type Instance struct {
	ID, Request string
	State       string
}

// Spare says how many warm instances of a Spec to keep.
type Spare struct {
	Spec  Spec
	Count int
}

// Capabilities describes what a sandbox backend supports.
type Capabilities struct {
	Isolation   string
	Network     string
	Commands    bool
	AutoDelete  bool
	Background  bool
	Files       bool
	Extend      bool
	Egress      bool
	Ports       bool
	Credentials bool
}

// Session identifies an executor session.
type Session struct {
	Executor   string
	Generation int64
}

// OpenedSession is the result of opening a session with a session manager.
type OpenedSession struct {
	Session Session
	Payload any
}
