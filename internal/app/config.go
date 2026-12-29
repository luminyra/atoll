// Package app assembles and runs the atoll process: its configuration, the
// database, the sandbox provider, the Ward client, telemetry, the
// reconciler and the servers that srv runs.
package app

import (
	"context"
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/luminyra/atoll"
	"github.com/luminyra/atoll/internal/adapter/provider/cubesandbox"
	"github.com/luminyra/atoll/internal/adapter/provider/dockernative"
	"github.com/luminyra/cask"
	"github.com/luminyra/codec/toml"
	"github.com/luminyra/conf"
	"github.com/luminyra/disc"
	"github.com/luminyra/disc/consul"
	dovenats "github.com/luminyra/dove/nats"
	"github.com/luminyra/hail"
	"github.com/luminyra/isle"
	"github.com/luminyra/isle/opensandbox"
	"github.com/luminyra/isle/opensandbox/docker"
	"github.com/luminyra/obs/telemetry"
	"github.com/luminyra/seal"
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
	// Addr is the address of the lease API. Requests carry access tokens, so
	// one that others reach needs Identity, which serves TLS, or
	// BehindTLSProxy.
	Addr string `toml:"addr" env:"ADDR" default:"127.0.0.1:9148" usage:"address of the lease API; one that is not loopback needs identity.enabled or behind_tls_proxy"`
	// BehindTLSProxy confirms that a proxy which serves TLS is the only way
	// to an Addr that others reach.
	BehindTLSProxy bool `toml:"behind_tls_proxy" env:"BEHIND_TLS_PROXY" usage:"confirms that only a TLS proxy reaches an addr that is not loopback"`
	// WardOrigin is Ward's origin: HTTPS, or HTTP on loopback; or
	// disc:///ward-http, Ward's HTTP instances as discovery reports them.
	// Serving requires it; the operators' commands do not.
	WardOrigin string `toml:"ward_origin" env:"WARD_ORIGIN" usage:"Ward origin, HTTPS or loopback HTTP, or disc:///ward-http; required to serve"`
	// BackendID distinguishes clusters or accounts that share the same
	// provider endpoint.
	BackendID string `toml:"backend_id" env:"BACKEND_ID" required:"true" usage:"ID of the provider cluster or account"`
	// Provider selects the sandbox runtime. Existing deployments keep their configured provider.
	Provider string     `toml:"provider" env:"PROVIDER" required:"true" usage:"sandbox provider: docker (OpenSandbox components), docker-native (offline Docker Engine), opensandbox (server), or cubesandbox (offline microVM)"`
	Cube     CubeConfig `toml:"cube" env:"CUBE"`
	Docker   Docker     `toml:"docker" env:"DOCKER"`
	// ProviderKey is the provider's API key or token.
	ProviderKey string `toml:"provider_key" env:"PROVIDER_KEY" secret:"true" usage:"provider API key"`
	// Origin locates CubeAPI or the OpenSandbox server. The OpenSandbox server's
	// proxy into the sandboxes checks no key: whoever reaches the server and
	// knows a sandbox's ID runs commands in it as root.
	Origin string `toml:"origin" env:"ORIGIN" usage:"CubeAPI or OpenSandbox origin; remote connections require HTTPS, and OpenSandbox also requires allow_remote_origin"`
	// AllowRemoteOrigin confirms that the only way to an Origin elsewhere is
	// a proxy that checks the OPEN-SANDBOX-API-KEY header or client
	// certificates.
	AllowRemoteOrigin bool `toml:"allow_remote_origin" env:"ALLOW_REMOTE_ORIGIN" usage:"confirms that a proxy in front of a remote https origin checks the API key of every request"`
	// Isolation is how the OpenSandbox server isolates its sandboxes, which
	// it does not report: container or kata. gVisor is not possible, since
	// OpenSandbox cannot restrict the network of its sandboxes.
	Isolation string `toml:"isolation" env:"ISOLATION" default:"container" usage:"container or kata for OpenSandbox, microvm for CubeSandbox"`
	// Users says whose code the sandboxes run. Only internal is supported:
	// people, and agents, that the operator trusts. It has no default, so
	// that whoever deploys atoll reads this.
	Users string `toml:"users" env:"USERS" usage:"whose code runs: internal, the only supported value; required to serve"`
	// ProbeImage selects an operator-controlled, digest-pinned probe template.
	ProbeImage string   `toml:"probe_image" env:"PROBE_IMAGE" default:"alpine@sha256:469c9ea410b9215eaee7976ba6c0639039b444be8e5d638f7abbada189971eb2" usage:"pinned probe image; Cube requires an envd template with Python 3"`
	Auth       Auth     `toml:"auth" env:"AUTH"`
	Network    Network  `toml:"network" env:"NETWORK"`
	Leases     Leases   `toml:"leases" env:"LEASES"`
	Capacity   Capacity `toml:"capacity" env:"CAPACITY"`
	Commands   Commands `toml:"commands" env:"COMMANDS"`
	Files      Files    `toml:"files" env:"FILES"`
	Disk       Disk     `toml:"disk" env:"DISK"`
	Preview    Preview  `toml:"preview" env:"PREVIEW"`
	// Credentials are the values of the credentials that templates name, by
	// name. CredentialsFile is a TOML file with more of them.
	Credentials     map[string]string `toml:"credentials" secret:"true" usage:"values of the credentials that templates name, by name"`
	CredentialsFile string            `toml:"credentials_file" env:"CREDENTIALS_FILE" usage:"TOML file with more credentials, name = \"value\""`
	Database        cask.PoolConfig   `toml:"database" env:"DATABASE"`
	Internal        Internal          `toml:"internal" env:"INTERNAL"`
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
	// Ward is how atoll hears of the users and machines whom Ward deletes,
	// to end their sandboxes.
	Ward Ward `toml:"ward" env:"WARD"`
}

// Ward receives Ward's events of deletions, over NATS, by webhook, or both:
// an event that comes twice is acted on once.
type Ward struct {
	Events  WardEvents  `toml:"events" env:"EVENTS"`
	Webhook WardWebhook `toml:"webhook" env:"WEBHOOK"`
	// SecretKeys are the apps' secret keys at Ward that only read, rk_, by app
	// ID, with which "atoll caller delete" asks who was deleted. The atoll that
	// serves does not use them. A full key, sk_, is refused: it could give a
	// user of the app any role.
	SecretKeys map[string]string `toml:"secret_keys" secret:"true" usage:"the apps' rk_ keys at Ward, which only read, by app ID, for atoll caller delete"`
}

// WardEvents reads user.deleted and machine.deleted from Ward's stream in
// NATS JetStream.
type WardEvents struct {
	Enabled bool `toml:"enabled" env:"ENABLED" usage:"end the sandboxes of whom Ward deletes, as its events in NATS tell"`
	// NATS is Ward's NATS. atoll connects in the background, so that it
	// starts without it.
	NATS          dovenats.Connection `toml:"nats" env:"NATS"`
	Stream        string              `toml:"stream" env:"STREAM" default:"WARD_EVENTS" usage:"Ward's stream"`
	SubjectPrefix string              `toml:"subject_prefix" env:"SUBJECT_PREFIX" default:"ward.events" usage:"Ward's nats.subject_prefix"`
	// Group names the durable consumer that atoll's replicas share.
	Group string `toml:"group" env:"GROUP" default:"atoll" usage:"name of atoll's durable consumer"`
}

// WardWebhook receives the same events as webhooks on the internal listener,
// for a deployment where atoll does not reach Ward's NATS.
type WardWebhook struct {
	Path string `toml:"path" env:"PATH" default:"/hooks/ward" usage:"where Ward posts, on the internal listener"`
	// Secrets are the whsec_ secrets of webhooks that take the events of
	// every app atoll serves.
	Secrets []string `toml:"secrets" env:"SECRETS" secret:"true" usage:"whsec_ secrets of Ward's webhooks for every app; one turns the webhook on"`
	// AppSecrets are the whsec_ secrets of each app's own webhooks, by app
	// ID.
	AppSecrets map[string][]string `toml:"app_secrets" secret:"true" usage:"whsec_ secrets of each app's own webhooks, by app ID"`
}

// configured reports whether there is a secret.
func (w WardWebhook) configured() bool { return len(w.Secrets)+len(w.AppSecrets) > 0 }

// hookPath is a path that is no pattern of http.ServeMux.
var hookPath = regexp.MustCompile(`^(/[A-Za-z0-9._~-]+)+$`)

// readsOnly checks that key looks like a secret key of app at Ward that only
// reads. [Check] asks Ward whether it is one.
func readsOnly(app, key string) error {
	switch {
	case strings.HasPrefix(key, "sk_"):
		return veto.Fail("SECRET", "has a full key for "+app+", sk_, which can change users: make one at Ward that only reads, rk_, and revoke this one if nothing else uses it")
	case !strings.HasPrefix(key, "rk_"):
		return veto.Fail("SECRET", "has no key for "+app+" that Ward issued and that only reads, starting with rk_")
	}
	return nil
}

func (c Config) validateWard() error {
	e, h := c.Ward.Events, c.Ward.Webhook
	return veto.All(
		veto.Field("ward.secret_keys", c.Ward.SecretKeys, func(m map[string]string) error {
			for _, app := range slices.Sorted(maps.Keys(m)) {
				if err := readsOnly(app, m[app]); err != nil {
					return err
				}
			}
			return nil
		}),
		veto.When(e.Enabled, veto.All(
			veto.Field("ward.events.nats.url", e.NATS.URL, veto.Required, dovenats.CheckURL),
			veto.Field("ward.events.stream", e.Stream, veto.Required),
			veto.Field("ward.events.subject_prefix", e.SubjectPrefix, func(s string) error {
				if s == "" || strings.ContainsAny(s, " *>") {
					return veto.Fail("SUBJECT", "must be a NATS subject without wildcards")
				}
				return nil
			}),
			veto.Field("ward.events.group", e.Group, func(s string) error {
				if s == "" || strings.ContainsAny(s, " .*>") {
					return veto.Fail("GROUP", "must be a name without spaces, dots and wildcards")
				}
				return nil
			}),
		)),
		veto.When(h.configured(), veto.All(
			veto.Field("ward.webhook.path", h.Path, func(s string) error {
				if !hookPath.MatchString(s) || slices.Contains([]string{"/livez", "/readyz", "/metrics"}, s) {
					return veto.Fail("PATH", "must be a path of its own on the internal listener, such as /hooks/ward")
				}
				return nil
			}),
			veto.Field("internal.disabled", c.Internal.Disabled, func(off bool) error {
				if off {
					return veto.Fail("WEBHOOK", "leaves ward.webhook without its listener")
				}
				return nil
			}),
			veto.Field("ward.webhook.secrets", h.Secrets, whsec),
			veto.Field("ward.webhook.app_secrets", h.AppSecrets, func(m map[string][]string) error {
				for app, list := range m {
					if len(c.Auth.Apps) > 0 && !slices.Contains(c.Auth.Apps, app) {
						return veto.Fail("APP", "names "+app+", which is not in auth.apps")
					}
					if len(list) == 0 {
						return veto.Fail("SECRET", "has no secret for "+app)
					}
					if err := whsec(list); err != nil {
						return err
					}
				}
				return nil
			}),
		)),
	)
}

// whsec checks webhook secrets, without naming them.
func whsec(list []string) error {
	for _, s := range list {
		if _, err := hail.ParseSecret(s); err != nil {
			return veto.Fail("SECRET", "must be whsec_ and base64 of at least 16 bytes")
		}
	}
	return nil
}

// Docker configures the local Docker Engine backends.
type Docker struct {
	// Socket is the Docker Engine's. Whoever may use it is root.
	Socket string `toml:"socket" env:"SOCKET" default:"/var/run/docker.sock" usage:"local Docker Engine socket for docker or docker-native"`
	// AgentImage and SidecarImage are execd and egress of OpenSandbox, which
	// run in and beside each sandbox. Name others by their digests.
	AgentImage   string `toml:"agent_image" env:"AGENT_IMAGE" usage:"OpenSandbox's execd by its digest; default that of release-1.3.0"`
	SidecarImage string `toml:"sidecar_image" env:"SIDECAR_IMAGE" usage:"OpenSandbox's egress by its digest; default that of release-1.3.0"`
	Pids         int    `toml:"pids" env:"PIDS" default:"1024" usage:"processes of one sandbox"`
}

// Auth says whose access tokens atoll takes. It checks them with Ward's
// public keys, without asking Ward each time.
type Auth struct {
	Issuer  string          `toml:"issuer" env:"ISSUER" usage:"Ward's public URL, the iss of access tokens; required to serve"`
	Apps    []string        `toml:"apps" env:"APPS" usage:"IDs of the Ward apps whose users and machines may call; required to serve"`
	JWKSURL string          `toml:"jwks_url" env:"JWKS_URL" usage:"where Ward's keys are fetched; default <issuer>/.well-known/jwks.json"`
	JWKS    seal.JWKSConfig `toml:"jwks" env:"JWKS"`
	Leeway  time.Duration   `toml:"leeway" env:"LEEWAY" default:"30s" usage:"allowed clock skew"`
}

// Network adds to what no sandbox reaches.
type Network struct {
	// Hosts are the addresses of the machine that runs the sandboxes, its
	// public ones above all: atoll cannot find them out. Internal networks
	// are always denied.
	Hosts []string `toml:"hosts" env:"HOSTS" usage:"addresses or prefixes of the sandboxes' machine, denied to every sandbox; required to serve and to verify"`
	// NoPublicAddress confirms that no address of the public Internet leads
	// to the machine, not through a router or a cloud's translation either.
	// Without it, Hosts must name a public one.
	NoPublicAddress bool `toml:"no_public_address" env:"NO_PUBLIC_ADDRESS" usage:"confirms that no public address leads to the sandboxes' machine; else hosts must name one"`
}

// Leases bounds the active leases of each tenant, an organization or a
// person without one, unless atoll quota set says otherwise.
type Leases struct {
	Limit     int `toml:"limit" env:"LIMIT" default:"5" usage:"active leases per tenant"`
	CPU       int `toml:"cpu" env:"CPU" default:"8" usage:"CPUs of a tenant's active leases"`
	MemoryMiB int `toml:"memory_mib" env:"MEMORY_MIB" default:"16384" usage:"memory of a tenant's active leases in MiB"`
	// Reconcile is how often leases are reconciled with the provider, and
	// Parallel how many at once.
	Reconcile time.Duration `toml:"reconcile" env:"RECONCILE" default:"2s" usage:"how often leases are reconciled with the provider"`
	Parallel  int           `toml:"parallel" env:"PARALLEL" default:"8" usage:"leases reconciled at once"`
	// WarmFor is how long after its last use a template with warm keeps
	// sandboxes in advance.
	WarmFor time.Duration `toml:"warm_for" env:"WARM_FOR" default:"30m" usage:"how long after a lease its template keeps sandboxes in advance, if it has warm"`
}

// Capacity bounds the active leases of all tenants together. Set it to what
// the machine has.
type Capacity struct {
	Leases    int `toml:"leases" env:"LEASES" default:"20" usage:"active leases in all"`
	CPU       int `toml:"cpu" env:"CPU" default:"16" usage:"CPUs of all active leases"`
	MemoryMiB int `toml:"memory_mib" env:"MEMORY_MIB" default:"32768" usage:"memory of all active leases in MiB"`
}

// Commands bounds the commands of a sandbox.
type Commands struct {
	Limit     int           `toml:"limit" env:"LIMIT" default:"4" usage:"commands that run at once in a sandbox"`
	OutputMiB int           `toml:"output_mib" env:"OUTPUT_MIB" default:"64" usage:"output of a command in MiB; one found over it is canceled"`
	Watch     time.Duration `toml:"watch" env:"WATCH" default:"5s" usage:"how often running commands are looked at"`
}

// Files bounds the files moved in and out.
type Files struct {
	MaxMiB int `toml:"max_mib" env:"MAX_MIB" default:"512" usage:"largest file up or down in MiB"`
}

// Disk keeps sandboxes from filling the machine's disk.
type Disk struct {
	// SeparatePartition confirms that Docker keeps its data, those of the
	// sandboxes and their logs, on a partition of its own. OpenSandbox
	// limits no volume, so atoll verify finds that a sandbox can fill the
	// disk, and atoll admits none without this.
	SeparatePartition bool          `toml:"separate_partition" env:"SEPARATE_PARTITION" usage:"confirms that Docker's data has a partition of its own; needed unless atoll verify finds that all disk use is limited"`
	Interval          time.Duration `toml:"interval" env:"INTERVAL" default:"5m" usage:"how often a test sandbox reads the free disk space"`
	MinFreeMiB        int           `toml:"min_free_mib" env:"MIN_FREE_MIB" default:"10240" usage:"free disk space in MiB under which no lease is admitted"`
}

// Preview serves links to programs in the sandboxes, for browsers, of the
// templates that allow it.
type Preview struct {
	// URL is where browsers reach the previews, each at a name of its own.
	// The names must lead to a proxy that serves TLS for them and passes the
	// Host header on to Addr. Use a domain with nothing else on it: the pages
	// are the sandboxes'.
	URL  string `toml:"url" env:"URL" usage:"where browsers reach previews of sandboxes, such as https://*.preview.example.com; empty serves none"`
	Addr string `toml:"addr" env:"ADDR" default:"127.0.0.1:9150" usage:"address of the previews, without TLS; one that is not loopback needs behind_tls_proxy"`
	// Socket is an optional private Unix socket for a separately deployed
	// preview edge. The lease controller remains the only process that can
	// authorize and proxy a visit. The edge must preserve the original Host.
	Socket string `toml:"socket" env:"SOCKET" usage:"private Unix socket for a preview edge; empty disables the separate edge"`
}

// Internal serves /livez, /readyz and /metrics, and Ward's webhook, which
// clients must not reach.
type Internal struct {
	Addr     string `toml:"addr" env:"ADDR" default:"127.0.0.1:9149" usage:"address of /livez, /readyz and /metrics"`
	Disabled bool   `toml:"disabled" env:"DISABLED" usage:"serve no internal listener"`
}

// Validate checks the provider settings, the bounds, the denied hosts and
// Ward's origin, without reporting secret values.
func (c Config) Validate() error {
	return veto.All(
		veto.Field("provider", c.Provider, veto.OneOf("docker", "docker-native", "opensandbox", "cubesandbox")),
		veto.When(c.Provider == "opensandbox", veto.Field("origin", c.Origin, veto.Required, func(s string) error {
			if s != "" && !c.localOrigin() && !c.AllowRemoteOrigin {
				return veto.Fail("REMOTE_ORIGIN", "must be on loopback: OpenSandbox lets whoever reaches it into the sandboxes without a key; allow_remote_origin confirms a proxy that checks it")
			}
			if u, err := url.Parse(s); s != "" && !c.localOrigin() && (err != nil || u.Scheme != "https") {
				return veto.Fail("PLAINTEXT", "must be https if it is not on loopback: the API key, commands and files would cross the network in the clear")
			}
			return nil
		})),
		veto.Field("addr", c.Addr, func(s string) error {
			host, _, err := net.SplitHostPort(s)
			if err == nil && !loopback(host) && !c.Identity.Enabled && !c.BehindTLSProxy {
				return veto.Fail("PLAINTEXT", "would take access tokens in the clear: use loopback, identity.enabled, or behind_tls_proxy to confirm that only a TLS proxy reaches it")
			}
			return nil
		}),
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
		veto.When(c.Provider != "cubesandbox", veto.Field("isolation", c.Isolation, veto.OneOf("container", "kata"))),
		c.validateCube(),
		veto.When(c.localDocker(), veto.Field("isolation", c.Isolation, func(s string) error {
			if s != "container" {
				return veto.Fail("ISOLATION", "must be container for a local Docker provider")
			}
			return nil
		})),
		veto.When(c.localDocker(), veto.Field("docker.pids", c.Docker.Pids, veto.Min(16))),
		veto.When(c.Provider == "docker-native", veto.Field("provider", c.Provider, func(string) error {
			if !filepath.IsAbs(c.Docker.Socket) {
				return veto.Fail("SOCKET", "docker.socket must be an absolute Unix socket path")
			}
			if c.Preview.URL != "" {
				return veto.Fail("PREVIEW", "docker-native does not publish ports; omit preview.url")
			}
			if c.Docker.AgentImage != "" || c.Docker.SidecarImage != "" {
				return veto.Fail("IMAGE", "docker-native does not use agent_image or sidecar_image")
			}
			return nil
		})),
		veto.When(c.Provider == "docker", veto.Field("docker", c.Docker, func(d Docker) error {
			for _, image := range []string{d.AgentImage, d.SidecarImage} {
				if image != "" && !strings.Contains(image, "@sha256:") {
					return veto.Fail("IMAGE", "takes images by their digests, name@sha256:…: they contain the sandboxes")
				}
			}
			return nil
		})),
		veto.When(c.Users != "", veto.Field("users", c.Users, func(s string) error {
			if s != "internal" {
				return veto.Fail("USERS", "must be internal: atoll does not support running code of external users")
			}
			return nil
		})),
		veto.Field("network.hosts", c.Network.Hosts, func([]string) error {
			hosts, err := c.hosts()
			if err != nil || len(hosts) == 0 {
				return err
			}
			if err := atoll.CheckHosts(hosts, c.Network.NoPublicAddress); err != nil {
				return veto.Fail("HOSTS", strings.TrimPrefix(err.Error(), isle.ErrInvalid.Error()+": "))
			}
			return nil
		}),
		veto.Field("leases.limit", c.Leases.Limit, veto.Min(1)),
		veto.Field("leases.cpu", c.Leases.CPU, veto.Min(1)),
		veto.Field("leases.memory_mib", c.Leases.MemoryMiB, veto.Min(128)),
		veto.Field("leases.reconcile", c.Leases.Reconcile, veto.Min(100*time.Millisecond)),
		veto.Field("leases.warm_for", c.Leases.WarmFor, veto.Min(time.Second)),
		veto.Field("leases.parallel", c.Leases.Parallel, veto.Between(1, 256)),
		veto.Field("capacity.leases", c.Capacity.Leases, veto.Min(1)),
		veto.Field("capacity.cpu", c.Capacity.CPU, veto.Min(1)),
		veto.Field("capacity.memory_mib", c.Capacity.MemoryMiB, veto.Min(128)),
		veto.Field("commands.limit", c.Commands.Limit, veto.Min(1)),
		veto.Field("commands.output_mib", c.Commands.OutputMiB, veto.Min(1)),
		veto.Field("commands.watch", c.Commands.Watch, veto.Min(100*time.Millisecond)),
		veto.Field("files.max_mib", c.Files.MaxMiB, veto.Min(1)),
		veto.When(c.Preview.URL != "", veto.Field("preview.url", c.Preview.URL, func(s string) error {
			if err := atoll.CheckPreviewURL(s); err != nil {
				return veto.Fail("PREVIEW_URL", strings.TrimPrefix(err.Error(), isle.ErrInvalid.Error()+": "))
			}
			if !c.localOrigin() {
				return veto.Fail("REMOTE_ORIGIN", "needs an origin on loopback: atoll reaches the sandboxes' ports on this machine only")
			}
			return nil
		})),
		veto.When(c.Preview.URL != "" && c.Preview.Socket == "", veto.Field("preview.addr", c.Preview.Addr, func(s string) error {
			host, _, err := net.SplitHostPort(s)
			if err != nil {
				return veto.Fail("ADDRESS", "must be host:port")
			}
			if !loopback(host) && !c.BehindTLSProxy {
				return veto.Fail("PLAINTEXT", "would take the secrets of links in the clear: use loopback, or behind_tls_proxy to confirm that only a TLS proxy reaches it")
			}
			return nil
		})),
		veto.When(c.Preview.Socket != "", veto.Field("preview.socket", c.Preview.Socket, func(s string) error {
			if !filepath.IsAbs(s) {
				return veto.Fail("SOCKET", "must be an absolute Unix socket path")
			}
			if c.Preview.URL == "" {
				return veto.Fail("PREVIEW", "needs preview.url")
			}
			return nil
		})),
		veto.When(c.Provider != "docker" && (len(c.Credentials) > 0 || c.CredentialsFile != ""), veto.Field("credentials", c.Provider, func(string) error {
			return veto.Fail("CREDENTIALS", "need the provider docker")
		})),
		veto.Field("disk.interval", c.Disk.Interval, veto.Min(5*time.Second)),
		veto.Field("disk.min_free_mib", c.Disk.MinFreeMiB, veto.Min(1)),
		c.validateWard(),
	)
}

// loopback reports whether only this machine reaches a listener on host.
func loopback(host string) bool {
	a, err := netip.ParseAddr(host)
	return host == "localhost" || err == nil && a.Unmap().IsLoopback()
}

func (c Config) localDocker() bool { return c.Provider == "docker" || c.Provider == "docker-native" }

// localOrigin reports whether the sandboxes run on this machine.
func (c Config) localOrigin() bool {
	if c.Provider == "cubesandbox" {
		return false
	} // A loopback controller may schedule a microVM on a different worker.
	if c.localDocker() {
		return true
	}
	u, err := url.Parse(c.Origin)
	return err == nil && loopback(u.Hostname())
}

// provider returns the configured sandbox provider.
func (c Config) provider() (atoll.Provider, error) {
	if c.Provider == "cubesandbox" {
		return cubesandbox.New(c.cubeConfig())
	}
	if c.Provider == "docker-native" {
		// Independent installations can share a daemon. Scope discovery and reaping to this backend.
		owner := fmt.Sprintf("atoll-%x", sha256.Sum256([]byte(c.BackendID)))
		return dockernative.New(dockernative.Config{Socket: c.Docker.Socket, Owner: owner, Pids: c.Docker.Pids, OutputBytes: int64(c.Commands.OutputMiB) << 20})
	}
	if c.Provider == "docker" {
		return docker.New(docker.Config{Socket: c.Docker.Socket, Owner: "atoll", AgentImage: c.Docker.AgentImage, SidecarImage: c.Docker.SidecarImage, Pids: c.Docker.Pids})
	}
	return opensandbox.New(c.Origin, c.ProviderKey, "atoll", opensandbox.WithIsolation(c.Isolation))
}

// hosts returns network.hosts, an address being a prefix of one.
func (c Config) hosts() ([]netip.Prefix, error) {
	out := make([]netip.Prefix, len(c.Network.Hosts))
	for i, h := range c.Network.Hosts {
		p, err := netip.ParsePrefix(h)
		if a, e := netip.ParseAddr(h); e == nil {
			p, err = a.Prefix(a.BitLen())
		}
		if err != nil || p.Addr().Zone() != "" {
			return nil, veto.Fail("HOSTS", "takes addresses and prefixes, not "+h)
		}
		out[i] = p.Masked()
	}
	return out, nil
}

// credentials returns those of the configuration and of its file.
func (c Config) credentials() (map[string]string, error) {
	out := maps.Clone(c.Credentials)
	if c.CredentialsFile == "" {
		return out, nil
	}
	b, err := os.ReadFile(c.CredentialsFile)
	if err != nil {
		return nil, fmt.Errorf("credentials_file: %w", err)
	}
	more := map[string]string{}
	if err := toml.Unmarshal(b, &more); err != nil {
		// The cause may quote a line of the file.
		return nil, errors.New("credentials_file is not TOML of name = \"value\" lines")
	}
	if out == nil {
		out = map[string]string{}
	}
	for name, value := range more {
		if _, ok := out[name]; ok {
			return nil, errors.New("credentials_file has " + name + ", which credentials has too")
		}
		out[name] = value
	}
	return out, nil
}

// controller returns what of atoll.Config the configuration says.
func (c Config) controller() (atoll.Config, error) {
	p, err := c.provider()
	if err != nil {
		return atoll.Config{}, err
	}
	hosts, err := c.hosts()
	if err != nil {
		return atoll.Config{}, err
	}
	credentials, err := c.credentials()
	var readStorage func(context.Context) (int64, int64, error)
	if c.Provider == "cubesandbox" {
		readStorage = cubeStorage(c.Cube.StoragePaths)
	}
	return atoll.Config{
		ReadStorage: readStorage,
		Credentials: credentials,
		BackendID:   c.BackendID, Provider: p, Hosts: hosts, NoPublicAddress: c.Network.NoPublicAddress, Local: c.localOrigin(), ProbeImage: c.ProbeImage, PreviewURL: c.Preview.URL, PreviewMode: previewMode(c.Preview), Parallel: c.Leases.Parallel, WarmFor: c.Leases.WarmFor,
		Limits: atoll.Limits{
			Leases: c.Leases.Limit, CPU: c.Leases.CPU, MemoryMiB: c.Leases.MemoryMiB,
			TotalLeases: c.Capacity.Leases, TotalCPU: c.Capacity.CPU, TotalMemoryMiB: c.Capacity.MemoryMiB,
			Commands: c.Commands.Limit, FileBytes: int64(c.Files.MaxMiB) << 20, OutputBytes: int64(c.Commands.OutputMiB) << 20,
		},
		Disk: atoll.Disk{Interval: c.Disk.Interval, MinFreeMiB: int64(c.Disk.MinFreeMiB), Separate: c.Disk.SeparatePartition},
	}, err
}

func previewMode(p Preview) string {
	if p.URL == "" {
		return "disabled"
	}
	if p.Socket != "" {
		return "standalone"
	}
	return "integrated"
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
