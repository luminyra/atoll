//go:build integration

package atoll

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/luminyra/atoll/internal/adapter/provider/dockernative"
	"github.com/luminyra/isle"
)

// Exercise the same admission checks, persisted templates and command watcher
// as the serving process, using a private database schema and container owner.
func TestDockerNativeLease(t *testing.T) {
	socket := os.Getenv("ATOLL_NATIVE_TEST_SOCKET")
	if socket == "" {
		t.Skip("set ATOLL_NATIVE_TEST_SOCKET to test real containers")
	}
	ctx := t.Context()
	const outputLimit = 256
	p, err := dockernative.New(dockernative.Config{Socket: socket, Owner: fmt.Sprintf("lease-check-%d", time.Now().UnixNano()), Pids: 96, OutputBytes: outputLimit})
	if err != nil {
		t.Fatal(err)
	}
	db := database(t)
	old := open(t, db, Config{Provider: newFake()})
	offline := build
	offline.Image = DefaultProbeImage
	online := offline
	online.Public = true
	if _, err = old.Publish(ctx, "op", online); err != nil {
		t.Fatal(err)
	}
	s := open(t, db, Config{Provider: p, Limits: Limits{OutputBytes: outputLimit}, Disk: Disk{Separate: true, Interval: time.Minute, MinFreeMiB: 1}})
	if _, err = s.Apply(ctx, "alice", "before-verify", Order{Template: "build"}); !errors.Is(err, ErrClosed) {
		t.Fatalf("unverified admission: %v", err)
	}
	v, err := s.Verify(ctx, "op")
	if err != nil || !v.Network || !v.Peers || !v.Resources || v.Disk || v.Credentials {
		t.Fatalf("verify: %+v, %v", v, err)
	}
	if _, err = s.Apply(ctx, "alice", "online", Order{Template: "build"}); !errors.Is(err, isle.ErrInvalid) {
		t.Fatalf("old online offer: %v", err)
	}
	if rows, err := s.Offers(ctx, "alice"); err != nil || len(rows) != 0 {
		t.Fatalf("online offer listed: %+v %v", rows, err)
	}
	if _, err = s.Publish(ctx, "op", online); !errors.Is(err, isle.ErrInvalid) {
		t.Fatalf("publish online: %v", err)
	}
	if n, err := s.Publish(ctx, "op", offline); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	if err = s.Rollback(ctx, "op", "build", 1); !errors.Is(err, isle.ErrInvalid) {
		t.Fatalf("rollback to online: %v", err)
	}
	l, err := s.Apply(ctx, "alice", "offline", Order{Template: "build"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if box, e := p.FindByRequest(cleanup, l.ID); e == nil {
			if e = p.Delete(cleanup, box.ID); e != nil {
				t.Error(e)
			}
		} else if !errors.Is(e, isle.ErrMissing) {
			t.Error(e)
		}
	})
	sweep(t, s)
	state(t, s, "alice", l.ID, "running")
	if err = s.Upload(ctx, "alice", l.ID, "/work/in", strings.NewReader("hello")); err != nil {
		t.Fatal(err)
	}
	c, err := s.Start(ctx, "alice", l.ID, "transform", Run{Command: "tr a-z A-Z <in | tee out", Dir: "/work", TimeoutSeconds: 10})
	if err != nil {
		t.Fatal(err)
	}
	for until := time.Now().Add(15 * time.Second); time.Now().Before(until); {
		if err = s.WatchCommands(ctx); err != nil {
			t.Fatal(err)
		}
		c, err = s.Command(ctx, "alice", l.ID, c.ID, 0)
		if err != nil {
			t.Fatal(err)
		}
		if c.Done() {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if c.State != "succeeded" {
		t.Fatalf("command %+v", c)
	}
	o, err := s.Output(ctx, "alice", l.ID, c.ID, 1, 0)
	if err != nil || string(o.Data) != "ELLO" {
		t.Fatalf("output: %+v %v", o, err)
	}
	r, err := s.Download(ctx, "alice", l.ID, "/work/out")
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(r)
	_ = r.Close()
	if string(b) != "HELLO" || err != nil {
		t.Fatal(string(b), err)
	}
	noisy, err := s.Start(ctx, "alice", l.ID, "short-output-burst", Run{Command: "head -c 1024 /dev/zero", TimeoutSeconds: 5})
	if err != nil {
		t.Fatal(err)
	}
	noisy, err = s.Command(ctx, "alice", l.ID, noisy.ID, 5*time.Second)
	if err != nil || noisy.State != "failed" || noisy.Reason != "output_limit" {
		t.Fatalf("output limit %+v, %v", noisy, err)
	}
	output, err := s.Output(ctx, "alice", l.ID, noisy.ID, 0, 0)
	if err != nil || len(output.Data) != outputLimit || !output.Done {
		t.Fatalf("visible output %d, done %v, error %v", len(output.Data), output.Done, err)
	}
	if err = s.Stop(ctx, "alice", l.ID); err != nil {
		t.Fatal(err)
	}
	sweep(t, s)
	state(t, s, "alice", l.ID, "ended")
	if _, err = p.FindByRequest(ctx, l.ID); !errors.Is(err, isle.ErrMissing) {
		t.Fatalf("container after lease ended: %v", err)
	}
}
