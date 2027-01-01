// Package atoll gives people and agents of Ward's apps short-lived sandboxes
// from templates that operators publish, runs commands and moves files in
// them, and makes sure that every sandbox ends.
//
// The sandboxes are for code of people the operator trusts. They share the
// kernel of their machine unless the backend isolates them otherwise.
package atoll

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"sync"
	"time"

	adaptercrew "github.com/luminyra/atoll/internal/adapter/crew"
	"github.com/luminyra/atoll/internal/adapter/persistence"
	adapterprovider "github.com/luminyra/atoll/internal/adapter/provider"
	adapterward "github.com/luminyra/atoll/internal/adapter/ward"
	"github.com/luminyra/atoll/internal/application/sandboxes"
	"github.com/luminyra/atoll/internal/domain/sandbox"
	porthttp "github.com/luminyra/atoll/internal/port/http"
	"github.com/luminyra/cask"
	"github.com/luminyra/crew"
	"github.com/luminyra/isle"
	"github.com/luminyra/tick"
	"github.com/luminyra/wake"
	"github.com/luminyra/ward/authz"
	ward "github.com/luminyra/ward/sdk/go"
	"github.com/luminyra/writ"
)

// Domain sentinel errors exported at the package facade.
var (
	ErrBackend         = sandbox.ErrBackend
	ErrQuota           = sandbox.ErrQuota
	ErrStale           = sandbox.ErrStale
	ErrConflict        = sandbox.ErrConflict
	ErrClosed          = sandbox.ErrClosed
	ErrUnauthenticated = sandbox.ErrUnauthenticated
	// ErrDenied is a refused operation, and the answer for whatever is not
	// the caller's own, whether or not it exists.
	ErrDenied = authz.ErrDenied
)

const (
	// DefaultProbeImage is Alpine 3.23.
	DefaultProbeImage = sandbox.DefaultProbeImage
	// ReviewThreshold is the number of unsuccessful lookups after which an
	// uncertain lease is listed for review.
	ReviewThreshold = sandbox.ReviewThreshold
)

// Domain type aliases re-exported for compatibility.
type (
	Caller          = sandbox.Caller
	Limits          = sandbox.Limits
	Disk            = sandbox.Disk
	Quota           = sandbox.Quota
	Lease           = sandbox.Lease
	LeaseFilter     = sandbox.LeaseFilter
	ActiveLease     = sandbox.ActiveLease
	Unresolved      = sandbox.Unresolved
	Counts          = sandbox.Counts
	Holdings        = sandbox.Holdings
	Order           = sandbox.Order
	Offer           = sandbox.Offer
	Template        = sandbox.Template
	TemplateVersion = sandbox.TemplateVersion
	Credential      = sandbox.Credential
	Command         = sandbox.Command
	Run             = sandbox.Run
	Output          = sandbox.Output
	File            = sandbox.File
	Preview         = sandbox.Preview
	Verification    = sandbox.Verification
	Check           = sandbox.Check
	Observer        = sandboxes.Observer
	Stats           = isle.Stats
	StatsProvider   = isle.StatsProvider
)

// Provider is a backend that can do all that atoll offers.
type Provider = adapterprovider.Backend

// Identity tells who a token is of and whether they may have sandboxes.
type Identity = sandboxes.Identity

// WardIdentity asks a Ward: Verifier checks tokens with Ward's public keys,
// and Authz looks callers up.
type WardIdentity struct {
	Verifier *ward.Verifier
	Authz    *authz.Client
}

func (w WardIdentity) Verify(ctx context.Context, token string) (Caller, error) {
	c, err := adapterward.Identity{Verifier: w.Verifier, Authz: w.Authz}.Verify(ctx, token)
	return c, bridgeError(err)
}

func (w WardIdentity) Builder(ctx context.Context, token string) (Caller, error) {
	c, err := adapterward.Identity{Verifier: w.Verifier, Authz: w.Authz}.Builder(ctx, token)
	return c, bridgeError(err)
}

// Definition is a version of a template to publish, and who may use the
// template.
type Definition struct {
	Name        string        `toml:"name"`
	Image       string        `toml:"image"`
	CPU         int           `toml:"cpu"`
	MemoryMiB   int           `toml:"memory_mib"`
	DiskMiB     int           `toml:"disk_mib"`
	DefaultTTL  time.Duration `toml:"default_ttl"`
	MaxTTL      time.Duration `toml:"max_ttl"`
	Public      bool          `toml:"public"`
	Domains     []string      `toml:"domains"`
	Previews    bool          `toml:"previews"`
	Credentials []Credential  `toml:"credentials"`
	Warm        int           `toml:"warm"`
	Allow       []string      `toml:"allow"`
}

func (d Definition) toDomain() sandbox.Definition {
	return sandbox.Definition{
		Name: d.Name, Image: d.Image, CPU: d.CPU, MemoryMiB: d.MemoryMiB, DiskMiB: d.DiskMiB,
		DefaultTTL: d.DefaultTTL, MaxTTL: d.MaxTTL, Public: d.Public, Domains: d.Domains,
		Previews: d.Previews, Credentials: d.Credentials, Warm: d.Warm, Allow: d.Allow,
	}
}

// Validate checks every invariant of d.
func (d Definition) Validate() error {
	return bridgeError(d.toDomain().Validate())
}

// CheckHosts returns an error for a Config.Hosts that cannot be the addresses
// of a machine.
func CheckHosts(hosts []netip.Prefix, noPublicAddress bool) error {
	return bridgeError(sandbox.CheckHosts(hosts, noPublicAddress))
}

// CheckPreviewURL returns an error matching isle.ErrInvalid unless u can be
// Config.PreviewURL.
func CheckPreviewURL(u string) error {
	return bridgeError(sandbox.CheckPreviewURL(u))
}

// Config configures an atoll Service.
type Config struct {
	BackendID       string
	Identity        Identity
	Provider        Provider
	Hosts           []netip.Prefix
	NoPublicAddress bool
	Local           bool
	ProbeImage      string
	PreviewURL      string
	// PreviewMode describes how the preview edge is exposed to clients.
	// It is informational and does not weaken the authorization checks.
	PreviewMode string
	Credentials map[string]string
	WarmFor     time.Duration
	Limits      Limits
	Disk        Disk
	// ReadStorage measures the backing storage of a remote VM cluster, in MiB.
	ReadStorage func(context.Context) (totalMiB, freeMiB int64, err error)
	Parallel    int
	Crew        *crew.Hub
	Layers      []writ.Layer
	Observer
}

// versionCache bridges Service.version with sandboxes.VersionCache.
type versionCache struct {
	sync.Mutex
	value string
	at    time.Time
}

func (v *versionCache) Get(maxAge time.Duration) (string, bool) {
	v.Lock()
	defer v.Unlock()
	if v.value != "" && time.Since(v.at) < maxAge {
		return v.value, true
	}
	return "", false
}

func (v *versionCache) Set(val string) {
	v.Lock()
	v.value, v.at = val, time.Now()
	v.Unlock()
}

func (v *versionCache) Reset() {
	v.Lock()
	v.value, v.at = "", time.Time{}
	v.Unlock()
}

// identityBridge normalizes errors returned by custom Identity implementations
// (such as tests returning authz.ErrDenied or authz.ErrUnavailable) into
// sandbox domain errors while preserving the original error chain.
type identityBridge struct {
	get func() Identity
}

func (b identityBridge) Verify(ctx context.Context, token string) (sandbox.Caller, error) {
	id := b.get()
	if id == nil {
		return sandbox.Caller{}, sandbox.ErrUnauthenticated
	}
	c, err := id.Verify(ctx, token)
	return c, normalizeInputError(err)
}

func (b identityBridge) Builder(ctx context.Context, token string) (sandbox.Caller, error) {
	id := b.get()
	if id == nil {
		return sandbox.Caller{}, sandbox.ErrUnauthenticated
	}
	c, err := id.Builder(ctx, token)
	return c, normalizeInputError(err)
}

// Service is the thin root-package facade over internal/application/sandboxes,
// internal/adapter/*, and internal/port/http.
type Service struct {
	db         *cask.DB
	c          Config
	audit      *wake.Recorder
	backend    string
	denied     []netip.Prefix
	deniedHash string
	site       *sandbox.PreviewSite

	appOnce sync.Once
	app     *sandboxes.Service

	queue struct {
		sync.Mutex
		open bool
	}

	version versionCache
}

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
	if err := persistence.Migrate(ctx, db); err != nil {
		return nil, err
	}
	// Re-run New's bind step through the application service.
	appSvc, err := sandboxes.New(ctx, s.appConfig())
	if err != nil {
		return nil, bridgeError(err)
	}
	s.app = appSvc
	s.appOnce.Do(func() {})
	s.backend = appSvc.Backend()
	s.denied = appSvc.Denied()
	s.deniedHash = appSvc.DeniedHash()
	s.site = appSvc.PreviewSite()
	return s, nil
}

func newService(db *cask.DB, c Config) (*Service, error) {
	if db == nil || c.Provider == nil {
		return nil, isle.ErrInvalid
	}
	auditor, err := persistence.NewAuditor(db)
	if err != nil {
		return nil, err
	}
	s := &Service{db: db, c: c, audit: auditor.Recorder()}
	appSvc, err := sandboxes.NewUnbound(s.appConfigWithAuditor(auditor))
	if err != nil {
		return nil, bridgeError(err)
	}
	s.app = appSvc
	s.appOnce.Do(func() {})
	s.backend = appSvc.Backend()
	s.denied = appSvc.Denied()
	s.deniedHash = appSvc.DeniedHash()
	s.site = appSvc.PreviewSite()
	return s, nil
}

func (s *Service) appConfig() sandboxes.Config {
	var auditor sandboxes.Auditor
	if s.db != nil {
		if a, err := persistence.NewAuditor(s.db); err == nil {
			s.audit = a.Recorder()
			auditor = a
		}
	}
	return s.appConfigWithAuditor(auditor)
}

func (s *Service) appConfigWithAuditor(auditor sandboxes.Auditor) sandboxes.Config {
	var store sandboxes.Store
	if s.db != nil {
		store = persistence.NewStore(s.db)
	}
	var prov sandboxes.Provider
	if s.c.Provider != nil {
		prov = adapterprovider.New(s.c.Provider)
	}
	var sess sandboxes.Sessions
	if s.c.Crew != nil {
		sess = adaptercrew.New(s.c.Crew)
	}
	return sandboxes.Config{
		BackendID:       s.c.BackendID,
		Identity:        identityBridge{get: func() Identity { return s.c.Identity }},
		Provider:        prov,
		Store:           store,
		Auditor:         auditor,
		Sessions:        sess,
		Hosts:           s.c.Hosts,
		NoPublicAddress: s.c.NoPublicAddress,
		Local:           s.c.Local,
		ProbeImage:      s.c.ProbeImage,
		PreviewURL:      s.c.PreviewURL,
		PreviewMode:     s.c.PreviewMode,
		Credentials:     s.c.Credentials,
		WarmFor:         s.c.WarmFor,
		Limits:          s.c.Limits,
		Disk:            s.c.Disk,
		ReadStorage:     s.c.ReadStorage,
		Parallel:        s.c.Parallel,
		Layers:          s.c.Layers,
		Observer:        s.c.Observer,
		VersionCache:    &s.version,
		OnDispatchState: func(open bool) {
			s.queue.Lock()
			s.queue.open = open
			s.queue.Unlock()
		},
	}
}

// svc returns the application Service, lazily building a bare instance when
// Service was constructed as a struct literal in unit tests. Configuration is
// captured at construction and is never rewritten by concurrent requests.
func (s *Service) svc() *sandboxes.Service {
	s.appOnce.Do(func() {
		if s.app == nil {
			s.app = sandboxes.NewBare(s.appConfig(), s.denied, s.site)
		}
	})
	return s.app
}

// HTTP ports.

// Handler serves the tenant API.
func (s *Service) Handler() http.Handler { return porthttp.Handler(s.svc()) }

// ConsolePath is where ConsoleHandler is served, next to Handler.
const ConsolePath = porthttp.ConsolePath

// ConsoleHandler serves the operations of Deck's pages as MCP tools, for an AI
// that works in the name of who signed it in. Each goes through Handler, and
// logger gets a record of each change.
func (s *Service) ConsoleHandler(version string, logger *slog.Logger) (http.Handler, error) {
	return porthttp.ConsoleHandler(s.svc(), version, logger)
}

// PreviewHandler serves browser previews beneath Config.PreviewURL.
func (s *Service) PreviewHandler() http.Handler { return porthttp.PreviewHandler(s.svc()) }

// Tenant queries (pure CQS reads — no writ.Query).

func (s *Service) Offers(ctx context.Context, token string) ([]Offer, error) {
	out, err := s.svc().Queries().Offers(ctx, token)
	return out, bridgeError(err)
}

func (s *Service) Get(ctx context.Context, token, id string) (Lease, error) {
	out, err := s.svc().Queries().Get(ctx, token, id)
	return out, bridgeError(err)
}

func (s *Service) Await(ctx context.Context, token, id string, wait time.Duration) (Lease, error) {
	out, err := s.svc().Queries().Await(ctx, token, id, wait)
	return out, bridgeError(err)
}

func (s *Service) Stats(ctx context.Context, token, id string) (Stats, error) {
	st, err := s.svc().Queries().Stats(ctx, token, id)
	return Stats{
		At: st.At, CPU: st.CPU, CPULimit: st.CPULimit, Memory: st.Memory,
		MemoryLimit: st.MemoryLimit, PIDs: st.PIDs, ReadBytes: st.ReadBytes, WriteBytes: st.WriteBytes,
	}, bridgeError(err)
}

func (s *Service) List(ctx context.Context, token string) ([]Lease, error) {
	out, err := s.svc().Queries().List(ctx, token)
	return out, bridgeError(err)
}

func (s *Service) Command(ctx context.Context, token, lease, id string, wait time.Duration) (Command, error) {
	out, err := s.svc().Queries().Command(ctx, token, lease, id, wait)
	return out, bridgeError(err)
}

func (s *Service) Commands(ctx context.Context, token, lease string) ([]Command, error) {
	out, err := s.svc().Queries().Commands(ctx, token, lease)
	return out, bridgeError(err)
}

func (s *Service) Output(ctx context.Context, token, lease, id string, cursor int64, wait time.Duration) (Output, error) {
	out, err := s.svc().Queries().Output(ctx, token, lease, id, cursor, wait)
	return out, bridgeError(err)
}

func (s *Service) Download(ctx context.Context, token, lease, path string) (io.ReadCloser, error) {
	rc, err := s.svc().Queries().Download(ctx, token, lease, path)
	return rc, bridgeError(err)
}

func (s *Service) Files(ctx context.Context, token, lease, dir string) ([]File, error) {
	out, err := s.svc().Queries().Files(ctx, token, lease, dir)
	return out, bridgeError(err)
}

func (s *Service) RealPath(ctx context.Context, token, lease, path string) (string, error) {
	out, err := s.svc().Queries().RealPath(ctx, token, lease, path)
	return out, bridgeError(err)
}

func (s *Service) Previews(ctx context.Context, token, lease string) ([]Preview, error) {
	out, err := s.svc().Queries().Previews(ctx, token, lease)
	return out, bridgeError(err)
}

// Tenant write commands.

func (s *Service) Apply(ctx context.Context, token, key string, o Order) (Lease, error) {
	out, err := s.svc().Apply(ctx, token, key, o)
	return out, bridgeError(err)
}

func (s *Service) Extend(ctx context.Context, token, id string, ttl time.Duration) (Lease, error) {
	out, err := s.svc().Extend(ctx, token, id, ttl)
	return out, bridgeError(err)
}

func (s *Service) Stop(ctx context.Context, token, id string) error {
	return bridgeError(s.svc().Stop(ctx, token, id))
}

func (s *Service) Start(ctx context.Context, token, lease, key string, r Run) (Command, error) {
	out, err := s.svc().Start(ctx, token, lease, key, r)
	return out, bridgeError(err)
}

func (s *Service) Cancel(ctx context.Context, token, lease, id string) (Command, error) {
	out, err := s.svc().Cancel(ctx, token, lease, id)
	return out, bridgeError(err)
}

func (s *Service) Upload(ctx context.Context, token, lease, path string, r io.Reader) error {
	return bridgeError(s.svc().Upload(ctx, token, lease, path, r))
}

func (s *Service) Remove(ctx context.Context, token, lease, path string) error {
	return bridgeError(s.svc().Remove(ctx, token, lease, path))
}

func (s *Service) Preview(ctx context.Context, token, lease string, port int, ttl time.Duration) (Preview, error) {
	out, err := s.svc().Preview(ctx, token, lease, port, ttl)
	return out, bridgeError(err)
}

func (s *Service) ClosePreview(ctx context.Context, token, lease, id string) error {
	return bridgeError(s.svc().ClosePreview(ctx, token, lease, id))
}

// Sessions (Crew).

func (s *Service) Attach(ctx context.Context, id string, open crew.Open) (crew.Opened, error) {
	out, err := s.svc().Attach(ctx, id, open)
	if err != nil {
		return crew.Opened{}, bridgeError(err)
	}
	opened, _ := out.Payload.(crew.Opened)
	return opened, nil
}

func (s *Service) Record(ctx context.Context, session crew.Session, ref string) error {
	return bridgeError(s.svc().Record(ctx, sandbox.Session{Executor: session.Executor, Generation: session.Generation}, ref))
}

// Background jobs & reconciler.

func (s *Service) Job(interval time.Duration) tick.Job {
	return tick.Job{Name: "atoll.reconcile", Schedule: tick.Every(interval), Run: s.Sweep}
}

func (s *Service) Sweep(ctx context.Context) error {
	return bridgeError(s.svc().Sweep(ctx))
}

func (s *Service) WatchJob(interval time.Duration) tick.Job {
	return tick.Job{Name: "atoll.commands", Schedule: tick.Every(interval), Run: s.WatchCommands}
}

func (s *Service) WatchCommands(ctx context.Context) error {
	return bridgeError(s.svc().WatchCommands(ctx))
}

func (s *Service) Dispatch(ctx context.Context) error {
	return bridgeError(s.svc().Dispatch(ctx))
}

func (s *Service) WarmJob() tick.Job {
	return tick.Job{Name: "atoll.warm", Schedule: tick.Every(5 * time.Second), Run: s.Warm}
}

func (s *Service) Warm(ctx context.Context) error {
	return bridgeError(s.svc().Warm(ctx))
}

func (s *Service) Cool(ctx context.Context) error {
	return bridgeError(s.svc().Cool(ctx))
}

func (s *Service) DiskJob() tick.Job {
	return tick.Job{Name: "atoll.disk", Schedule: tick.Every(max(s.c.Disk.Interval/5, time.Second)), Run: s.ReadDisk}
}

func (s *Service) ReadDisk(ctx context.Context) error {
	return bridgeError(s.svc().ReadDisk(ctx))
}

func (s *Service) ReapJob() tick.Job {
	return tick.Job{Name: "atoll.reap", Schedule: tick.Every(30 * time.Second), Run: s.Reap}
}

func (s *Service) Reap(ctx context.Context) error {
	return bridgeError(s.svc().Reap(ctx))
}

// Operator & metrics methods.

func (s *Service) Templates(ctx context.Context) ([]Template, error) {
	out, err := s.svc().Queries().Templates(ctx)
	return out, bridgeError(err)
}

func (s *Service) Publish(ctx context.Context, operator string, t Definition) (int, error) {
	out, err := s.svc().Publish(ctx, operator, t.toDomain())
	return out, bridgeError(err)
}

func (s *Service) Rollback(ctx context.Context, operator, template string, version int) error {
	return bridgeError(s.svc().Rollback(ctx, operator, template, version))
}

func (s *Service) Disable(ctx context.Context, operator, template string, disabled bool) error {
	return bridgeError(s.svc().Disable(ctx, operator, template, disabled))
}

func (s *Service) Revoke(ctx context.Context, operator, template string, version int) (int, error) {
	out, err := s.svc().Revoke(ctx, operator, template, version)
	return out, bridgeError(err)
}

func (s *Service) SetQuota(ctx context.Context, operator, tenant string, q *Quota) error {
	return bridgeError(s.svc().SetQuota(ctx, operator, tenant, q))
}

func (s *Service) Verify(ctx context.Context, operator string) (Verification, error) {
	out, err := s.svc().Verify(ctx, operator)
	return out, bridgeError(err)
}

func (s *Service) Admits(ctx context.Context) error {
	return bridgeError(s.svc().Queries().Admits(ctx))
}

func (s *Service) FreeDisk(ctx context.Context) (int64, bool, error) {
	mib, ok, err := s.svc().Queries().FreeDisk(ctx)
	return mib, ok, bridgeError(err)
}

func (s *Service) Counts(ctx context.Context) (Counts, error) {
	out, err := s.svc().Queries().Counts(ctx)
	return out, bridgeError(err)
}

func (s *Service) Leases(ctx context.Context, f LeaseFilter) ([]ActiveLease, error) {
	out, err := s.svc().Queries().Leases(ctx, f)
	return out, bridgeError(err)
}

func (s *Service) StopLeases(ctx context.Context, operator string, f LeaseFilter) (int, error) {
	out, err := s.svc().StopLeases(ctx, operator, f)
	return out, bridgeError(err)
}

func (s *Service) Review(ctx context.Context) ([]Unresolved, error) {
	out, err := s.svc().Queries().Review(ctx)
	return out, bridgeError(err)
}

func (s *Service) ResolveAbsent(ctx context.Context, id string, checks int, operator, evidence string) error {
	return bridgeError(s.svc().ResolveAbsent(ctx, id, checks, operator, evidence))
}

func (s *Service) Callers(ctx context.Context, app string) ([]string, error) {
	out, err := s.svc().Queries().Callers(ctx, app)
	return out, bridgeError(err)
}

func (s *Service) Holdings(ctx context.Context, app, id string) (Holdings, error) {
	out, err := s.svc().Queries().Holdings(ctx, app, id)
	return out, bridgeError(err)
}

func (s *Service) CallerDeleted(ctx context.Context, app, id string, at time.Time) error {
	return bridgeError(s.svc().CallerDeleted(ctx, app, id, at))
}

func (s *Service) AppDeleted(ctx context.Context, app string, at time.Time) error {
	return bridgeError(s.svc().AppDeleted(ctx, app, at))
}

// compatError preserves both the public isle/authz sentinel error and the
// underlying sandbox domain error (including any *sandbox.Refusal).
type compatError struct {
	primary error
	cause   error
	text    string
}

func (e *compatError) Error() string {
	if e.text != "" {
		return e.primary.Error() + ": " + e.text
	}
	return e.primary.Error()
}

func (e *compatError) Unwrap() []error { return []error{e.primary, e.cause} }

// bridgeError ensures exported calls returning domain errors also match
// historic public sentinels (isle.Err*, authz.Err*) with errors.Is while
// preserving refusal text and prefix formatting.
func bridgeError(err error) error {
	if err == nil {
		return nil
	}
	text, _ := sandbox.RefusalText(err)
	wrap := func(target error) error {
		if errors.Is(err, target) {
			return err
		}
		return &compatError{primary: target, cause: err, text: text}
	}
	switch {
	case errors.Is(err, sandbox.ErrInvalid):
		return wrap(isle.ErrInvalid)
	case errors.Is(err, sandbox.ErrMissing):
		return wrap(isle.ErrMissing)
	case errors.Is(err, sandbox.ErrUnsupported):
		return wrap(isle.ErrUnsupported)
	case errors.Is(err, sandbox.ErrUnknown):
		return wrap(isle.ErrUnknown)
	case errors.Is(err, sandbox.ErrDenied):
		return wrap(authz.ErrDenied)
	case errors.Is(err, sandbox.ErrRateLimited):
		return wrap(authz.ErrRateLimited)
	case errors.Is(err, sandbox.ErrUnavailable):
		return wrap(authz.ErrUnavailable)
	default:
		return err
	}
}

// normalizeInputError maps historic authz/isle sentinel errors into sandbox
// domain errors while keeping the original error in the unwrap chain.
func normalizeInputError(err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, authz.ErrDenied) && !errors.Is(err, sandbox.ErrDenied):
		return fmt.Errorf("%w: %w", sandbox.ErrDenied, err)
	case errors.Is(err, authz.ErrRateLimited) && !errors.Is(err, sandbox.ErrRateLimited):
		return fmt.Errorf("%w: %w", sandbox.ErrRateLimited, err)
	case errors.Is(err, authz.ErrUnavailable) && !errors.Is(err, sandbox.ErrUnavailable):
		return fmt.Errorf("%w: %w", sandbox.ErrUnavailable, err)
	case errors.Is(err, isle.ErrInvalid) && !errors.Is(err, sandbox.ErrInvalid):
		return fmt.Errorf("%w: %w", sandbox.ErrInvalid, err)
	case errors.Is(err, isle.ErrMissing) && !errors.Is(err, sandbox.ErrMissing):
		return fmt.Errorf("%w: %w", sandbox.ErrMissing, err)
	case errors.Is(err, isle.ErrUnsupported) && !errors.Is(err, sandbox.ErrUnsupported):
		return fmt.Errorf("%w: %w", sandbox.ErrUnsupported, err)
	case errors.Is(err, isle.ErrUnknown) && !errors.Is(err, sandbox.ErrUnknown):
		return fmt.Errorf("%w: %w", sandbox.ErrUnknown, err)
	default:
		return err
	}
}
