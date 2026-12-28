package app

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"sync/atomic"
	"time"

	"github.com/luminyra/atoll"
	"github.com/luminyra/cask"
	"github.com/luminyra/cask/postgres"
	"github.com/luminyra/disc"
	"github.com/luminyra/disc/consul"
	"github.com/luminyra/ioc"
	"github.com/luminyra/obs/otelcask"
	"github.com/luminyra/obs/otelresil"
	"github.com/luminyra/obs/oteltick"
	"github.com/luminyra/obs/oteltrans"
	"github.com/luminyra/obs/telemetry"
	"github.com/luminyra/seal/workload"
	"github.com/luminyra/sl"
	"github.com/luminyra/srv"
	"github.com/luminyra/tick"
	"github.com/luminyra/ward/authz"
	ward "github.com/luminyra/ward/sdk"
	"github.com/luminyra/ward/sdk/apps"
	"github.com/luminyra/writ"
	"github.com/luminyra/writ/otelwrit"
)

// Options are the parts of Run that a test or a main function chooses.
type Options struct {
	// Version is reported in telemetry.
	Version string
	// Log receives the log; nil means standard error.
	Log io.Writer
	// Lookup reads the environment; nil means os.LookupEnv.
	Lookup func(string) (string, bool)
	// Started, when set, is called once every listener accepts, with the
	// bound address of each: "api", "internal" and "preview".
	Started func(map[string]net.Addr)
}

// baseLogger is the logger before telemetry wraps it: the telemetry reports
// failed exports to it, so that they are not exported in turn.
type baseLogger struct{ *slog.Logger }

// Run serves the lease API and reconciles leases until ctx ends, then
// drains and shuts down. args are the command-line arguments.
func Run(ctx context.Context, args []string, o Options) (err error) {
	out := output(o)
	cfg, err := Load(args, o.Lookup, out)
	if err != nil {
		return err
	}
	var missing []error
	for _, s := range []struct {
		name string
		set  bool
	}{
		{"ward_origin", cfg.WardOrigin != ""},
		{"auth.issuer", cfg.Auth.Issuer != ""},
		{"auth.apps", len(cfg.Auth.Apps) > 0},
		{"network.hosts, the addresses of the sandboxes' machine,", len(cfg.Network.Hosts) > 0},
		{"users = \"internal\", which confirms that no code of external users runs here,", cfg.Users != ""},
	} {
		if !s.set {
			missing = append(missing, fmt.Errorf("%s is required to serve", s.name))
		}
	}
	if len(missing) > 0 {
		return srv.UsageError(errors.Join(missing...))
	}
	logger := sl.New(out, cfg.Log, telemetry.LogMiddleware())
	slog.SetDefault(logger)
	logger.Info("atoll starting", slog.String("version", o.Version), slog.Any("config", Program(o.Lookup, out).Redact(cfg)))

	if cfg.Provider != "cubesandbox" && cfg.Isolation == "container" {
		logger.Warn("sandboxes share the kernel of their machine: run only code and agents of people you trust, on a machine with nothing else on it")
	}

	c := ioc.New()
	register(c, cfg, o, logger)
	defer func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		err = errors.Join(err, c.Close(ctx))
	}()
	s, err := c.Resolve[*Service]()
	if err != nil {
		return err
	}
	return s.lifecycle.Run(ctx)
}

// UpgradeV010 runs offline. The old binding predates OpenOperator and
// the new provider must not be contacted during the upgrade.
func UpgradeV010(ctx context.Context, args []string, o Options, backend, revision, evidence string) (err error) {
	cfg, err := Load(args, o.Lookup, output(o))
	if err != nil {
		return err
	}
	db, err := open(cfg, nil)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := db.Close(); closeErr != nil {
			err = errors.Join(err, redact("closing the database", closeErr, cfg))
		}
	}()
	if err := atoll.UpgradeV010(ctx, db, backend, revision, evidence); err != nil {
		return redact("cannot upgrade v0.1.0", err, cfg)
	}
	return nil
}

// Operate opens the operators' part of atoll for the configured backend,
// without migrating, and passes it to fn with the operator's name, their
// database login. args are the command-line arguments after the command.
func Operate(ctx context.Context, args []string, o Options, fn func(op atoll.Operator, operator string) error) error {
	out := output(o)
	cfg, err := Load(args, o.Lookup, out)
	if err != nil {
		return err
	}
	slog.SetDefault(sl.New(out, cfg.Log))
	c, err := cfg.controller()
	if err != nil {
		return srv.UsageError(err)
	}
	db, err := open(cfg, nil)
	if err != nil {
		return err
	}
	defer db.Close()
	op, err := atoll.OpenOperator(ctx, db, c)
	if err != nil {
		return redact("cannot open this backend; start atoll once first", err, cfg)
	}
	operator, err := db.Get[string](ctx, "SELECT session_user::text")
	if err != nil {
		return redact("cannot identify the operator", err, cfg)
	}
	return fn(op, operator)
}

func output(o Options) io.Writer {
	if o.Log == nil {
		return os.Stderr
	}
	return o.Log
}

// open opens the database. The error keeps the cause without the
// connection URL or password.
func open(cfg Config, hook cask.Hook) (*cask.DB, error) {
	db, err := cask.Open(postgres.Driver, cfg.Database, cask.Config{Dialect: cask.Postgres, Hook: hook})
	if err != nil {
		return nil, redact("database unavailable", err, cfg)
	}
	return db, nil
}

// register adds atoll's parts to c. The container closes them in reverse:
// the database before the telemetry.
func register(c *ioc.Container, cfg Config, o Options, logger *slog.Logger) {
	c.Supply(cfg)
	c.Supply(o)
	c.Supply(baseLogger{logger})
	c.Provide(func(c *ioc.Container) (*telemetry.Instruments, error) {
		cfg := c.Need[Config]()
		tc := cfg.Telemetry
		// The internal listener serves /metrics.
		tc.Prometheus = tc.Prometheus || !cfg.Internal.Disabled
		ins, err := telemetry.Setup(context.Background(), tc,
			telemetry.WithService("atoll", c.Need[Options]().Version), telemetry.WithErrorLogger(c.Need[baseLogger]().Logger))
		if err != nil {
			return nil, fmt.Errorf("telemetry: %w", err)
		}
		return ins, nil
	})
	// With telemetry.otlp_logs, records also go to the collector.
	c.Provide(func(c *ioc.Container) (*slog.Logger, error) {
		logger := slog.New(c.Need[*telemetry.Instruments]().LogHandler(c.Need[baseLogger]().Handler()))
		slog.SetDefault(logger)
		return logger, nil
	})
	c.Provide(func(c *ioc.Container) (*cask.DB, error) {
		return open(c.Need[Config](), otelcask.Hook(c.Need[*telemetry.Instruments]()))
	})
	c.Provide(func(c *ioc.Container) (membership, error) {
		cfg := c.Need[Config]()
		d, a, err := consul.Join(cfg.Discovery, "atoll", map[string]string{disc.MetaProtocol: "http"}, c.Need[*slog.Logger]())
		if err != nil {
			return membership{}, srv.UsageError(fmt.Errorf("discovery: %w", err))
		}
		id, err := workload.New(cfg.Identity, "atoll", c.Need[*slog.Logger]())
		if err != nil {
			return membership{}, srv.UsageError(fmt.Errorf("identity: %w", err))
		}
		return membership{d, a, id}, nil
	})
	// Ward's API of principals, by name and with atoll's identity when they
	// are configured.
	c.Provide(func(c *ioc.Container) (*oteltrans.HTTPClient, error) {
		cfg, m, ins := c.Need[Config](), c.Need[membership](), c.Need[*telemetry.Instruments]()
		client, err := oteltrans.NewHTTPClient(ins, oteltrans.HTTPConfig{
			Name: "ward", Target: cfg.WardOrigin, Discoverer: m.discoverer, Identity: m.identity,
			Timeout: 5 * time.Second, Metrics: otelresil.New(ins),
		})
		if err != nil {
			return nil, srv.UsageError(fmt.Errorf("ward_origin: %w", err))
		}
		return client, nil
	})
	c.Provide(func(c *ioc.Container) (*authz.Client, error) {
		client := c.Need[*oteltrans.HTTPClient]()
		a, err := authz.NewClientWith(client.Origin, client.Client)
		if err != nil {
			return nil, srv.UsageError(fmt.Errorf("ward_origin: %w", err))
		}
		return a, nil
	})
	c.Provide(func(c *ioc.Container) (atoll.Identity, error) {
		cfg, m := c.Need[Config]().Auth, c.Need[membership]()
		jwks := cfg.JWKS
		if m.identity != nil {
			jwks.Client = m.identity.HTTPClient("ward")
		}
		v, err := ward.NewVerifier(ward.VerifierConfig{Issuer: cfg.Issuer, Apps: cfg.Apps, JWKSURL: cfg.JWKSURL, JWKS: jwks, Leeway: cfg.Leeway})
		if err != nil {
			return nil, srv.UsageError(fmt.Errorf("auth: %w", err))
		}
		return atoll.WardIdentity{Verifier: v, Authz: c.Need[*authz.Client]()}, nil
	})
	c.Provide(newService)
}

// membership is atoll's place among the services: the discoverer of
// disc:/// targets and the announcer, both nil without discovery, and its
// identity, nil without one.
type membership struct {
	discoverer disc.Discoverer
	announcer  *disc.Announcer
	identity   *workload.Identity
}

// Service is the assembled atoll process: the internal listener first, so
// that atoll answers /livez while it migrates, then the controller, the
// reconciler and the lease API.
type Service struct {
	lifecycle *srv.App
}

func newService(c *ioc.Container) (*Service, error) {
	cfg, logger, ins := c.Need[Config](), c.Need[*slog.Logger](), c.Need[*telemetry.Instruments]()
	db, identity := c.Need[*cask.DB](), c.Need[atoll.Identity]()
	controller, err := cfg.controller()
	if err != nil {
		return nil, srv.UsageError(err)
	}
	controller.Identity = identity
	// Each use case and transition gets a span and a duration.
	controller.Layers = []writ.Layer{otelwrit.Middleware(ins)}
	controller.Observer = observer(ins)
	m, client := c.Need[membership](), c.Need[*oteltrans.HTTPClient]()
	life := cfg.Lifecycle
	life.Logger = logger
	if m.announcer != nil && life.WithdrawTimeout == 0 {
		// The announcer withdraws atoll before the API drains.
		life.WithdrawTimeout = cmp.Or(cfg.Discovery.Announce.Timeout, 5*time.Second)
	}
	lifecycle, err := srv.New(life)
	if err != nil {
		return nil, srv.UsageError(err)
	}
	lifecycle.Check("postgres", db.Ping)

	var deleter deleter
	directory := &apps.Directory{URL: client.Origin, Client: client.Client}
	addrs := map[string]func() net.Addr{}
	if !cfg.Internal.Disabled {
		routes := map[string]http.Handler{"GET /metrics": ins.PrometheusHandler()}
		if hook := cfg.Ward.Webhook; hook.configured() {
			h, err := ward.Webhook{Events: deletions(&deleter, directory, logger), Secrets: hook.Secrets, AppSecrets: hook.AppSecrets, Logger: logger}.Handler()
			if err != nil {
				return nil, srv.UsageError(fmt.Errorf("ward.webhook: %w", err))
			}
			routes["POST "+hook.Path] = h
		}
		internal := lifecycle.InternalServer(cfg.Internal.Addr, routes)
		addrs["internal"] = internal.Addr
		lifecycle.Add(srv.Serve("internal", internal))
	}
	// Long polls and files move these deadlines on for themselves.
	api := &http.Server{
		ReadTimeout:  10 * time.Second,
		WriteTimeout: 60 * time.Second,
		IdleTimeout:  time.Minute,
		ErrorLog:     slog.NewLogLogger(logger.Handler(), slog.LevelDebug),
		TLSConfig:    m.identity.ServerTLS(),
	}
	// Previews stream for as long as they like, so only the headers have a
	// deadline, and a shutdown ends those that are open.
	open, hangUp := context.WithCancel(context.Background())
	previews := &http.Server{
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       time.Minute,
		ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelDebug),
		BaseContext:       func(net.Listener) context.Context { return open },
	}
	previews.RegisterOnShutdown(hangUp)
	if m.identity != nil {
		lifecycle.Add(srv.Worker("identity", m.identity.Run))
	}
	scheduler := &tick.Scheduler{Logger: logger, Observe: oteltick.Observe(ins, nil)}
	// The controller, for what runs beside it.
	var serving atomic.Pointer[atoll.Service]
	lifecycle.Add(srv.Hook("controller", func(ctx context.Context) error {
		s, err := atoll.New(ctx, db, controller)
		if errors.Is(err, atoll.ErrBackend) {
			return err
		}
		if err != nil {
			return redact("configuration or migration failed", err, cfg)
		}
		deleter.Store(s)
		serving.Store(s)
		if err := watch(ins, s); err != nil {
			return err
		}
		if err := s.Admits(ctx); err != nil {
			logger.Warn("no leases are admitted yet", slog.Any("error", err))
		}
		// Each run of a job is a trace of its own.
		for _, j := range []tick.Job{s.Job(cfg.Leases.Reconcile), s.WatchJob(cfg.Commands.Watch), s.DiskJob(), s.ReapJob(), s.WarmJob()} {
			scheduler.Add(oteltick.Job(ins, j))
		}
		// The calling service, by its certificate or service token.
		handler := m.identity.HTTP(s.Handler())
		if cfg.AccessLog {
			handler = sl.HTTPMiddleware(logger, sl.HTTPConfig{RequestIDHeader: "X-Request-Id"})(handler)
		}
		// Outermost, so that the access log records the server span.
		api.Handler = ins.HTTP(handler)
		previews.Handler = s.PreviewHandler()
		return nil
	}, nil))
	// Stopped in reverse: last what deletes the sandboxes kept in advance.
	lifecycle.Add(srv.Hook("spares", nil, func(ctx context.Context) error {
		if s := serving.Load(); s != nil {
			return s.Cool(ctx)
		}
		return nil
	}))
	lifecycle.Add(srv.Hook("reconciler", scheduler.Start, scheduler.Shutdown))
	lifecycle.Add(srv.Worker("dispatcher", func(ctx context.Context) error { return serving.Load().Dispatch(ctx) }))
	if cfg.Ward.Events.Enabled {
		consumer, closeNATS, err := wardConsumer(cfg.Ward.Events, &deleter, directory, logger)
		if err != nil {
			return nil, srv.UsageError(redact("ward.events", err, cfg))
		}
		lifecycle.Add(srv.Hook("ward-nats", nil, closeNATS))
		lifecycle.Add(srv.Serve("ward", consumer))
	} else if !cfg.Ward.Webhook.configured() {
		logger.Warn("atoll does not hear of whom Ward deletes, and their sandboxes run on until they expire: set ward.events or ward.webhook")
	}
	server := srv.HTTP(cfg.Addr, api)
	addrs["api"] = server.Addr
	lifecycle.Add(srv.Serve("api", server))
	if cfg.Preview.URL != "" {
		server := srv.HTTP(cfg.Preview.Addr, previews)
		addrs["preview"] = server.Addr
		lifecycle.Add(srv.Serve("preview", server))
	}
	if m.announcer != nil {
		lifecycle.Add(srv.Serve("announce", m.announcer))
	}
	lifecycle.Add(srv.Hook("ward-client", nil, func(context.Context) error { client.Close(); return nil }))
	started := c.Need[Options]().Started
	lifecycle.Add(srv.Hook("started", func(context.Context) error {
		bound := map[string]net.Addr{}
		for name, addr := range addrs {
			if a := addr(); a != nil {
				bound[name] = a
				logger.Info("listening", slog.String("listener", name), slog.String("address", a.String()))
			}
		}
		if started != nil {
			started(bound)
		}
		return nil
	}, nil))
	return &Service{lifecycle: lifecycle}, nil
}
