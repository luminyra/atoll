// Package app assembles and runs the atoll process: its configuration, the
// database, the sandbox provider, the Ward client, telemetry, the
// reconciler and the servers that srv runs.
package app

import (
	"errors"
	"flag"
	"io"
	"os"
	"time"

	"github.com/luminyra/cask"
	"github.com/luminyra/codec/toml"
	"github.com/luminyra/conf"
	"github.com/luminyra/disc"
	"github.com/luminyra/disc/consul"
	"github.com/luminyra/isle"
	"github.com/luminyra/isle/opensandbox"
	"github.com/luminyra/obs/telemetry"
	"github.com/luminyra/seal/workload"
	"github.com/luminyra/sl"
	"github.com/luminyra/srv"
	"github.com/luminyra/veto"
	"github.com/luminyra/ward/authz"
)

// Config is atoll's configuration. Each setting comes, in this order of
// precedence, from a flag, an ATOLL_ variable, the TOML file that -config
// or ATOLL_CONFIG names, or its default.
type Config struct {
	// Addr is the address of the lease API. Keep it on loopback or behind
	// TLS.
	Addr string `toml:"addr" env:"ADDR" default:"127.0.0.1:9148" usage:"address of the lease API"`
	// WardOrigin is Ward's origin: HTTPS, or HTTP on loopback; or
	// disc:///ward-http, Ward's HTTP instances as discovery reports them.
	// Serving requires it; the review commands do not.
	WardOrigin string `toml:"ward_origin" env:"WARD_ORIGIN" usage:"Ward origin, HTTPS or loopback HTTP, or disc:///ward-http; required to serve"`
	// BackendID distinguishes clusters or accounts that share the same
	// provider endpoint.
	BackendID string `toml:"backend_id" env:"BACKEND_ID" required:"true" usage:"ID of the provider cluster or account"`
	// Provider is the sandbox provider: fly or opensandbox.
	Provider string `toml:"provider" env:"PROVIDER" required:"true" usage:"sandbox provider: fly or opensandbox"`
	// ProviderKey is the provider's API key or token.
	ProviderKey string `toml:"provider_key" env:"PROVIDER_KEY" secret:"true" usage:"provider API key"`
	// Origin is the OpenSandbox server's origin.
	Origin string `toml:"origin" env:"ORIGIN" usage:"OpenSandbox origin"`
	// FlyAPI is the Fly Machines API origin.
	FlyAPI string `toml:"fly_api" env:"FLY_API" default:"https://api.machines.dev" usage:"Fly Machines API origin"`
	// FlyApp is the Fly app that runs the machines.
	FlyApp string `toml:"fly_app" env:"FLY_APP" usage:"Fly app of the machines"`
	// Template and Image name the template that every lease runs. Serving
	// requires them; the review commands do not.
	Template  string          `toml:"template" env:"TEMPLATE" usage:"template name; required to serve"`
	Image     string          `toml:"image" env:"IMAGE" usage:"template image; required to serve"`
	CPU       int             `toml:"cpu" env:"CPU" default:"1" usage:"CPUs per sandbox"`
	MemoryMiB int             `toml:"memory_mib" env:"MEMORY_MIB" default:"256" usage:"memory per sandbox in MiB"`
	Leases    Leases          `toml:"leases" env:"LEASES"`
	Database  cask.PoolConfig `toml:"database" env:"DATABASE"`
	Internal  Internal        `toml:"internal" env:"INTERNAL"`
	// AccessLog logs each request to the lease API.
	AccessLog bool             `toml:"access_log" env:"ACCESS_LOG" usage:"log each API request"`
	Log       sl.Config        `toml:"log" env:"LOG"`
	Telemetry telemetry.Config `toml:"telemetry" env:"TELEMETRY"`
	Lifecycle srv.Config       `toml:"lifecycle" env:"LIFECYCLE"`
	// Discovery registers the lease API in Consul while atoll is ready, as
	// atoll, and resolves a disc:/// ward_origin.
	Discovery consul.ServiceConfig `toml:"discovery" env:"DISCOVERY"`
	// Identity is atoll's identity among the platform's services: the API
	// serves mutual TLS with it, and atoll calls Ward with it.
	Identity workload.Config `toml:"identity" env:"IDENTITY"`
}

// Leases bounds the leases of each tenant and says how often the
// reconciler runs.
type Leases struct {
	Limit     int           `toml:"limit" env:"LIMIT" default:"1" usage:"active leases per tenant"`
	TTL       time.Duration `toml:"ttl" env:"TTL" default:"15m" usage:"lifetime of a lease, 1s to 24h"`
	Reconcile time.Duration `toml:"reconcile" env:"RECONCILE" default:"2s" usage:"how often leases are reconciled with the provider"`
}

// Internal serves /livez, /readyz and /metrics, which clients must not
// reach.
type Internal struct {
	Addr     string `toml:"addr" env:"ADDR" default:"127.0.0.1:9149" usage:"address of /livez, /readyz and /metrics"`
	Disabled bool   `toml:"disabled" env:"DISABLED" usage:"serve no internal listener"`
}

// Validate checks the provider settings, the template, the lease bounds
// and Ward's origin, without reporting secret values.
func (c Config) Validate() error {
	return veto.All(
		veto.Field("provider", c.Provider, veto.OneOf("fly", "opensandbox")),
		veto.When(c.Provider == "fly", veto.Field("fly_app", c.FlyApp, veto.Required)),
		veto.When(c.Provider == "opensandbox", veto.Field("origin", c.Origin, veto.Required)),
		veto.Field("ward_origin", c.WardOrigin, func(s string) error {
			if _, ok := disc.Target(s); ok {
				if !c.Discovery.Enabled {
					return veto.Fail("DISCOVERY", "disc:/// needs discovery.enabled")
				}
				return nil
			}
			if _, err := authz.NewClient(s); s != "" && err != nil {
				return veto.Fail("ORIGIN", "must be an HTTPS origin, HTTP on loopback, or disc:///<service>")
			}
			return nil
		}),
		veto.Field("cpu", c.CPU, veto.Min(1)),
		veto.Field("memory_mib", c.MemoryMiB, veto.Min(1)),
		veto.Field("leases.limit", c.Leases.Limit, veto.Min(1)),
		veto.Field("leases.ttl", c.Leases.TTL, veto.Between(time.Second, 24*time.Hour)),
		veto.Field("leases.reconcile", c.Leases.Reconcile, veto.Min(100*time.Millisecond)),
	)
}

// provider returns the configured sandbox provider.
func (c Config) provider() (isle.Provider, error) {
	if c.Provider == "fly" {
		return isle.NewFly(c.FlyAPI, c.FlyApp, c.ProviderKey)
	}
	return opensandbox.New(c.Origin, c.ProviderKey)
}

// Program returns how atoll loads its configuration.
func Program(lookup func(string) (string, bool), out io.Writer) conf.Program {
	if lookup == nil {
		lookup = os.LookupEnv
	}
	return conf.Program{Name: "atoll", Decode: toml.Unmarshal, Keys: "toml", Env: true, Lookup: lookup, Output: out}
}

// Load reads and validates the configuration. A problem with it is a usage
// error; -h returns an error that wraps flag.ErrHelp.
func Load(args []string, lookup func(string) (string, bool), out io.Writer) (Config, error) {
	program := Program(lookup, out)
	cfg, err := program.Load[Config](args)
	if err != nil && !errors.Is(err, flag.ErrHelp) {
		return cfg, srv.UsageError(err)
	}
	return cfg, err
}
