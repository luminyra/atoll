package app

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"

	"path/filepath"

	"strings"

	"github.com/luminyra/atoll/internal/adapter/provider/cubesandbox"
)

// CubeConfig selects the trusted control and guest endpoints of a Cube deployment.
type CubeConfig struct {
	ProxyOrigin   string            `toml:"proxy_origin" env:"PROXY_ORIGIN" usage:"trusted CubeProxy origin for guest requests"`
	SandboxDomain string            `toml:"sandbox_domain" env:"SANDBOX_DOMAIN" usage:"sandbox domain configured on CubeProxy"`
	Revision      string            `toml:"revision" env:"REVISION" usage:"deployment revision; change after any worker or policy update"`
	StateDir      string            `toml:"state_dir" env:"STATE_DIR" usage:"persistent private directory for Cube lease state and tokens"`
	Templates     map[string]string `toml:"templates" env:"TEMPLATES" usage:"pinned image references mapped to published Cube template IDs"`
	StoragePaths  []string          `toml:"storage_paths" env:"STORAGE_PATHS" usage:"backing storage mount points for every eligible Cube worker, visible to Atoll"`
}

func (c Config) cubeConfig() cubesandbox.Config {
	return cubesandbox.Config{Origin: c.Origin, APIKey: c.ProviderKey, ProxyOrigin: c.Cube.ProxyOrigin, SandboxDomain: c.Cube.SandboxDomain, Revision: c.Cube.Revision, Owner: fmt.Sprintf("atoll-%x", sha256.Sum256([]byte(c.BackendID))), Templates: c.Cube.Templates, StateDir: c.Cube.StateDir, OutputBytes: int64(c.Commands.OutputMiB) << 20}
}
func (c Config) validateCube() error {
	if c.Provider != "cubesandbox" {
		return nil
	}
	var errs []error
	if c.Isolation != "microvm" {
		errs = append(errs, errors.New("isolation must be microvm for cubesandbox"))
	}
	if c.Preview.URL != "" || c.Docker.AgentImage != "" || c.Docker.SidecarImage != "" {
		errs = append(errs, errors.New("cubesandbox requires preview.url and OpenSandbox agent/sidecar images to be omitted"))
	}
	if c.Cube.Templates[c.ProbeImage] == "" {
		errs = append(errs, errors.New("cube.templates must include the pinned probe_image"))
	}
	if len(c.Cube.StoragePaths) == 0 {
		errs = append(errs, errors.New("cube.storage_paths must name the backing storage mount points of the Cube workers"))
	}
	for _, path := range c.Cube.StoragePaths {
		if !filepath.IsAbs(path) || path == "/" || filepath.Clean(path) != path || strings.ContainsAny(path, "\r\n") {
			errs = append(errs, errors.New("cube.storage_paths needs clean absolute mount points on dedicated storage"))
			break
		}
	}
	return errors.Join(append(errs, c.cubeConfig().Validate())...)
}

// Read every configured worker volume. Admission uses the least free space,
// so a healthy node cannot mask a full or inaccessible one.
func cubeStorage(paths []string) func(context.Context) (int64, int64, error) {
	return func(ctx context.Context) (int64, int64, error) {
		var total, free int64
		if len(paths) == 0 {
			return 0, 0, errors.New("no Cube backing storage configured")
		}
		for i, path := range paths {
			if err := ctx.Err(); err != nil {
				return 0, 0, err
			}
			t, f, err := cubeMountSpace(path)
			if err != nil {
				return 0, 0, fmt.Errorf("cube.storage_paths %q: %w", path, err)
			}
			if i == 0 || f < free {
				total, free = t, f
			}
		}
		return total, free, nil
	}
}
