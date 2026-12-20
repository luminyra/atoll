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
	"time"

	"github.com/luminyra/atoll"
	"github.com/luminyra/cask"
	"github.com/luminyra/disc"
	"github.com/luminyra/disc/consul"
	"github.com/luminyra/ioc"
	"github.com/luminyra/isle"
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
	// bound address of each: "api" and "internal".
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
	for _, s := range [][2]string{{"ward_origin", cfg.WardOrigin}, {"template", cfg.Template}, {"image", cfg.Image}} {
		if s[1] == "" {
			missing = append(missing, fmt.Errorf("%s is required to serve", s[0]))
		}
	}
	if len(missing) > 0 {
		return srv.UsageError(errors.Join(missing...))
	}
	logger := sl.New(out, cfg.Log, telemetry.LogMiddleware())
	slog.SetDefault(logger)
	logger.Info("atoll starting", slog.String("version", o.Version), slog.Any("config", Program(o.Lookup, out).Redact(cfg)))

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

// Review opens the trusted maintenance operations for the configured
// backend, without migrating, and passes them to fn. args are the
// command-line arguments after the review command; db lets fn identify the
// operator.
func Review(ctx context.Context, args []string, o Options, fn func(atoll.Reviewer, *cask.DB) error) error {
	out := output(o)
	cfg, err := Load(args, o.Lookup, out)
	if err != nil {
		return err
	}
	slog.SetDefault(sl.New(out, cfg.Log))
	db, err := open(cfg, nil)
	if err != nil {
		return err
	}
	defer db.Close()
	p, err := cfg.provider()
	if err != nil {
		return srv.UsageError(err)
	}
	reviewer, err := atoll.OpenReviewer(ctx, db, p, cfg.BackendID)
	if err != nil {
		return redact("cannot open reviewer for this backend", err, cfg)
	}
	return fn(reviewer, db)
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
	db, err := cask.Open("pgx", cfg.Database, cask.Config{Dialect: cask.Postgres, Hook: hook})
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
	c.Provide(func(c *ioc.Container) (isle.Provider, error) {
		p, err := c.Need[Config]().provider()
		if err != nil {
			return nil, srv.UsageError(err)
		}
		return p, nil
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
	// Ward's delegation API, by name and with atoll's identity when they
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
		ward, err := authz.NewClientWith(client.Origin, client.Client)
		if err != nil {
			return nil, srv.UsageError(fmt.Errorf("ward_origin: %w", err))
		}
		return ward, nil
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
	db, p, ward := c.Need[*cask.DB](), c.Need[isle.Provider](), c.Need[*authz.Client]()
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

	addrs := map[string]func() net.Addr{}
	if !cfg.Internal.Disabled {
		internal := lifecycle.InternalServer(cfg.Internal.Addr, map[string]http.Handler{
			"GET /metrics": ins.PrometheusHandler(),
		})
		addrs["internal"] = internal.Addr
		lifecycle.Add(srv.Serve("internal", internal))
	}
	api := &http.Server{
		ReadTimeout:  10 * time.Second,
		WriteTimeout: 60 * time.Second,
		IdleTimeout:  time.Minute,
		ErrorLog:     slog.NewLogLogger(logger.Handler(), slog.LevelDebug),
		TLSConfig:    m.identity.ServerTLS(),
	}
	if m.identity != nil {
		lifecycle.Add(srv.Worker("identity", m.identity.Run))
	}
	scheduler := &tick.Scheduler{Logger: logger, Observe: oteltick.Observe(ins, nil)}
	lifecycle.Add(srv.Hook("controller", func(ctx context.Context) error {
		s, err := atoll.New(ctx, db, atoll.Config{
			BackendID: cfg.BackendID,
			Template:  isle.Spec{Template: cfg.Template, Image: cfg.Image, CPU: cfg.CPU, MemoryMiB: cfg.MemoryMiB},
			Limit:     cfg.Leases.Limit,
			TTL:       cfg.Leases.TTL,
			Ward:      ward,
			Provider:  p,
			// Each use case and transition gets a span and a duration.
			Layers: []writ.Layer{otelwrit.Middleware(ins)},
		})
		if errors.Is(err, atoll.ErrBackend) {
			return err
		}
		if err != nil {
			return redact("configuration or migration failed", err, cfg)
		}
		// Each reconcile run is a trace of its own.
		scheduler.Add(oteltick.Job(ins, s.Job(cfg.Leases.Reconcile)))
		// The calling service, by its certificate or service token.
		handler := m.identity.HTTP(s.Handler())
		if cfg.AccessLog {
			handler = sl.HTTPMiddleware(logger, sl.HTTPConfig{RequestIDHeader: "X-Request-Id"})(handler)
		}
		// Outermost, so that the access log records the server span.
		api.Handler = ins.HTTP(handler)
		return nil
	}, nil))
	lifecycle.Add(srv.Hook("reconciler", scheduler.Start, scheduler.Shutdown))
	server := srv.HTTP(cfg.Addr, api)
	addrs["api"] = server.Addr
	lifecycle.Add(srv.Serve("api", server))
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
