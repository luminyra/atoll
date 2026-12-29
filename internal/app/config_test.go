package app

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/luminyra/atoll"
)

// whsecTest is a webhook secret of zeros.
var whsecTest = "whsec_" + base64.StdEncoding.EncodeToString(make([]byte, 24))

func env(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

func TestLoadKeepsTheEnvironmentNamesAndDefaults(t *testing.T) {
	lookup := env(map[string]string{
		"ATOLL_DATABASE_URL":  "postgres://atoll:hunter2@db/atoll",
		"ATOLL_WARD_ORIGIN":   "https://ward.example",
		"ATOLL_PROVIDER":      "opensandbox",
		"ATOLL_ORIGIN":        "http://127.0.0.1:8080",
		"ATOLL_PROVIDER_KEY":  "sandbox-token",
		"ATOLL_BACKEND_ID":    "eu",
		"ATOLL_USERS":         "internal",
		"ATOLL_NETWORK_HOSTS": "11.0.0.7,2a01:db8::/64",
	})
	cfg, err := Load(nil, lookup, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	c, err := cfg.controller()
	if err != nil {
		t.Fatal(err)
	}
	want := atoll.Limits{Leases: 5, CPU: 8, MemoryMiB: 16384, TotalLeases: 20, TotalCPU: 16, TotalMemoryMiB: 32768, Commands: 4, FileBytes: 512 << 20, OutputBytes: 64 << 20}
	if cfg.Addr != "127.0.0.1:9148" || cfg.Leases.Reconcile != 2*time.Second || cfg.Isolation != "container" || c.Limits != want ||
		!c.Local || c.NoPublicAddress || c.Disk != (atoll.Disk{Interval: 5 * time.Minute, MinFreeMiB: 10240}) || fmt.Sprint(c.Hosts) != "[11.0.0.7/32 2a01:db8::/64]" {
		t.Fatalf("unexpected defaults %+v", cfg)
	}
	if _, err := cfg.provider(); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	slog.New(slog.NewJSONHandler(&log, nil)).Info("config", slog.Any("config", Program(lookup, io.Discard).Redact(cfg)))
	for _, secret := range []string{"sandbox-token", "hunter2"} {
		if strings.Contains(log.String(), secret) {
			t.Fatalf("secret logged: %s", log.String())
		}
	}
}

func TestNativeDockerFromTOML(t *testing.T) {
	path := filepath.Join(t.TempDir(), "atoll.toml")
	if err := os.WriteFile(path, []byte(`provider = "docker-native"
backend_id = "sandbox-east"
[docker]
socket = "/tmp/atoll-test.sock"
pids = 48
[database]
url = "postgres://db/atoll"
`), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load([]string{"-config", path}, env(nil), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	p, err := cfg.provider()
	if err != nil {
		t.Fatal(err)
	}
	c, err := p.Capabilities(t.Context())
	if err != nil || c.Network != "none" || !c.Background || !c.Files || c.Credentials || c.Ports || !cfg.localOrigin() {
		t.Fatalf("capabilities %+v, %v", c, err)
	}
	id := p.(interface{ BackendID() string }).BackendID()
	cfg.BackendID = "sandbox-west"
	other, err := cfg.provider()
	if err != nil || other.(interface{ BackendID() string }).BackendID() == id || !strings.Contains(id, "/tmp/atoll-test.sock") {
		t.Fatalf("installation identity %q, %v", id, err)
	}
}

func TestCredentials(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		t.Helper()
		name = filepath.Join(dir, name)
		if err := os.WriteFile(name, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return name
	}
	config := write("atoll.toml", "[credentials]\none = \"hunter1\"\n")
	vars := map[string]string{
		"ATOLL_DATABASE_URL": "postgres://db/atoll", "ATOLL_PROVIDER": "docker", "ATOLL_BACKEND_ID": "eu", "ATOLL_NETWORK_HOSTS": "11.0.0.7",
		"ATOLL_CONFIG": config, "ATOLL_CREDENTIALS_FILE": write("more.toml", "two = \"hunter2\"\n"),
	}
	cfg, err := Load(nil, env(vars), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	c, err := cfg.controller()
	if err != nil || c.Credentials["one"] != "hunter1" || c.Credentials["two"] != "hunter2" {
		t.Error(len(c.Credentials), err)
	}
	var log bytes.Buffer
	slog.New(slog.NewJSONHandler(&log, nil)).Info("config", slog.Any("config", Program(env(vars), io.Discard).Redact(cfg)))
	if strings.Contains(log.String(), "hunter") {
		t.Errorf("secret logged: %s", log.String())
	}
	for name, content := range map[string]string{"both": "one = \"hunter3\"\n", "no TOML": "hunter3\n"} {
		cfg.CredentialsFile = write("bad.toml", content)
		if _, err := cfg.controller(); err == nil || strings.Contains(err.Error(), "hunter3") {
			t.Errorf("%s: %v", name, err)
		}
	}
	vars["ATOLL_PROVIDER"], vars["ATOLL_ORIGIN"] = "opensandbox", "http://127.0.0.1:8080"
	if _, err := Load(nil, env(vars), io.Discard); err == nil || !strings.Contains(err.Error(), "need the provider docker") {
		t.Errorf("a provider without them: %v", err)
	}
}

func TestLoadRejectsInvalidSettings(t *testing.T) {
	_, err := Load(nil, env(map[string]string{
		"ATOLL_DATABASE_URL":  "postgres://db/atoll",
		"ATOLL_PROVIDER":      "opensandbox",
		"ATOLL_BACKEND_ID":    "eu",
		"ATOLL_LEASES_LIMIT":  "0",
		"ATOLL_USERS":         "external",
		"ATOLL_ISOLATION":     "gvisor",
		"ATOLL_NETWORK_HOSTS": "sandbox.example",
	}), io.Discard)
	for _, field := range []string{"origin", "leases.limit", "users", "isolation", "network.hosts"} {
		if err == nil || !strings.Contains(err.Error(), field) {
			t.Fatalf("error %v does not name %s", err, field)
		}
	}
}

func TestSocketPreviewDoesNotRequireATCPAddress(t *testing.T) {
	vars := map[string]string{
		"ATOLL_DATABASE_URL":   "postgres://db/atoll",
		"ATOLL_PROVIDER":       "opensandbox",
		"ATOLL_ORIGIN":         "http://127.0.0.1:8080",
		"ATOLL_PROVIDER_KEY":   "sandbox-token",
		"ATOLL_BACKEND_ID":     "eu",
		"ATOLL_NETWORK_HOSTS":  "11.0.0.7",
		"ATOLL_PREVIEW_URL":    "https://*.preview.example",
		"ATOLL_PREVIEW_ADDR":   "not-an-address",
		"ATOLL_PREVIEW_SOCKET": filepath.Join(t.TempDir(), "preview.sock"),
	}
	cfg, err := Load(nil, env(vars), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Preview.Socket == "" || cfg.Preview.URL == "" {
		t.Fatalf("preview config = %+v", cfg.Preview)
	}
	controller, err := cfg.controller()
	if err != nil {
		t.Fatal(err)
	}
	if controller.PreviewMode != "standalone" {
		t.Fatalf("preview mode = %q, want standalone", controller.PreviewMode)
	}
}

func TestSocketPreviewRequiresURL(t *testing.T) {
	vars := map[string]string{
		"ATOLL_DATABASE_URL":   "postgres://db/atoll",
		"ATOLL_PROVIDER":       "opensandbox",
		"ATOLL_ORIGIN":         "http://127.0.0.1:8080",
		"ATOLL_PROVIDER_KEY":   "sandbox-token",
		"ATOLL_BACKEND_ID":     "eu",
		"ATOLL_NETWORK_HOSTS":  "11.0.0.7",
		"ATOLL_PREVIEW_SOCKET": filepath.Join(t.TempDir(), "preview.sock"),
	}
	if _, err := Load(nil, env(vars), io.Discard); err == nil || !strings.Contains(err.Error(), "needs preview.url") {
		t.Fatalf("error = %v", err)
	}
}

func TestLoadRejectsTheRemovedFlyProvider(t *testing.T) {
	_, err := Load(nil, env(map[string]string{
		"ATOLL_DATABASE_URL": "postgres://db/atoll",
		"ATOLL_PROVIDER":     "fly",
		"ATOLL_BACKEND_ID":   "eu",
	}), io.Discard)
	if err == nil || !strings.Contains(err.Error(), "provider") {
		t.Fatalf("provider fly: %v", err)
	}
}

func TestRunRequiresTheServingSettings(t *testing.T) {
	err := Run(t.Context(), nil, Options{Log: io.Discard, Lookup: env(map[string]string{
		"ATOLL_DATABASE_URL": "postgres://db/atoll",
		"ATOLL_PROVIDER":     "opensandbox",
		"ATOLL_ORIGIN":       "http://127.0.0.1:1",
		"ATOLL_BACKEND_ID":   "eu",
	})})
	for _, field := range []string{"ward_origin", "auth.issuer", "auth.apps", "network.hosts", "users"} {
		if err == nil || !strings.Contains(err.Error(), field) {
			t.Fatalf("error %v does not name %s", err, field)
		}
	}
}

func TestLoadReachesWardByName(t *testing.T) {
	vars := map[string]string{
		"ATOLL_DATABASE_URL": "postgres://db/atoll",
		"ATOLL_WARD_ORIGIN":  "disc:///ward-http",
		"ATOLL_PROVIDER":     "opensandbox",
		"ATOLL_ORIGIN":       "http://127.0.0.1:8080",
		"ATOLL_BACKEND_ID":   "eu",
	}
	if _, err := Load(nil, env(vars), io.Discard); err == nil || !strings.Contains(err.Error(), "discovery.enabled") {
		t.Fatalf("disc:/// without discovery: %v", err)
	}
	vars["ATOLL_DISCOVERY_ENABLED"] = "true"
	vars["ATOLL_DISCOVERY_ADDRESS"] = "atoll:9148"
	if cfg, err := Load(nil, env(vars), io.Discard); err != nil || !cfg.Discovery.Enabled {
		t.Fatal(err)
	}
	vars["ATOLL_IDENTITY_ENABLED"] = "true"
	if _, err := Load(nil, env(vars), io.Discard); err == nil || !strings.Contains(err.Error(), "identity.cert_file") {
		t.Fatalf("identity without files: %v", err)
	}
}

// TestLoadRejectsUnsafeSettings: what would leave the machine, the sandboxes
// or tokens open needs a setting that says so.
func TestLoadRejectsUnsafeSettings(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  map[string]string
		want string // in the error, or none
	}{
		{"loopback", nil, ""},
		{"IPv6 loopback", map[string]string{"ADDR": "[::1]:9148"}, ""},
		{"localhost", map[string]string{"ADDR": "localhost:9148", "ORIGIN": "http://localhost:8080"}, ""},
		{"an address of examples", map[string]string{"NETWORK_HOSTS": "203.0.113.10"}, "address of examples"},
		{"one among others", map[string]string{"NETWORK_HOSTS": "11.0.0.7,2001:db8::10"}, "address of examples"},
		{"private addresses alone", map[string]string{"NETWORK_HOSTS": "192.168.1.5,fd00::1"}, "network.no_public_address"},
		{"private addresses, confirmed", map[string]string{"NETWORK_HOSTS": "192.168.1.5", "NETWORK_NO_PUBLIC_ADDRESS": "true"}, ""},
		{"a remote origin", map[string]string{"ORIGIN": "https://sandbox.example"}, "allow_remote_origin"},
		{"a private origin", map[string]string{"ORIGIN": "https://10.0.0.5:8080"}, "allow_remote_origin"},
		{"a remote origin, confirmed", map[string]string{"ORIGIN": "https://sandbox.example", "ALLOW_REMOTE_ORIGIN": "true"}, ""},
		{"a remote origin in the clear", map[string]string{"ORIGIN": "http://10.0.0.5", "ALLOW_REMOTE_ORIGIN": "true"}, "must be https"},
		{"one that looks local", map[string]string{"ORIGIN": "http://127.0.0.1.example.com:8080", "ALLOW_REMOTE_ORIGIN": "true"}, "must be https"},
		{"without a server", map[string]string{"PROVIDER": "docker", "ORIGIN": "", "PROVIDER_KEY": ""}, ""},
		{"offline Docker", map[string]string{"PROVIDER": "docker-native", "ORIGIN": "", "PROVIDER_KEY": ""}, ""},
		{"offline Docker previews", map[string]string{"PROVIDER": "docker-native", "PREVIEW_URL": "https://*.preview.example"}, "does not publish ports"},
		{"offline Docker socket", map[string]string{"PROVIDER": "docker-native", "DOCKER_SOCKET": "tcp://localhost:2375"}, "absolute Unix socket"},
		{"offline Docker agent", map[string]string{"PROVIDER": "docker-native", "DOCKER_AGENT_IMAGE": "agent"}, "does not use"},
		{"offline Docker sidecar", map[string]string{"PROVIDER": "docker-native", "DOCKER_SIDECAR_IMAGE": "sidecar"}, "does not use"},
		{"offline Docker credentials", map[string]string{"PROVIDER": "docker-native", "CREDENTIALS_FILE": "/unused"}, "need the provider docker"},
		{"offline Docker isolation", map[string]string{"PROVIDER": "docker-native", "ISOLATION": "kata"}, "must be container"},
		{"offline Docker processes", map[string]string{"PROVIDER": "docker-native", "DOCKER_PIDS": "0"}, "docker.pids"},
		{"previews without a server", map[string]string{"PROVIDER": "docker", "ORIGIN": "", "PREVIEW_URL": "https://*.preview.example"}, ""},
		{"virtual machines without a server", map[string]string{"PROVIDER": "docker", "ISOLATION": "kata"}, "must be container"},
		{"a sidecar by its tag", map[string]string{"PROVIDER": "docker", "DOCKER_SIDECAR_IMAGE": "opensandbox/egress:latest"}, "by their digests"},
		{"no limit on processes", map[string]string{"PROVIDER": "docker", "DOCKER_PIDS": "0"}, "docker.pids"},
		{"every address", map[string]string{"ADDR": ":9148"}, "behind_tls_proxy"},
		{"every IPv4 address", map[string]string{"ADDR": "0.0.0.0:9148"}, "behind_tls_proxy"},
		{"a private address", map[string]string{"ADDR": "10.0.0.5:9148"}, "behind_tls_proxy"},
		{"a name", map[string]string{"ADDR": "atoll.internal:9148"}, "behind_tls_proxy"},
		{"every address behind a proxy", map[string]string{"ADDR": ":9148", "BEHIND_TLS_PROXY": "true"}, ""},
		{"previews", map[string]string{"PREVIEW_URL": "https://*.preview.example"}, ""},
		{"previews on this machine", map[string]string{"PREVIEW_URL": "http://*.localhost:9150"}, ""},
		{"previews in the clear", map[string]string{"PREVIEW_URL": "http://*.preview.example"}, "must be https"},
		{"previews at one name", map[string]string{"PREVIEW_URL": "https://preview.example"}, "must be like"},
		{"previews for everybody", map[string]string{"PREVIEW_URL": "https://*.preview.example", "PREVIEW_ADDR": ":9150"}, "behind_tls_proxy"},
		{"previews behind a proxy", map[string]string{"PREVIEW_URL": "https://*.preview.example", "PREVIEW_ADDR": ":9150", "BEHIND_TLS_PROXY": "true"}, ""},
		{"previews of a remote origin", map[string]string{"PREVIEW_URL": "https://*.preview.example", "ORIGIN": "https://sandbox.example", "ALLOW_REMOTE_ORIGIN": "true"}, "needs an origin on loopback"},
		{"events without NATS", map[string]string{"WARD_EVENTS_ENABLED": "true", "WARD_EVENTS_NATS_URL": ""}, "ward.events.nats.url"},
		{"events of a host", map[string]string{"WARD_EVENTS_ENABLED": "true", "WARD_EVENTS_NATS_URL": "nats"}, "ward.events.nats.url"},
		{"events", map[string]string{"WARD_EVENTS_ENABLED": "true", "WARD_EVENTS_NATS_URL": "nats://127.0.0.1"}, ""},
		{"events of a pattern", map[string]string{"WARD_EVENTS_ENABLED": "true", "WARD_EVENTS_NATS_URL": "nats://127.0.0.1", "WARD_EVENTS_SUBJECT_PREFIX": "ward.*"}, "ward.events.subject_prefix"},
		{"a group with a dot", map[string]string{"WARD_EVENTS_ENABLED": "true", "WARD_EVENTS_NATS_URL": "nats://127.0.0.1", "WARD_EVENTS_GROUP": "a.b"}, "ward.events.group"},
		{"a webhook", map[string]string{"WARD_WEBHOOK_SECRETS": whsecTest}, ""},
		{"a webhook with a weak secret", map[string]string{"WARD_WEBHOOK_SECRETS": "whsec_c2hvcnQ="}, "ward.webhook.secrets"},
		{"a webhook at /metrics", map[string]string{"WARD_WEBHOOK_SECRETS": whsecTest, "WARD_WEBHOOK_PATH": "/metrics"}, "ward.webhook.path"},
		{"a webhook without a listener", map[string]string{"WARD_WEBHOOK_SECRETS": whsecTest, "INTERNAL_DISABLED": "true"}, "internal.disabled"},
		{"every address with an identity", map[string]string{"ADDR": ":9148", "IDENTITY_ENABLED": "true", "IDENTITY_CERT_FILE": "c", "IDENTITY_KEY_FILE": "k", "IDENTITY_CA_FILE": "a"}, ""},
	} {
		vars := map[string]string{
			"ATOLL_DATABASE_URL": "postgres://db/atoll", "ATOLL_PROVIDER": "opensandbox", "ATOLL_ORIGIN": "http://127.0.0.1:8080", "ATOLL_PROVIDER_KEY": "k", "ATOLL_BACKEND_ID": "eu",
			"ATOLL_NETWORK_HOSTS": "11.0.0.7",
		}
		for k, v := range tc.set {
			vars["ATOLL_"+k] = v
		}
		cfg, err := Load(nil, env(vars), io.Discard)
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: %v", tc.name, err)
		}
		if err != nil {
			continue
		}
		if c, err := cfg.controller(); err != nil || c.Local != !cfg.AllowRemoteOrigin {
			t.Errorf("%s: local %v, %v", tc.name, c.Local, err)
		}
	}
}

// TestAppSecrets: each app may have webhooks of its own, if atoll serves it.
func TestAppSecrets(t *testing.T) {
	good := Config{Auth: Auth{Apps: []string{"a"}}}
	for _, tc := range []struct {
		apps map[string][]string
		want string
	}{
		{map[string][]string{"a": {whsecTest}}, ""},
		{map[string][]string{"b": {whsecTest}}, "names b"},
		{map[string][]string{"a": {}}, "no secret for a"},
		{map[string][]string{"a": {"hunter2"}}, "whsec_ and base64"},
	} {
		c := good
		c.Ward.Webhook = WardWebhook{Path: "/hooks/ward", AppSecrets: tc.apps}
		err := c.validateWard()
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) || err != nil && strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%v: %v", tc.apps, err)
		}
	}
}
