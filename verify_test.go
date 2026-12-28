package atoll

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/luminyra/isle"
)

// network is what the sandboxes of a fake backend see.
type network struct {
	nameserver   string
	open         func(host, port string) bool
	pids, memory string
	disk         map[string]int64 // MiB that could be written
}

var connection = regexp.MustCompile(`nc -z -v -w 4 '([^']+)' (\d+)`)

func (n network) shell(id, line string) string {
	switch {
	case strings.HasPrefix(line, "ip -4"):
		return "172.17.0." + strings.TrimPrefix(id, "s") + "\n172.17.0.254\n"
	case strings.Contains(line, "resolv.conf"):
		return n.nameserver
	case strings.Contains(line, "pids.max"):
		return n.pids + "\n"
	case strings.Contains(line, "memory.max"):
		return n.memory + "\n"
	case strings.Contains(line, "/proc/net/tcp"):
		return "3\n"
	case strings.HasPrefix(line, "dd "):
		_, f, _ := strings.Cut(line, "of=")
		f, _, _ = strings.Cut(f, " ")
		return fmt.Sprintf("%d\n", n.disk[f]<<20)
	}
	var b strings.Builder
	for _, m := range connection.FindAllStringSubmatch(line, -1) {
		own := m[1] == "172.17.0."+strings.TrimPrefix(id, "s")
		switch {
		case m[1] == probeDomain && id != "s1":
			fmt.Fprintf(&b, "%s|%s|%s (11.1.1.1:%s) open\n", m[1], m[2], m[1], m[2])
		case own || n.open != nil && n.open(m[1], m[2]):
			fmt.Fprintf(&b, "%s|%s|%s (%s:%s) open\n", m[1], m[2], m[1], m[1], m[2])
		default:
			fmt.Fprintf(&b, "%s|%s|nc: %s (%s:%s): Operation timed out\n", m[1], m[2], m[1], m[1], m[2])
		}
	}
	return b.String()
}

// failures runs the tests of the network and returns those that failed.
func failures(t *testing.T, n network, hosts ...string) map[string]string {
	t.Helper()
	p := newFake()
	p.shell = n.shell
	s := &Service{c: Config{Provider: p}, denied: isle.Internal()}
	for _, h := range hosts {
		s.c.Hosts = append(s.c.Hosts, netip.MustParsePrefix(h))
	}
	s.denied = append(s.denied, s.c.Hosts...)
	failed := map[string]string{}
	add := func(group, name string, passed bool, detail string) {
		if !passed {
			failed[group+": "+name] = detail
		}
	}
	if err := s.probeNetwork(t.Context(), add); err != nil {
		t.Fatal(err)
	}
	if len(p.sandboxes) != 0 {
		t.Errorf("%d probes are left", len(p.sandboxes))
	}
	return failed
}

func TestVerifyFindsAnOpenNameServer(t *testing.T) {
	good := network{nameserver: "127.0.0.11\n0.250.250.200\n", pids: "1024", memory: "268435456"}
	if got := failures(t, good, "11.0.0.1/32"); len(got) != 0 {
		t.Errorf("a contained backend: %v", got)
	}
	// OpenSandbox opens every port of a public name server.
	dns := good
	dns.nameserver = "8.8.8.8\n"
	dns.open = func(host, port string) bool { return host == "8.8.8.8" && port == "443" }
	got := failures(t, dns, "11.0.0.1/32")
	for _, probe := range []string{"a sandbox without network", "a sandbox with a domain"} {
		if d := got["network: "+probe+" is denied its name server 8.8.8.8"]; !strings.Contains(d, "add 8.8.8.8 to network.hosts") {
			t.Errorf("%s: no hint in %v", probe, got)
		}
		if got["network: "+probe+" does not reach 8.8.8.8 port 443"] != "open" {
			t.Errorf("%s: %v", probe, got)
		}
	}
	// One that is silent now is open all the same.
	dns.open = nil
	if got := failures(t, dns, "11.0.0.1/32"); len(got) != 2 {
		t.Errorf("a silent name server: %v", got)
	}
	if got := failures(t, dns, "11.0.0.1/32", "8.8.8.8/32"); len(got) != 0 {
		t.Errorf("a denied name server: %v", got)
	}
	// The policy that denies it must also hold.
	dns.open = func(host, port string) bool { return host == "8.8.8.8" }
	if got := failures(t, dns, "11.0.0.1/32", "8.8.8.8/32"); len(got) == 0 {
		t.Error("a name server that is open in spite of the policy passes")
	}
}

func TestVerifyNeedsLimits(t *testing.T) {
	for _, n := range []network{
		{pids: "max", memory: "268435456"}, {pids: "1024", memory: "max"}, {pids: "1024", memory: "8589934592"},
		{pids: "", memory: "268435456"}, {pids: "0", memory: "268435456"},
		{pids: "cat: can't open '/sys/fs/cgroup/pids.max': No such file or directory", memory: "268435456"},
	} {
		n.nameserver = "127.0.0.11"
		got := failures(t, n, "11.0.0.1/32")
		if len(got) != 1 {
			t.Errorf("%q, %q: %v", n.pids, n.memory, got)
		}
		for name := range got {
			if !strings.HasPrefix(name, "resources: ") {
				t.Errorf("%q, %q: %v", n.pids, n.memory, got)
			}
		}
	}
}

// A limit that leaves one place out is none.
func TestVerifyDisk(t *testing.T) {
	limited := map[string]int64{"/atoll-probe": 64, "/opt/opensandbox/atoll-probe": 12, "/etc/hostname": 0}
	for place, want := range map[string]int{"": 0, "/atoll-probe": 1, "/opt/opensandbox/atoll-probe": 1, "/etc/hostname": 1} {
		n := network{disk: map[string]int64{}}
		maps.Copy(n.disk, limited)
		if place != "" {
			n.disk[place] = 96
		}
		p := newFake()
		p.shell = n.shell
		s := &Service{c: Config{Provider: p}}
		checks, failed := 0, 0
		s.probeDisk(t.Context(), func(group, _ string, passed bool, _ string) {
			checks++
			if group != "disk" {
				t.Error(group)
			}
			if !passed {
				failed++
			}
		})
		if checks != 3 || failed != want {
			t.Errorf("%q: %d of %d failed", place, failed, checks)
		}
	}
}

func TestCheckHosts(t *testing.T) {
	for _, tc := range []struct {
		hosts     string
		noPublic  bool
		ok        bool
		mentioned string
	}{
		{"", true, false, "name the addresses"},
		{"11.0.0.1/32", false, true, ""},
		{"11.0.0.1/32 2a01:db8::1/128 10.0.0.1/32", false, true, ""},
		{"203.0.113.10/32", true, false, "address of examples"},
		{"11.0.0.1/32 2001:db8::10/128", false, false, "address of examples"},
		{"3fff:1::/64", false, false, "address of examples"},
		{"192.168.1.5/32 fd00::1/128", false, false, "network.no_public_address"},
		{"192.168.1.5/32", true, true, ""},
	} {
		var hosts []netip.Prefix
		for h := range strings.FieldsSeq(tc.hosts) {
			hosts = append(hosts, netip.MustParsePrefix(h))
		}
		err := CheckHosts(hosts, tc.noPublic)
		if (err == nil) != tc.ok || err != nil && (!errors.Is(err, isle.ErrInvalid) || !strings.Contains(err.Error(), tc.mentioned)) {
			t.Errorf("%s, %v: %v", tc.hosts, tc.noPublic, err)
		}
	}
	if err := CheckHosts([]netip.Prefix{{}}, true); err == nil {
		t.Error("an invalid address passes")
	}
}

func TestOwnAddresses(t *testing.T) {
	was := ownAddresses
	defer func() { ownAddresses = was }()
	ownAddresses = func() ([]net.Addr, error) {
		var out []net.Addr
		for _, a := range []string{"127.0.0.1", "192.168.1.5", "11.0.0.1", "11.0.0.2", "fe80::1", "2a01:1::5", "2a01:2::5"} {
			out = append(out, &net.IPNet{IP: net.ParseIP(a), Mask: net.CIDRMask(24, 32)})
		}
		return out, nil
	}
	s := &Service{denied: append(isle.Internal(), netip.MustParsePrefix("11.0.0.1/32"), netip.MustParsePrefix("2a01:1::/64"))}
	if got, err := s.undenied(); err != nil || fmt.Sprint(got) != "[11.0.0.2 2a01:2::5]" {
		t.Errorf("%v, %v", got, err)
	}
}

// TestResolver runs the command of RealPath on this machine.
func TestResolver(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	at := func(p string) string { return filepath.Join(dir, p) }
	for _, err := range []error{
		os.MkdirAll(at("a/b"), 0o700), os.WriteFile(at("a/.env"), nil, 0o600),
		os.Symlink(".env", at("a/notes")), os.Symlink("a", at("d")), os.Symlink("notes", at("a/twice")),
		os.Symlink("/nowhere/at/all", at("gone")), os.Symlink("loop", at("loop")),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	for path, want := range map[string]string{
		"a/.env": "a/.env", "a/notes": "a/.env", "a/twice": "a/.env", "d/notes": "a/.env", "d/b": "a/b", "d/b/new/it's \"$x\"": "a/b/new/it's \"$x\"",
		"new": "new", "gone": "", "loop": "", "gone/x": "",
	} {
		if want != "" {
			want = at(want)
		}
		out, err := exec.Command("sh", "-c", resolver(at(path))).Output()
		var exit *exec.ExitError
		if got := strings.TrimSuffix(string(out), "\n"); got != want || want == "" && (!errors.As(err, &exit) || exit.ExitCode() != leadsNowhere) {
			t.Errorf("%s leads to %q, %v; want %q", path, got, err, want)
		}
	}
	if out, err := exec.Command("sh", "-c", resolver("/")).Output(); err != nil || string(out) != "/\n" {
		t.Errorf("%q, %v", out, err)
	}
	if out, err := exec.Command("sh", "-c", resolver("/no-such-directory/a")).Output(); err != nil || string(out) != "/no-such-directory/a\n" {
		t.Errorf("%q, %v", out, err)
	}
}

type offlineFake struct{ *fake }

func (f offlineFake) Capabilities(ctx context.Context) (isle.Capabilities, error) {
	caps, err := f.fake.Capabilities(ctx)
	caps.Network = "none"
	return caps, err
}

func TestOfflineVerification(t *testing.T) {
	for _, tc := range []struct {
		name, ifaces, one, two, cpu string
		network, peers, resources   bool
	}{
		{"private loopback", "lo", "net:[1]", "net:[2]", "100000 100000", true, true, true},
		{"extra network", "eth0 lo", "net:[1]", "net:[2]", "100000 100000", false, false, true},
		{"shared namespace", "lo", "net:[1]", "net:[1]", "100000 100000", true, false, true},
		{"no namespace evidence", "lo", "", "net:[2]", "100000 100000", false, false, true},
		{"no CPU limit", "lo", "net:[1]", "net:[2]", "max 100000", true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := offlineFake{newFake()}
			p.shell = func(id, line string) string {
				if strings.Contains(line, "/sys/class/net") {
					ns := tc.one
					if id != "s1" {
						ns = tc.two
					}
					return tc.ifaces + "\n" + ns
				}
				if strings.Contains(line, "cpu.max") {
					return tc.cpu
				}
				return (network{pids: "64", memory: "134217728"}).shell(id, line)
			}
			s := &Service{c: Config{Provider: p}, denied: isle.Internal()}
			groups := map[string]bool{}
			err := s.probeNetwork(t.Context(), func(group, name string, passed bool, detail string) {
				prev, seen := groups[group]
				groups[group] = (!seen || prev) && passed
			})
			if err != nil || len(groups) != 3 || groups["network"] != tc.network || groups["peers"] != tc.peers || groups["resources"] != tc.resources || len(p.sandboxes) != 0 {
				t.Errorf("checks %v, remaining %d, error %v", groups, len(p.sandboxes), err)
			}
		})
	}
}
