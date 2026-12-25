package atoll

import (
	"context"
	"errors"
	"time"

	"github.com/luminyra/cask"
	"github.com/luminyra/isle"
)

// Lease is a sandbox as its caller sees it.
type Lease struct {
	ID       string `json:"id"`
	Template string `json:"template"`
	// Version is that of the template the lease was admitted with. It keeps
	// it to its end, whatever is published later.
	Version int `json:"version"`
	// State is queued, starting, running, stopping or ended. Only a running
	// lease takes commands and files.
	State string `json:"state"`
	// EndReason says why a lease ends or ended: stopped, expired, failed,
	// refused, missing, absent, revoked, operator, unreachable or
	// network_unenforced. Revoked means that its version was, or that Ward
	// deleted its caller.
	EndReason string     `json:"end_reason,omitempty"`
	CPU       int        `json:"cpu"`
	MemoryMiB int        `json:"memory_mib"`
	DiskMiB   int        `json:"disk_mib,omitempty"`
	Created   time.Time  `json:"created_at"`
	Started   *time.Time `json:"started_at,omitempty"`
	Ended     *time.Time `json:"ended_at,omitempty"`
	Expires   time.Time  `json:"expires_at"`
	// MaxExpires is as far as the lease can be extended.
	MaxExpires time.Time `json:"max_expires_at"`

	// Generation and Result are those of the lease's Crew session, for
	// programs that embed atoll.
	Generation int64  `json:"-"`
	Result     string `json:"-"`
}

// lease is a row of leases.
type lease struct {
	ID, Tenant, Actor, InputHash, Template string
	Version                                int
	CPU                                    int `db:"cpu"`
	MemoryMiB                              int `db:"memory_mib"`
	DiskMiB                                int `db:"disk_mib"`
	Env                                    cask.JSON[map[string]string]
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

const columns = `id,tenant,actor,input_hash,template,version,cpu,memory_mib,disk_mib,env,desired,actual,end_reason,backend,external_id,
 expires,max_expires,created_at,started_at,ended_at,checks,absent,checked_at,failure,generation,result`

func (l lease) public() Lease {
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

func (l lease) usable() bool {
	return l.Desired == "running" && l.Actual == "running" && l.Expires.After(time.Now())
}

// held reports whether a lease that was in use is out of it for a moment,
// because the last check of its network policy failed. The next checks, a
// second apart, put it back into use or end it.
func (l lease) held() bool {
	return l.Desired == "running" && l.Actual == "starting" && l.StartedAt != nil && l.Expires.After(time.Now())
}

// heldFor is how long a call waits for a lease that is held.
const heldFor = 10 * time.Second

// own returns the caller's lease. Every operation of the tenant API on a
// lease, its commands and its files goes through here or through live. A
// lease of another caller, or of another backend, is ErrDenied, like a
// missing one.
func (s *Service) own(ctx context.Context, id string) (lease, error) {
	c := callerOf(ctx)
	l, err := s.db.Get[lease](ctx, "SELECT "+columns+" FROM leases WHERE id=@id AND tenant=@tenant AND actor=@actor AND backend=@backend",
		cask.Args{"id": id, "tenant": c.tenant(), "actor": c.ID, "backend": s.backend})
	if errors.Is(err, cask.ErrNotFound) {
		return lease{}, ErrDenied
	}
	return l, err
}

// live returns the caller's lease when its sandbox can be used, and ErrStale
// when it cannot. It waits a moment for one that is held, and notes the use.
func (s *Service) live(ctx context.Context, id string) (l lease, err error) {
	if err := poll(ctx, heldFor, func() (bool, error) {
		l, err = s.own(ctx, id)
		return !l.held(), err
	}); err != nil {
		return l, err
	}
	if !l.usable() {
		return l, refuse(ErrStale, "the sandbox is "+l.public().State)
	}
	_, err = s.db.Exec(ctx, "UPDATE leases SET last_used_at=now() WHERE id=@id AND (last_used_at IS NULL OR last_used_at<now()-interval '1 minute')", cask.Args{"id": id})
	return l, err
}

// egress is the network policy of a version's sandboxes: what the version
// allows, without the networks every sandbox is denied.
func (s *Service) egress(v version) isle.Egress {
	return isle.Egress{Public: v.Public, Allow: v.Domains.V, Deny: s.denied}
}

// versionOf returns the version a lease runs.
func (s *Service) versionOf(ctx context.Context, l lease) (version, error) {
	return s.db.Get[version](ctx, "SELECT "+versionColumns+" FROM template_versions v WHERE template=@template AND version=@version",
		cask.Args{"template": l.Template, "version": l.Version})
}
