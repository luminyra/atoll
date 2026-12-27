// Package atoll gives people and agents of Ward's apps short-lived sandboxes
// from templates that operators publish, runs commands and moves files in
// them, and makes sure that every sandbox ends.
//
// The sandboxes are for code of people the operator trusts. They share the
// kernel of their machine unless the backend isolates them otherwise.
package atoll

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"io/fs"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/luminyra/cask"
	"github.com/luminyra/crew"
	"github.com/luminyra/isle"
	"github.com/luminyra/wake"
	"github.com/luminyra/ward/authz"
	"github.com/luminyra/writ"
)

var (
	ErrBackend = errors.New("atoll: restore original backend and drain active leases before switching")
	ErrQuota   = errors.New("atoll: limit reached")
	ErrStale   = errors.New("atoll: lease or session no longer current")
	// ErrConflict is an idempotency key that was used with another request.
	ErrConflict = errors.New("atoll: idempotency key used for another request")
	// ErrClosed refuses new leases while nothing shows that the backend
	// contains its sandboxes, or while its disk is nearly full.
	ErrClosed = errors.New("atoll: no new leases")
	// ErrUnauthenticated is a missing, invalid or expired token.
	ErrUnauthenticated = errors.New("atoll: not authenticated")
	// ErrDenied is a refused operation, and the answer for whatever is not
	// the caller's own, whether or not it exists.
	ErrDenied = authz.ErrDenied
)

// refusal is an error whose text may be shown to the caller.
type refusal struct {
	cause error
	text  string
}

func (r *refusal) Error() string { return r.cause.Error() + ": " + r.text }
func (r *refusal) Unwrap() error { return r.cause }

func refuse(cause error, text string) error { return &refusal{cause, text} }

// Provider is a backend that can do all that atoll offers.
type Provider interface {
	isle.Provider
	isle.Commander
	isle.Files
	isle.Executor
	isle.Extender
	isle.EgressChecker
	isle.Versioner
}

// Limits bound what tenants use. New fills zero fields with the defaults
// named here.
type Limits struct {
	// Leases, CPU and MemoryMiB bound the active leases of one tenant, an
	// organization or a person without one: 5, 8 and 16384. A row in quotas
	// replaces them for its tenant.
	Leases, CPU, MemoryMiB int
	// TotalLeases, TotalCPU and TotalMemoryMiB bound those of all tenants
	// together, to protect the machine: 20, 16 and 32768.
	TotalLeases, TotalCPU, TotalMemoryMiB int
	// Commands bounds the commands that run at once in a sandbox: 4.
	Commands int
	// FileBytes bounds one file up or down: 512 MiB.
	FileBytes int64
	// OutputBytes bounds the output of one command: 64 MiB. A command found
	// over it is canceled.
	OutputBytes int64
}

func (l *Limits) fill() {
	for _, f := range []struct {
		v *int
		d int
	}{{&l.Leases, 5}, {&l.CPU, 8}, {&l.MemoryMiB, 16384}, {&l.TotalLeases, 20}, {&l.TotalCPU, 16}, {&l.TotalMemoryMiB, 32768}, {&l.Commands, 4}} {
		if *f.v == 0 {
			*f.v = f.d
		}
	}
	if l.FileBytes == 0 {
		l.FileBytes = 512 << 20
	}
	if l.OutputBytes == 0 {
		l.OutputBytes = 64 << 20
	}
}

type Config struct {
	// BackendID distinguishes clusters or accounts sharing the same endpoint.
	// It is required unless Provider implements isle.Identifier.
	BackendID string
	// Identity tells who calls. The operators' part of a Service, and its
	// reconciler, do without.
	Identity Identity
	Provider Provider
	// Hosts are the addresses of the machine that runs the sandboxes, and
	// whatever else on the public Internet they must not reach. Every
	// sandbox is denied them, as it is every internal network. At least one
	// is required, and must pass CheckHosts: only its operator knows the
	// public address of a machine.
	Hosts []netip.Prefix
	// NoPublicAddress confirms that the machine has no address on the public
	// Internet, not one that a router or a cloud translates for it either.
	// Without it, one of Hosts must be public.
	NoPublicAddress bool
	// Local says that the sandboxes' machine is the one atoll runs on. Verify
	// then also finds public addresses of it that Hosts lacks.
	Local bool
	// ProbeImage runs atoll's own sandboxes, those of Verify and of the disk
	// readings. It needs sh, nc, wget, ip and df, as Alpine has. Empty uses
	// DefaultProbeImage.
	ProbeImage string
	// PreviewURL is where PreviewHandler is reached, such as
	// https://*.preview.example.com, each preview at a name of its own. Empty
	// serves none. It must be https, or http beneath localhost. Provider must
	// implement isle.Porter.
	PreviewURL string
	// Credentials are the values of the credentials that templates name. A
	// sandbox keeps those it was made with. The provider must offer them.
	Credentials map[string]string
	// WarmFor is how long after a lease of a template sandboxes of it are kept
	// in advance, for templates with warm: 30 minutes.
	WarmFor time.Duration
	Limits  Limits
	// Disk watches the free space of the machine; its zero value does not.
	Disk Disk
	// Parallel is how many leases the reconciler handles at once: 8.
	Parallel int
	Crew     *crew.Hub
	// Layers wrap every use case and transition of the controller,
	// outermost first, such as otelwrit.Middleware(ins) of
	// github.com/luminyra/writ/otelwrit to trace and measure them.
	Layers []writ.Layer
	Observer
}

// DefaultProbeImage is Alpine 3.23.
const DefaultProbeImage = "alpine@sha256:469c9ea410b9215eaee7976ba6c0639039b444be8e5d638f7abbada189971eb2"

// Disk closes admission while the disk under the sandboxes is nearly full.
// No API tells what one sandbox uses, so atoll reads the free space in a
// sandbox of its own, every Interval.
type Disk struct {
	Interval   time.Duration
	MinFreeMiB int64
	// Separate confirms that the backend keeps all that sandboxes write on a
	// partition of its own, so that a sandbox which fills it does not take
	// the machine down. Leases are admitted with it, or when Verify found
	// that every place a sandbox can write to is limited.
	Separate bool
}

// Observer is told what metrics need. Its functions may be nil.
type Observer struct {
	// Started is told how long a lease took from its request to a sandbox
	// that is ready.
	Started func(time.Duration)
	// Refused is told why a lease was not admitted: tenant, capacity,
	// unverified, disk or backend.
	Refused func(reason string)
}

func (o Observer) refused(reason string) {
	if o.Refused != nil {
		o.Refused(reason)
	}
}

type Service struct {
	db      *cask.DB
	c       Config
	audit   *wake.Recorder
	backend string
	// denied are the networks of every sandbox's policy, and deniedHash
	// names them.
	denied     []netip.Prefix
	deniedHash string

	// site and ports are nil without previews.
	site  *previewSite
	ports isle.Porter

	once  sync.Once
	cases cases

	queue queue

	version struct {
		sync.Mutex
		value string
		at    time.Time
	}
}

//go:embed migrations/*.sql
var migrations embed.FS

// New migrates db and returns the controller of c.Provider's sandboxes.
func New(ctx context.Context, db *cask.DB, c Config) (*Service, error) {
	if c.Identity == nil {
		return nil, isle.ErrInvalid
	}
	if err := CheckHosts(c.Hosts, c.NoPublicAddress); err != nil {
		return nil, err
	}
	s, err := newService(db, c)
	if err != nil {
		return nil, err
	}
	caps, err := c.Provider.Capabilities(ctx)
	if err != nil {
		return nil, err
	}
	if !caps.Background || !caps.Files || !caps.Extend || !caps.Egress || len(c.Credentials) > 0 && !caps.Credentials {
		return nil, isle.ErrUnsupported
	}
	schema, err := fs.Sub(migrations, "migrations")
	if err != nil {
		return nil, err
	}
	if err := db.Migrate(ctx, schema); err != nil {
		return nil, err
	}
	if _, err := s.cmd().bind.Handle(ctx, bindController{}); err != nil {
		return nil, err
	}
	return s, nil
}

func newService(db *cask.DB, c Config) (*Service, error) {
	if db == nil || c.Provider == nil {
		return nil, isle.ErrInvalid
	}
	c.Limits.fill()
	if c.Parallel < 1 {
		c.Parallel = 8
	}
	if c.WarmFor <= 0 {
		c.WarmFor = 30 * time.Minute
	}
	if c.ProbeImage == "" {
		c.ProbeImage = DefaultProbeImage
	}
	s := &Service{db: db, c: c}
	s.queue.ids = make(chan string, 1024)
	if c.PreviewURL != "" {
		site, err := parsePreviewURL(c.PreviewURL)
		if err != nil {
			return nil, err
		}
		ports, ok := c.Provider.(isle.Porter)
		if !ok {
			return nil, isle.ErrUnsupported
		}
		s.site, s.ports = &site, ports
	}
	s.denied = append(isle.Internal(), c.Hosts...)
	names := make([]string, len(s.denied))
	for i, p := range s.denied {
		if !p.IsValid() {
			return nil, isle.ErrInvalid
		}
		names[i] = p.Masked().String()
	}
	slices.Sort(names)
	s.deniedHash = digest(slices.Compact(names)...)
	if err := s.identify(); err != nil {
		return nil, err
	}
	audit, err := newAudit(db)
	if err != nil {
		return nil, err
	}
	s.audit = audit
	return s, nil
}

func newAudit(db *cask.DB) (*wake.Recorder, error) {
	store, err := wake.NewSQL(db, wake.SQLConfig{})
	if err != nil {
		return nil, err
	}
	return wake.New(store, wake.Options{Chain: true})
}

// digest hashes parts so that no two lists of parts share a digest.
func digest(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		sum := sha256.Sum256([]byte(p))
		h.Write(sum[:])
	}
	return hex.EncodeToString(h.Sum(nil))
}

// record adds an operator's or atoll's own change to the audit trail, in the
// transaction of ctx.
func (s *Service) record(ctx context.Context, operator, action, kind, id string, attrs map[string]any) error {
	actor := wake.UserActor(operator)
	if operator == "" {
		actor = wake.SystemActor("atoll")
	}
	_, err := s.audit.Record(ctx, wake.Event{Actor: actor, Action: action, Resource: wake.Resource{Type: kind, ID: id}, Outcome: wake.Success, Attrs: attrs})
	return err
}

func (s *Service) identify() error {
	target := s.c.BackendID
	if p, ok := s.c.Provider.(isle.Identifier); ok {
		target = p.BackendID() + "|" + target
	} else if strings.TrimSpace(target) == "" {
		return isle.ErrInvalid
	}
	s.backend = target
	return nil
}
