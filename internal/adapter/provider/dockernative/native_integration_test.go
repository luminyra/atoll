package dockernative

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/luminyra/atoll/internal/domain/sandbox"
	"github.com/luminyra/isle"
)

// Called by the opt-in Docker Engine test, reusing its isolated container.
func checkNativeWorkload(t *testing.T, ctx context.Context, p *Provider, id string) {
	t.Helper()
	run := func(line, want string) {
		t.Helper()
		s, e := p.Exec(ctx, id, line)
		if e != nil || s != want {
			t.Fatalf("exec %q: %q %v", line, s, e)
		}
	}
	run(`id -u; pwd; test ! -S /var/run/docker.sock && ls /sys/class/net`, "65534\n/work\nlo")
	dirs, err := p.List(ctx, id, "/")
	if err != nil || !slices.ContainsFunc(dirs, func(x isle.FileInfo) bool { return x.Path == "/work" && x.Dir }) {
		t.Fatalf("root directory %+v %v", dirs, err)
	}
	// Transfer a binary file larger than an exec frame. The name must remain data.
	const dir = "/work/new directory"
	const name = dir + "/.quoted '$() file"
	data := bytes.Repeat([]byte{0, '\n', 0xff, 1}, (1<<18)+7)
	mustUpload := func(data []byte) {
		t.Helper()
		if err := p.Upload(ctx, id, name, bytes.NewReader(data)); err != nil {
			t.Fatal(err)
		}
	}
	mustUpload(data)
	// Neither a broken input stream nor an unknown-length oversized upload
	// may truncate the old inode or create a new destination.
	for _, dst := range []string{name, dir + "/absent"} {
		cause := errors.New("input interrupted")
		broken := io.MultiReader(strings.NewReader("partial"), iotest.ErrReader(cause))
		if err := p.Upload(ctx, id, dst, broken); !errors.Is(err, cause) {
			t.Fatalf("interrupted upload: %v", err)
		}
		limited := &sandbox.CappedReader{R: strings.NewReader("12345"), Left: 4}
		if err := p.Upload(ctx, id, dst, limited); !errors.Is(err, sandbox.ErrFileOverLimit) {
			t.Fatalf("oversized upload: %v", err)
		}
	}
	// A caller can stop a download without draining it or blocking another request.
	part, err := p.Download(ctx, id, name)
	if err != nil {
		t.Fatal(err)
	}
	if err := part.Close(); err != nil {
		t.Fatal(err)
	}
	r, err := p.Download(ctx, id, name)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(r)
	r.Close()
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("download %d bytes, want %d: %v", len(got), len(data), err)
	}
	entries, err := p.List(ctx, id, dir)
	if err != nil || len(entries) != 1 || entries[0].Path != name || entries[0].Size != int64(len(data)) || entries[0].Dir || entries[0].Modified.IsZero() {
		t.Fatalf("listing %+v %v", entries, err)
	}
	// Hold one upload open while a second writer publishes. The first writer's
	// partial contents stay invisible and its later rename wins.
	pr, pw := io.Pipe()
	defer pw.Close()
	done := make(chan error, 1)
	go func() { defer pr.Close(); done <- p.Upload(ctx, id, name, pr) }()
	if _, err := pw.Write([]byte("first ")); err != nil {
		t.Fatal(err)
	}
	mustUpload([]byte("second"))
	run("cat /work/new*/.quoted*", "second")
	if _, err := pw.Write([]byte("complete")); err != nil {
		t.Fatal(err)
	}
	pw.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	run("cat /work/new*/.quoted*", "first complete")
	run("chmod 400 /work/new*/.quoted*", "")
	if err := p.Upload(ctx, id, name, strings.NewReader("changed")); !errors.Is(err, isle.ErrDenied) {
		t.Fatalf("read-only file: %v", err)
	}
	run("cat /work/new*/.quoted*", "first complete")
	run(`chmod 700 /work/new*/.quoted*; stat -c '%a %u' /work/new*/.quoted*`, "700 65534")
	mustUpload(nil)
	r, err = p.Download(ctx, id, name)
	if err != nil {
		t.Fatal(err)
	}
	got, err = io.ReadAll(r)
	r.Close()
	if err != nil || len(got) != 0 {
		t.Fatalf("empty file %d bytes: %v", len(got), err)
	}
	run(`stat -c '%a %s' /work/new*/.quoted*`, "700 0")
	if err = p.Upload(ctx, id, "/etc/atoll-native-test", strings.NewReader("x")); !errors.Is(err, isle.ErrDenied) {
		t.Fatalf("rootfs upload %v", err)
	}
	run(`ln -s /etc/passwd /work/link; mkfifo /work/fifo`, "")
	for _, f := range []string{"/work/link", "/work/fifo", dir} {
		if _, err = p.Download(ctx, id, f); !errors.Is(err, isle.ErrInvalid) {
			t.Fatalf("download %s: %v", f, err)
		}
		if err = p.Upload(ctx, id, f, strings.NewReader("x")); !errors.Is(err, isle.ErrInvalid) {
			t.Fatalf("upload %s: %v", f, err)
		}
	}
	if err = p.Remove(ctx, id, "/work/link"); err != nil {
		t.Fatal(err)
	}
	if err = p.Remove(ctx, id, dir); !errors.Is(err, isle.ErrInvalid) {
		t.Fatalf("remove directory %v", err)
	}
	if err = p.Remove(ctx, id, name); err != nil {
		t.Fatal(err)
	}
	if _, err = p.Download(ctx, id, name); !errors.Is(err, isle.ErrMissing) {
		t.Fatalf("deleted file %v", err)
	}

	// Another installation must never be able to read or change this workload.
	other, _ := New(Config{Owner: p.c.Owner + "-other", Socket: p.c.Socket})
	if _, err = other.List(ctx, id, "/"); !errors.Is(err, isle.ErrMissing) {
		t.Fatalf("other owner %v", err)
	}
	cmd, err := p.Start(ctx, id, isle.Command{Line: `printf 'abcdef'`, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	await := func(cmd string, done func(isle.CommandStatus) bool) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			st, err := p.Status(ctx, id, cmd)
			if err != nil {
				t.Fatal(err)
			}
			if done(st) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("unexpected command status %+v", st)
			}
			time.Sleep(40 * time.Millisecond)
		}
	}
	await(cmd, func(st isle.CommandStatus) bool { return !st.Running && st.Exit == 0 })
	out, err := p.Output(ctx, id, cmd, 1, 3)
	if err != nil || string(out) != "bcd" {
		t.Fatalf("command output %q %v", out, err)
	}
	cmd, err = p.Start(ctx, id, isle.Command{Line: `sleep 60 & echo $! >/work/child; wait`, Timeout: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	var pid string
	deadline := time.Now().Add(5 * time.Second)
	for {
		pid, err = p.Exec(ctx, id, `cat /work/child`)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal(err)
		}
		time.Sleep(30 * time.Millisecond)
	}
	if err = p.Cancel(ctx, id, cmd); err != nil {
		t.Fatal(err)
	}
	st, err := p.Status(ctx, id, cmd)
	if err != nil || st.Running || st.Exit != -1 {
		t.Fatalf("canceled command %+v: %v", st, err)
	}
	if err = p.Cancel(ctx, id, cmd); err != nil {
		t.Fatalf("repeat cancel: %v", err)
	}
	run(fmt.Sprintf(`test ! -e /proc/%s/status && printf reusable`, pid), "reusable")
	// Timeout is enforced by the detached supervisor, without a polling client.
	cmd, err = p.Start(ctx, id, isle.Command{Line: "sleep 60", Timeout: 150 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	await(cmd, func(st isle.CommandStatus) bool { return !st.Running && st.Exit == -1 })
	// Atoll probes the first byte past its quota to flag output overflow.
	cfg := p.c
	cfg.OutputBytes = 32
	bounded, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	cmd, err = bounded.Start(ctx, id, isle.Command{Line: "yes bounded", Timeout: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	await(cmd, func(st isle.CommandStatus) bool { return !st.Running && st.Exit == -1 })
	out, err = bounded.Output(ctx, id, cmd, 0, 128)
	if err != nil || len(out) != 33 {
		t.Fatalf("bounded output %d %v", len(out), err)
	}
	out, err = bounded.Output(ctx, id, cmd, 33, 16)
	if err != nil || len(out) != 0 {
		t.Fatalf("output past limit %q %v", out, err)
	}
}
