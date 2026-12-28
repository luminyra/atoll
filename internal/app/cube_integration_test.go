//go:build integration

package app

import (
	"context"
	"errors"

	"io"
	"os"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/luminyra/atoll"
	"github.com/luminyra/cask/casktest"
	"github.com/luminyra/isle"
)

// The test owns a fresh PostgreSQL schema and a unique Cube installation ID.
// Only identity is local. Verification, commands, files, renewal and cleanup
// all go through the configured cluster. No production lease is enumerated.
type cubeTestIdentity struct{}

func (cubeTestIdentity) Verify(context.Context, string) (atoll.Caller, error) {
	return atoll.Caller{App: "cube-test", ID: "acceptance"}, nil
}
func (i cubeTestIdentity) Builder(ctx context.Context, t string) (atoll.Caller, error) {
	return i.Verify(ctx, t)
}
func TestCubeClusterLease(t *testing.T) {
	path := os.Getenv("ATOLL_TEST_CUBE_CONFIG")
	if path == "" {
		t.Skip("set ATOLL_TEST_CUBE_CONFIG for a dedicated real Cube cluster")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Minute)
	defer cancel()
	cfg, err := Load([]string{"-config", path}, nil, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Provider != "cubesandbox" {
		t.Fatal("this test requires provider=cubesandbox")
	}
	image := os.Getenv("ATOLL_TEST_CUBE_WORK_IMAGE")
	if image == cfg.ProbeImage || cfg.Cube.Templates[image] == "" {
		t.Fatal("set ATOLL_TEST_CUBE_WORK_IMAGE to the mapped 1 vCPU / 512 MiB workload digest")
	}
	cfg.BackendID = "accept-" + uuid.NewV7().String()
	cfg.Cube.StateDir = t.TempDir()
	c, err := cfg.controller()
	if err != nil {
		t.Fatal(err)
	}
	c.Identity = cubeTestIdentity{}
	s, err := atoll.New(ctx, casktest.Open(t, "ATOLL_TEST_DATABASE_URL", nil), c)
	if err != nil {
		t.Fatal(err)
	}
	v, err := s.Verify(ctx, "acceptance")
	if err != nil || !v.Network || !v.Peers || !v.Resources {
		t.Fatalf("verification %+v: %v", v.Checks, err)
	}
	if err = s.Admits(ctx); err != nil {
		t.Fatal(err)
	}
	d := atoll.Definition{Name: "cube-work", Image: image, CPU: 1, MemoryMiB: 512, DefaultTTL: 3 * time.Minute, MaxTTL: 6 * time.Minute, Allow: []string{"cube-test"}}
	if _, err = s.Publish(ctx, "acceptance", d); err != nil {
		t.Fatal(err)
	}
	const token = "cube-test"
	l, err := s.Apply(ctx, token, "cube-lease", atoll.Order{Template: d.Name})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		clean, stop := context.WithTimeout(context.Background(), 45*time.Second)
		defer stop()
		if err := s.Stop(clean, token, l.ID); err != nil {
			t.Error(err)
		}
		if err := s.Sweep(clean); err != nil {
			t.Error(err)
		}
		if x, err := c.Provider.FindByRequest(clean, l.ID); err == nil {
			if err = c.Provider.Delete(clean, x.ID); err != nil {
				t.Error(err)
			}
			t.Error("lease cleanup needed a provider delete")
		} else if !errors.Is(err, isle.ErrMissing) {
			t.Error(err)
		}
	})
	if err = s.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	box, err := s.Get(ctx, token, l.ID)
	if err != nil || box.State != "running" {
		t.Fatalf("lease %s: %v", box.State, err)
	}
	if _, err = s.Extend(ctx, token, l.ID, 4*time.Minute); err != nil {
		t.Fatal(err)
	}
	if err = s.Upload(ctx, token, l.ID, "/work/input", strings.NewReader("cube-ready")); err != nil {
		t.Fatal(err)
	}
	cmd, err := s.Start(ctx, token, l.ID, "work", atoll.Run{Command: "cat input | tee output", Dir: "/work", TimeoutSeconds: 10})
	if err != nil {
		t.Fatal(err)
	}
	cmd, err = s.Command(ctx, token, l.ID, cmd.ID, 15*time.Second)
	if err != nil || cmd.State != "succeeded" {
		t.Fatal(cmd.State, err)
	}
	out, err := s.Output(ctx, token, l.ID, cmd.ID, 5, 0)
	if err != nil || string(out.Data) != "ready" {
		t.Fatalf("offset output %q: %v", out.Data, err)
	}
	body, err := s.Download(ctx, token, l.ID, "/work/output")
	if err != nil {
		t.Fatal(err)
	}
	buf, err := io.ReadAll(body)
	_ = body.Close()
	if err != nil || string(buf) != "cube-ready" {
		t.Fatal(string(buf), err)
	}
}
