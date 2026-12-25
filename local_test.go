//go:build integration

package atoll

import (
	"io"
	"net"
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/luminyra/isle/opensandbox"
	"github.com/luminyra/isle/opensandbox/docker"
)

// local returns the Docker whose socket ISLE_DOCKER names, or an OpenSandbox
// server of isle's opensandbox/local.sh:
//
//	ISLE_DOCKER=/var/run/docker.sock sh integration.sh -run TestLocal .
//	sh ../isle/opensandbox/local.sh sh integration.sh -run TestLocal .
func local(t *testing.T) (Provider, Config) {
	t.Helper()
	var p Provider
	var err error
	if socket, origin := os.Getenv("ISLE_DOCKER"), os.Getenv("ISLE_ORIGIN"); socket != "" {
		p, err = docker.New(docker.Config{Socket: socket, Owner: "atoll-test"})
	} else if origin != "" {
		p, err = opensandbox.New(origin, os.Getenv("OPENSANDBOX_SERVER_API_KEY"), "atoll-test")
	} else {
		t.Skip("neither ISLE_DOCKER nor ISLE_ORIGIN is set")
	}
	if err != nil {
		t.Fatal(err)
	}
	// The address by which this machine reaches others; nothing is sent.
	c, err := net.Dial("udp4", "192.0.2.1:9")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	host := c.LocalAddr().(*net.UDPAddr).AddrPort().Addr()
	return p, Config{BackendID: "local", Provider: p, Identity: cast(), Hosts: []netip.Prefix{netip.PrefixFrom(host, 32)}, NoPublicAddress: true, Local: true,
		Disk: Disk{Interval: time.Minute, MinFreeMiB: 1, Separate: true}}
}

// TestLocalVerify must find, with ATOLL_TEST_CONTAINED=false, a failure of a server that does
// not contain its sandboxes, one with egress mode dns.
func TestLocalVerify(t *testing.T) {
	_, c := local(t)
	s, err := New(t.Context(), database(t), c)
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	v, err := s.Verify(t.Context(), "test")
	if err != nil {
		t.Fatal(err)
	}
	want := os.Getenv("ATOLL_TEST_CONTAINED") != "false"
	for _, k := range v.Checks {
		if !k.Passed || testing.Verbose() {
			t.Logf("%s: %s: %v %s", k.Group, k.Name, k.Passed, k.Detail)
		}
		if (k.Group == "limits" || k.Group == "resources") && !k.Passed && want {
			t.Error(k.Name)
		}
	}
	t.Logf("version %s, %d checks in %v, disk limit holds: %v", v.BackendVersion, len(v.Checks), time.Since(started).Round(time.Second), v.Disk)
	if v.Network != want || v.Peers != want {
		t.Fatalf("network %v, peers %v; want %v", v.Network, v.Peers, want)
	}
	if err := s.ReadDisk(t.Context()); err != nil && want {
		t.Fatal(err)
	}
	if err := s.Admits(t.Context()); (err == nil) != want {
		t.Fatalf("admits: %v", err)
	}
}

func TestLocalLease(t *testing.T) {
	if os.Getenv("ATOLL_TEST_CONTAINED") == "false" {
		t.Skip("the server does not contain its sandboxes")
	}
	p, c := local(t)
	s, err := New(t.Context(), database(t), c)
	if err != nil {
		t.Fatal(err)
	}
	version, err := p.Version(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	attest(t, s, version, true, true)
	if err := s.ReadDisk(t.Context()); err != nil {
		t.Fatal(err)
	}
	d := build
	d.Image = "alpine@sha256:469c9ea410b9215eaee7976ba6c0639039b444be8e5d638f7abbada189971eb2" // 3.23
	if _, err := s.Publish(t.Context(), "op", d); err != nil {
		t.Fatal(err)
	}
	l, err := s.Apply(t.Context(), "alice", "one", Order{Template: "build", Env: map[string]string{"GREETING": "hello"}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = s.Stop(t.Context(), "alice", l.ID)
		for range 60 {
			if err := s.Sweep(t.Context()); err != nil {
				t.Error(err)
			}
			if g, err := s.Get(t.Context(), "alice", l.ID); err == nil && g.State == "ended" {
				return
			}
			time.Sleep(time.Second)
		}
		t.Error("the sandbox did not end")
	}()
	for deadline := time.Now().Add(time.Minute); l.State != "running"; {
		if time.Now().After(deadline) {
			t.Fatalf("lease %+v", l)
		}
		sweep(t, s)
		if l, err = s.Get(t.Context(), "alice", l.ID); err != nil {
			t.Fatal(err)
		}
		time.Sleep(200 * time.Millisecond)
	}
	if err := s.Upload(t.Context(), "alice", l.ID, "/work/deep/er/a b.txt", strings.NewReader("content")); err != nil {
		t.Fatal(err)
	}
	if err := s.Upload(t.Context(), "alice", l.ID, "/work/empty", strings.NewReader("")); err != nil {
		t.Fatal(err)
	}
	k, err := s.Start(t.Context(), "alice", l.ID, "k1", Run{Command: `cat "deep/er/a b.txt"; echo " $GREETING $MORE"; wc -c <empty; exit 3`, Dir: "/work", Env: map[string]string{"MORE": "you"}, TimeoutSeconds: 30})
	if err != nil {
		t.Fatal(err)
	}
	if k, err = s.Command(t.Context(), "alice", l.ID, k.ID, 20*time.Second); err != nil || k.State != "failed" || k.ExitCode == nil || *k.ExitCode != 3 {
		t.Fatalf("command %+v, %v", k, err)
	}
	o, err := s.Output(t.Context(), "alice", l.ID, k.ID, 0, 0)
	if err != nil || strings.Join(strings.Fields(string(o.Data)), " ") != "content hello you 0" || !o.Done {
		t.Fatalf("output %q %+v, %v", o.Data, o, err)
	}
	list, err := s.Files(t.Context(), "alice", l.ID, "/work")
	if err != nil || len(list) != 2 {
		t.Fatalf("files %+v, %v", list, err)
	}
	r, err := s.Download(t.Context(), "alice", l.ID, "/work/deep/er/a b.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if b, err := io.ReadAll(r); err != nil || string(b) != "content" {
		t.Fatalf("download %q, %v", b, err)
	}
	// Where links lead, with the readlink of Alpine.
	if k, err = s.Start(t.Context(), "alice", l.ID, "k2", Run{Command: "cd /work && ln -s deep/er/a* notes && ln -s /work/deep d && ln -s /nowhere/at/all gone", TimeoutSeconds: 30}); err != nil {
		t.Fatal(err)
	}
	if k, err = s.Command(t.Context(), "alice", l.ID, k.ID, 20*time.Second); err != nil || k.State != "succeeded" {
		t.Fatalf("command %+v, %v", k, err)
	}
	for path, want := range map[string]string{
		"/": "/", "/work/empty": "/work/empty", "/work/notes": "/work/deep/er/a b.txt", "/work/d/er": "/work/deep/er",
		"/work/d/new/it's": "/work/deep/new/it's", "/new/a": "/new/a", "/work/gone": "",
	} {
		if got, err := s.RealPath(t.Context(), "alice", l.ID, path); got != want || (err != nil) != (want == "") {
			t.Errorf("%s leads to %q, %v", path, got, err)
		}
	}
	if err := s.Remove(t.Context(), "alice", l.ID, "/work/empty"); err != nil {
		t.Fatal(err)
	}
	if g, err := s.Extend(t.Context(), "alice", l.ID, 5*time.Minute); err != nil || !g.Expires.After(l.Expires) {
		t.Fatalf("extend %+v, %v", g, err)
	}
}
