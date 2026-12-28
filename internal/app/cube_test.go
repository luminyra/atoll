package app

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCubeConfigFile(t *testing.T) {
	b, err := os.ReadFile("../../deploy/cubesandbox.toml")
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "atoll.toml")
	b = bytes.ReplaceAll(b, []byte("REPLACE_WITH_WORKER_ADDRESS"), []byte("11.0.0.7"))
	if err = os.WriteFile(file, b, 0600); err != nil {
		t.Fatal(err)
	}
	vars := map[string]string{"ATOLL_CONFIG": file, "ATOLL_PROVIDER_KEY": "secret-test-cube-key", "ATOLL_DATABASE_URL": "postgres://localhost/demo"}
	cfg, err := Load(nil, env(vars), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	c, err := cfg.controller()
	if err != nil {
		t.Fatal(err)
	}
	caps, err := c.Provider.Capabilities(t.Context())
	if err != nil || caps.Network != "none" || caps.Isolation != "microvm" || !caps.Background || !caps.Files || caps.Ports || caps.Credentials || c.Local || c.ReadStorage == nil {
		t.Fatalf("capabilities %+v error %v", caps, err)
	}
	var log bytes.Buffer
	slog.New(slog.NewJSONHandler(&log, nil)).Info("config", slog.Any("config", Program(env(vars), io.Discard).Redact(cfg)))
	if strings.Contains(log.String(), vars["ATOLL_PROVIDER_KEY"]) {
		t.Fatal("Cube key included in logs")
	}
	for name, set := range map[string]map[string]string{"cleartext control": {"ATOLL_ORIGIN": "http://cube.example"}, "cleartext proxy": {"ATOLL_CUBE_PROXY_ORIGIN": "http://proxy.example"}, "unmapped probe": {"ATOLL_PROBE_IMAGE": "probe:latest"}, "wrong isolation": {"ATOLL_ISOLATION": "container"}, "relative state": {"ATOLL_CUBE_STATE_DIR": "state"}, "wrong storage": {"ATOLL_CUBE_STORAGE_PATHS": "/"}, "preview": {"ATOLL_PREVIEW_URL": "http://*.localhost:9150"}, "empty key": {"ATOLL_PROVIDER_KEY": ""}} {
		t.Run(name, func(t *testing.T) {
			v := maps.Clone(vars)
			maps.Copy(v, set)
			if _, err := Load(nil, env(v), io.Discard); err == nil {
				t.Fatal("invalid Cube settings accepted")
			}
		})
	}
}
func TestCubeStorageFailsClosed(t *testing.T) {
	dir := t.TempDir()
	for _, paths := range [][]string{nil, {dir}, {filepath.Join(dir, "unmounted")}, {"/"}} {
		if _, _, err := cubeStorage(paths)(t.Context()); err == nil {
			t.Fatalf("accepted %v without a dedicated volume", paths)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := cubeStorage([]string{dir})(ctx); err != context.Canceled {
		t.Fatal(err)
	}
}
