package dockernative

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/luminyra/isle"
)

// An explicit socket opts in to a real Engine run. Cleanup is scoped to an
// owner unique to this run and never enumerates other installations' leases.
func TestDockerEngineLifecycle(t *testing.T) {
	socket := os.Getenv("ATOLL_NATIVE_TEST_SOCKET")
	if socket == "" {
		t.Skip("set ATOLL_NATIVE_TEST_SOCKET to run against a local Docker Engine")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	c := Config{Socket: socket, Owner: fmt.Sprintf("atoll-native-check-%d", time.Now().UnixNano()), Pids: 128}
	p, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	s := nativeTestSpec()
	s.Image = "alpine:3.23"
	s.Expires = time.Now().Add(2 * time.Minute)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		ids, err := p.list(ctx, s.Request)
		if err != nil {
			t.Error(err)
			return
		}
		for _, id := range ids {
			if err = p.Delete(ctx, id); err != nil && !errors.Is(err, isle.ErrMissing) {
				t.Error(err)
			}
		}
	})
	x, err := p.Create(ctx, s)
	if err != nil || x.State != isle.StateRunning {
		t.Fatalf("create %+v %v", x, err)
	}
	if err = p.CheckEgress(ctx, x.ID, isle.Egress{}); err != nil {
		t.Fatal(err)
	}
	t.Run("workload", func(t *testing.T) { checkNativeWorkload(t, ctx, p, x.ID) })
	stats, err := p.Stats(ctx, x.ID)
	if err != nil || stats.MemoryLimit != 128<<20 || stats.PIDs <= 0 {
		t.Fatalf("stats %+v %v", stats, err)
	}
	until := time.Now().Add(3 * time.Minute)
	if err = p.Extend(ctx, x.ID, until); err != nil {
		t.Fatal(err)
	}
	p, _ = New(c)
	y, err := p.FindByRequest(ctx, s.Request)
	if err != nil || y != x {
		t.Fatalf("lookup after provider restart %+v %v", y, err)
	}
	if _, err = p.Create(ctx, s); !errors.Is(err, isle.ErrUnknown) {
		t.Fatalf("duplicate request %v", err)
	}
	current, err := p.lookup(ctx, x.ID)
	if err != nil || current.Name != "/"+leaseName(x.ID, until) {
		t.Fatalf("persisted expiry %+v %v", current, err)
	}
	if err = p.Delete(ctx, x.ID); err != nil {
		t.Fatal(err)
	}
	_, err = p.FindByRequest(ctx, s.Request)
	if !errors.Is(err, isle.ErrMissing) {
		t.Fatalf("deleted lease %v", err)
	}
}
