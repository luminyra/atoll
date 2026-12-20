package app

import (
	"bytes"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func env(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

func TestLoadKeepsTheEnvironmentNamesAndDefaults(t *testing.T) {
	lookup := env(map[string]string{
		"ATOLL_DATABASE_URL": "postgres://atoll:hunter2@db/atoll",
		"ATOLL_WARD_ORIGIN":  "https://ward.example",
		"ATOLL_PROVIDER":     "opensandbox",
		"ATOLL_ORIGIN":       "https://sandbox.example",
		"ATOLL_PROVIDER_KEY": "sandbox-token",
		"ATOLL_BACKEND_ID":   "eu",
		"ATOLL_TEMPLATE":     "python@3",
		"ATOLL_IMAGE":        "registry.example/python:3",
	})
	cfg, err := Load(nil, lookup, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	// The values the command used to hard-code.
	if cfg.Addr != "127.0.0.1:9148" || cfg.CPU != 1 || cfg.MemoryMiB != 256 || cfg.Leases.Limit != 1 ||
		cfg.Leases.TTL != 15*time.Minute || cfg.Leases.Reconcile != 2*time.Second {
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
		"ATOLL_DATABASE_URL": "postgres://db/atoll",
		"ATOLL_PROVIDER":     "opensandbox",
		"ATOLL_BACKEND_ID":   "eu",
		"ATOLL_LEASES_TTL":   "48h",
		"ATOLL_LEASES_LIMIT": "0",
	}), io.Discard)
	for _, field := range []string{"origin", "leases.ttl", "leases.limit"} {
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
	for _, field := range []string{"ward_origin", "template", "image"} {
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
