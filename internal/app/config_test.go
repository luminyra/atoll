package app

import (
	"bytes"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/luminyra/atoll"
)

func env(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

func TestLoadKeepsTheEnvironmentNamesAndDefaults(t *testing.T) {
	lookup := env(map[string]string{
		"ATOLL_DATABASE_URL":  "postgres://atoll:hunter2@db/atoll",
		"ATOLL_WARD_ORIGIN":   "https://ward.example",
		"ATOLL_PROVIDER":      "opensandbox",
		"ATOLL_ORIGIN":        "https://sandbox.example",
		"ATOLL_PROVIDER_KEY":  "sandbox-token",
		"ATOLL_BACKEND_ID":    "eu",
		"ATOLL_USERS":         "internal",
		"ATOLL_NETWORK_HOSTS": "203.0.113.7,2001:db8::/64",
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
		c.Disk != (atoll.Disk{Interval: 5 * time.Minute, MinFreeMiB: 10240}) || fmt.Sprint(c.Hosts) != "[203.0.113.7/32 2001:db8::/64]" {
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
		"ATOLL_ORIGIN":       "https://sandbox.example",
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
