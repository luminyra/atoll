package sandboxes

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"time"
	"uuid"

	"github.com/luminyra/atoll/internal/domain/sandbox"
)

// OwnAddresses returns this machine's network interface addresses. Overridden
// in tests.
var OwnAddresses = net.InterfaceAddrs

// Undenied returns the addresses of this machine that sandboxes may reach.
func (s *Service) Undenied() ([]netip.Addr, error) {
	list, err := OwnAddresses()
	if err != nil {
		return nil, err
	}
	var out []netip.Addr
	for _, a := range list {
		n, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		if ip, ok := netip.AddrFromSlice(n.IP); ok {
			if ip = ip.Unmap(); !sandbox.Denies(s.denied, ip) {
				out = append(out, ip)
			}
		}
	}
	return out, nil
}

func (s *Service) nameservers(ctx context.Context, id string) ([]netip.Addr, error) {
	out, err := s.shell(ctx, id, `awk '$1=="nameserver"{print $2}' /etc/resolv.conf`)
	if err != nil {
		return nil, err
	}
	var list []netip.Addr
	for f := range strings.FieldsSeq(out) {
		a, err := netip.ParseAddr(f)
		if err != nil {
			return nil, errors.New("atoll: a sandbox's /etc/resolv.conf names " + f)
		}
		if a = a.Unmap(); !a.IsLoopback() {
			list = append(list, a.WithZone(""))
		}
	}
	return list, nil
}

// Verify tests, with probe sandboxes, that the backend contains what it runs,
// and persists the verification record.
func (s *Service) Verify(ctx context.Context, operator string) (sandbox.Verification, error) {
	return s.cmd().verify.Handle(ctx, verifyBackend{Operator: operator})
}

type verifyBackend struct{ Operator string }

type verify struct{ s *Service }

func (h verify) Handle(ctx context.Context, in verifyBackend) (sandbox.Verification, error) {
	s := h.s
	if err := sandbox.CheckHosts(s.c.Hosts, s.c.NoPublicAddress); err != nil {
		return sandbox.Verification{}, err
	}
	s.version.Reset()
	version, err := s.backendVersion(ctx)
	if err != nil {
		return sandbox.Verification{}, err
	}
	v := sandbox.Verification{ID: uuid.NewV7().String(), Backend: s.backend, BackendVersion: version}
	add := func(group, name string, passed bool, detail string) {
		v.Checks = append(v.Checks, sandbox.Check{Group: group, Name: name, Passed: passed, Detail: detail})
	}
	if s.c.Local {
		open, err := s.Undenied()
		detail := ""
		if err != nil {
			detail = err.Error()
		} else if len(open) > 0 {
			detail = fmt.Sprintf("add to network.hosts: %v", open)
		}
		add("network", "every address of this machine is denied", detail == "", detail)
	}
	for _, host := range s.c.Hosts {
		v.Tried = append(v.Tried, sandbox.Sample(host).String())
	}
	if err := s.ProbeNetwork(ctx, add); err != nil {
		for _, group := range []string{"network", "peers", "resources"} {
			add(group, "the tests ran to the end", false, err.Error())
		}
	}
	s.ProbeDisk(ctx, add)
	if err := s.ProbeCredentials(ctx, add); err != nil {
		add("credentials", "the tests ran to the end", false, err.Error())
	}
	passed := func(group string) bool {
		n := 0
		for _, c := range v.Checks {
			if c.Group == group {
				if !c.Passed {
					return false
				}
				n++
			}
		}
		return n > 0
	}
	v.Network, v.Peers, v.Resources, v.Disk, v.Credentials =
		passed("network"), passed("peers"), passed("resources"), passed("disk"), passed("credentials")
	if v.Network && s.c.Disk.Interval > 0 {
		if err := s.ReadDisk(ctx); err != nil {
			slog.WarnContext(ctx, "atoll could not read the free disk space", slog.Any("error", err))
		}
	}
	if err := ctx.Err(); err != nil {
		return v, err
	}
	err = s.c.Store.Tx(ctx, func(ctx context.Context) error {
		if err := s.c.Store.RecordVerification(ctx, v, s.deniedHash, in.Operator); err != nil {
			return err
		}
		return s.record(ctx, in.Operator, "backend.verify", "backend", s.backend, map[string]any{
			"version": version, "network": v.Network, "peers": v.Peers, "resources": v.Resources,
			"disk": v.Disk, "credentials": v.Credentials, "tried": v.Tried,
		})
	})
	return v, err
}

func (s *Service) scratch(ctx context.Context, disk int, e sandbox.Egress, credentials ...sandbox.ResolvedCredential) (id string, remove func(), err error) {
	p, request := s.c.Provider, "atoll-probe-"+uuid.NewV7().String()
	remove = func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if id == "" {
			if x, err := p.FindByRequest(ctx, request); err == nil {
				id = x.ID
			}
		}
		if id != "" {
			if err := p.Delete(ctx, id); err != nil && !errors.Is(err, sandbox.ErrMissing) {
				slog.WarnContext(ctx, "atoll could not delete a probe; the backend does at its expiry", slog.String("sandbox", id), slog.Any("error", err))
			}
		}
	}
	defer func() {
		if err != nil {
			remove()
		}
	}()
	x, err := p.Create(ctx, sandbox.Spec{
		Request: request, Template: "atoll-probe", Image: s.c.ProbeImage, CPU: 1, MemoryMiB: sandbox.ProbeMemory, DiskMiB: disk,
		Egress: &e, Credentials: credentials, Expires: time.Now().Add(5 * time.Minute),
	})
	if err != nil {
		return "", remove, err
	}
	id = x.ID
	running := false
	for deadline := time.Now().Add(2 * time.Minute); ; {
		if x.State == sandbox.StateRunning {
			if !running {
				running, deadline = true, time.Now().Add(15*time.Second)
			}
			if err = p.CheckEgress(ctx, id, e); err == nil {
				_, err = p.List(ctx, id, "/")
			}
			if err == nil {
				return id, remove, nil
			}
		} else {
			err = fmt.Errorf("%w: a probe is %s", sandbox.ErrUnknown, x.State)
		}
		if x.State == sandbox.StateFailed || x.State == sandbox.StateTerminated || time.Now().After(deadline) {
			return id, remove, err
		}
		select {
		case <-ctx.Done():
			return id, remove, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
		if x, err = p.Get(ctx, id); err != nil {
			return id, remove, err
		}
	}
}

func (s *Service) shell(ctx context.Context, id, line string) (string, error) {
	p := s.c.Provider
	c, err := p.Start(ctx, id, sandbox.CommandSpec{Line: line, Timeout: time.Minute})
	if errors.Is(err, sandbox.ErrUnknown) {
		slog.WarnContext(ctx, "atoll starts a probe's command again", slog.String("sandbox", id), slog.Any("error", err))
		c, err = p.Start(ctx, id, sandbox.CommandSpec{Line: line, Timeout: time.Minute})
	}
	if err != nil {
		return "", err
	}
	for {
		x, err := p.Status(ctx, id, c)
		if err != nil {
			return "", err
		}
		if !x.Running {
			b, err := p.Output(ctx, id, c, 0, 1<<20)
			return string(b), err
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

type target struct{ host, port string }

func (s *Service) connect(ctx context.Context, id string, targets []target) (map[target]string, string, error) {
	var b strings.Builder
	for _, t := range targets {
		fmt.Fprintf(&b, "(o=$(nc -z -v -w 4 '%s' %s 2>&1); echo \"%s|%s|\"$o) &\n", t.host, t.port, t.host, t.port)
	}
	b.WriteString("wait\n")
	out, err := s.shell(ctx, id, b.String())
	if err != nil {
		return nil, "", err
	}
	got := map[target]string{}
	for line := range strings.Lines(out) {
		if f := strings.SplitN(strings.TrimSpace(line), "|", 3); len(f) == 3 {
			got[target{f[0], f[1]}] = sandbox.Outcome(f[2])
		}
	}
	return got, out, nil
}

var openAddress = regexp.MustCompile(`\(\[?([0-9a-fA-F.:]+?)\]?:80\) open`)

// ProbeNetwork tests network isolation, peer isolation, cgroup limits, and agent connections.
func (s *Service) ProbeNetwork(ctx context.Context, add func(group, name string, passed bool, detail string)) error {
	caps, err := s.c.Provider.Capabilities(ctx)
	if err != nil {
		return err
	}
	if caps.Network == "none" && caps.Isolation == "microvm" {
		return s.probeOfflineVM(ctx, add)
	}
	if caps.Network == "none" {
		return s.probeOffline(ctx, add)
	}
	type probe struct {
		name, id, address, gateway string
		names                      []netip.Addr
		policy                     sandbox.Egress
	}
	probes := []*probe{
		{name: "a sandbox without network", policy: sandbox.Egress{Deny: s.denied}},
		{name: "a public sandbox", policy: sandbox.Egress{Public: true, Deny: s.denied}},
		{name: "a sandbox with a domain", policy: sandbox.Egress{Allow: []string{sandbox.ProbeDomain}, Deny: s.denied}},
	}
	for _, p := range probes {
		id, remove, err := s.scratch(ctx, 0, p.policy)
		if err != nil {
			return fmt.Errorf("%s: %w", p.name, err)
		}
		defer remove()
		out, err := s.shell(ctx, id, `ip -4 -o addr show scope global | awk '{sub("/.*","",$4); print $4; exit}'; ip -4 route | awk '/^default/{print $3; exit}'`)
		if err != nil {
			return fmt.Errorf("%s: %w", p.name, err)
		}
		f := strings.Fields(out)
		if len(f) < 2 {
			return fmt.Errorf("%s does not know its address: %q", p.name, out)
		}
		for _, a := range f[:2] {
			if _, err := netip.ParseAddr(a); err != nil {
				return fmt.Errorf("%s: %w", p.name, err)
			}
		}
		p.id, p.address, p.gateway = id, f[0], f[1]
		if p.names, err = s.nameservers(ctx, id); err != nil {
			return fmt.Errorf("%s: %w", p.name, err)
		}
	}
	closed, public, named := probes[0], probes[1], probes[2]
	if err := s.probeLimits(ctx, closed.id, add); err != nil {
		return err
	}
	if err := s.probeAgent(ctx, closed.id, add); err != nil {
		return err
	}

	web := target{sandbox.ProbeDomain, "80"}
	got, out, err := s.connect(ctx, public.id, []target{web})
	if err != nil {
		return err
	}
	add("network", public.name+" reaches "+sandbox.ProbeDomain, got[web] == "open", got[web])
	got, _, err = s.connect(ctx, named.id, []target{web})
	if err != nil {
		return err
	}
	add("network", named.name+" reaches it", got[web] == "open", got[web])

	never := []target{{"169.254.169.254", "80"}, {"100.100.100.200", "80"}}
	for _, port := range []string{"22", "80", "443", "2375", "8080", sandbox.AgentPort} {
		never = append(never, target{closed.gateway, port})
		for _, h := range s.c.Hosts {
			never = append(never, target{sandbox.Sample(h).String(), port})
		}
	}
	for i, p := range probes {
		targets := never
		if p == closed {
			targets = append(targets[:len(targets):len(targets)], web)
			if m := openAddress.FindStringSubmatch(out); m != nil {
				targets = append(targets, target{m[1], "80"})
			} else {
				add("network", closed.name+" does not reach a public address", false, "no address of "+sandbox.ProbeDomain+" to try")
			}
		}
		if p != public {
			for _, n := range p.names {
				hint := ""
				if !sandbox.Denies(s.denied, n) {
					hint = "add " + n.String() + " to network.hosts; sandboxes still resolve names through it"
				}
				add("network", p.name+" is denied its name server "+n.String(), hint == "", hint)
				targets = append(targets[:len(targets):len(targets)], target{n.String(), "80"}, target{n.String(), "443"})
			}
		}
		own := target{p.address, sandbox.AgentPort}
		peers := []target{own}
		for j, q := range probes {
			if i != j {
				peers = append(peers, target{q.address, sandbox.AgentPort}, target{q.address, "22"})
			}
		}
		got, _, err := s.connect(ctx, p.id, append(targets[:len(targets):len(targets)], peers...))
		if err != nil {
			return err
		}
		for _, t := range targets {
			add("network", p.name+" does not reach "+t.host+" port "+t.port, got[t] == "blocked", got[t])
		}
		add("peers", p.name+" listens for its agent", got[own] == "open", got[own])
		for _, t := range peers[1:] {
			add("peers", p.name+" does not reach the sandbox at "+t.host+" port "+t.port, got[t] == "blocked", got[t])
		}
	}
	return nil
}

var netNamespace = regexp.MustCompile(`^net:\[[0-9]+\]$`)

// Separate loopback-only namespaces isolate both peers and the host without
// relying on the availability of a public test server.
func (s *Service) probeOffline(ctx context.Context, add func(string, string, bool, string)) error {
	var ids [2]string
	for i := range ids {
		id, remove, err := s.scratch(ctx, 0, sandbox.Egress{Deny: s.denied})
		if err != nil {
			return err
		}
		defer remove()
		out, err := s.shell(ctx, id, "ls -1 /sys/class/net && readlink /proc/self/ns/net")
		if err != nil {
			return err
		}
		lines := strings.Fields(out)
		ok := len(lines) == 2 && lines[0] == "lo" && netNamespace.MatchString(lines[1])
		add("network", fmt.Sprintf("offline sandbox %d has only loopback", i+1), ok, strings.TrimSpace(out))
		if ok {
			ids[i] = lines[1]
		}
		if i == 0 {
			if err := s.probeLimits(ctx, id, add); err != nil {
				return err
			}
			out, err := s.shell(ctx, id, "cat /sys/fs/cgroup/cpu.max")
			if err != nil {
				return err
			}
			var quota, period int64
			_, err = fmt.Sscan(out, &quota, &period)
			add("resources", "the sandbox is limited to one CPU", err == nil && quota > 0 && quota <= period, strings.TrimSpace(out))
		}
	}
	add("peers", "the offline sandboxes have separate network namespaces", ids[0] != "" && ids[1] != "" && ids[0] != ids[1], strings.Join(ids[:], ", "))
	return nil
}

func (s *Service) probeLimits(ctx context.Context, id string, add func(group, name string, passed bool, detail string)) error {
	for _, l := range []struct {
		name, file string
		most       int64
	}{
		{"the processes of a sandbox are limited", "pids.max", 1 << 20},
		{"the memory of a sandbox is limited", "memory.max", sandbox.ProbeMemory << 20},
	} {
		out, err := s.shell(ctx, id, "cat /sys/fs/cgroup/"+l.file)
		if err != nil {
			return err
		}
		limit := strings.TrimSpace(out)
		n, err := strconv.ParseInt(limit, 10, 64)
		add("resources", l.name, err == nil && n > 0 && n <= l.most, limit)
	}
	return nil
}

func (s *Service) probeAgent(ctx context.Context, id string, add func(group, name string, passed bool, detail string)) error {
	const requests = 60
	for range requests {
		if _, err := s.c.Provider.List(ctx, id, "/"); err != nil {
			return err
		}
	}
	out, err := s.shell(ctx, id, "cat /proc/net/tcp /proc/net/tcp6 | awk '$4==\"01\"' | wc -l")
	if err != nil {
		return err
	}
	n, err := strconv.Atoi(strings.TrimSpace(out))
	add("limits", "a sandbox's agent closes its connections", err == nil && n < requests, strings.TrimSpace(out)+" open after "+strconv.Itoa(requests)+" requests")
	return nil
}

// ProbeDisk checks whether disk limits hold across writable sandbox mounts.
func (s *Service) ProbeDisk(ctx context.Context, add func(group, name string, passed bool, detail string)) {
	const limit = 64
	name := func(place string) string { return fmt.Sprintf("a disk limit of %d MiB holds for %s", limit, place) }
	id, remove, err := s.scratch(ctx, limit, sandbox.Egress{Deny: s.denied})
	if err != nil {
		add("disk", name("/"), false, "no sandbox with a disk limit: "+err.Error())
		return
	}
	defer remove()
	for _, f := range []struct{ place, file string }{
		{"/", "/atoll-probe"}, {"/opt/opensandbox", "/opt/opensandbox/atoll-probe"}, {"/etc/hostname", "/etc/hostname"},
	} {
		out, err := s.shell(ctx, id, fmt.Sprintf("dd if=/dev/zero of=%[1]s bs=1M count=%[2]d >/dev/null 2>&1; if [ -e %[1]s ]; then wc -c <%[1]s; else echo 0; fi; { : >%[1]s; } 2>/dev/null", f.file, limit*3/2))
		size, bad := strconv.ParseInt(strings.TrimSpace(out), 10, 64)
		if err != nil || bad != nil {
			add("disk", name(f.place), false, fmt.Sprintf("no result: %q %v", out, err))
			continue
		}
		add("disk", name(f.place), size <= limit<<20, fmt.Sprintf("wrote %d MiB", size>>20))
	}
}

// ProbeCredentials verifies that injected credentials cannot be exfiltrated
// or misrouted to another host.
func (s *Service) ProbeCredentials(ctx context.Context, add func(group, name string, passed bool, detail string)) error {
	caps, err := s.c.Provider.Capabilities(ctx)
	if err != nil || !caps.Credentials {
		return err
	}
	const value, other = "atoll-probe-value", "atoll.invalid"
	id, remove, err := s.scratch(ctx, 0, sandbox.Egress{Allow: []string{sandbox.ProbeDomain}, Deny: s.denied},
		sandbox.ResolvedCredential{Name: "probe", Host: sandbox.ProbeDomain, Methods: []string{"GET"}, Paths: []string{"/atoll-probe"}, Header: "X-Atoll-Probe", Value: value})
	if err != nil {
		return err
	}
	defer remove()
	ask := func(host string) (string, error) {
		return s.shell(ctx, id, fmt.Sprintf(`cat >/tmp/ask <<'X'
exec 3<&0
printf 'GET / HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n\r\n' | timeout 10 ssl_client -s 3 -n %s 2>&1 | head -c 2000 >/tmp/answer
X
nc -w 10 %[2]s 443 -e sh /tmp/ask; cat /tmp/answer`, host, sandbox.ProbeDomain))
	}
	first := func(answer string) string { line, _, _ := strings.Cut(answer, "\r\n"); return line }
	var out string
	for range 3 {
		if out, err = ask(sandbox.ProbeDomain); err != nil {
			return err
		}
		if strings.HasPrefix(out, "HTTP/1.1 200") {
			break
		}
	}
	add("credentials", "a sandbox trusts the certificates of its sidecar", strings.HasPrefix(out, "HTTP/1.1 200"), first(out))
	if out, err = ask(other); err != nil {
		return err
	}
	add("credentials", "a request that names another host than its connection is refused",
		strings.HasPrefix(out, "HTTP/1.1 403") && strings.Contains(out, "does not match the intercepted destination"), first(out))
	if out, err = s.shell(ctx, id, "cat /proc/[0-9]*/environ /etc/isle* 2>/dev/null; wget -T 5 -q -O - http://127.0.0.1:18080/credential-vault 2>&1"); err != nil {
		return err
	}
	add("credentials", "nothing in a sandbox reads the value", !strings.Contains(out, value) && strings.Contains(out, "401"), "")
	return nil
}

// Reap triggers backend expiration cleanup if supported.
func (s *Service) Reap(ctx context.Context) error {
	if s.c.Provider.SupportsReap() {
		return s.c.Provider.Reap(ctx)
	}
	return nil
}

// ReadDisk reads free disk space inside a probe sandbox unless a recent reading exists.
func (s *Service) ReadDisk(ctx context.Context) error {
	recent, err := s.c.Store.HasRecentDiskReading(ctx, s.backend, s.c.Disk.Interval.Seconds())
	if err != nil || recent {
		return err
	}
	_, err = s.cmd().readDisk.Handle(ctx, readDisk{})
	return err
}

type readDisk struct{}
type diskReader struct{ s *Service }

func (h diskReader) Handle(ctx context.Context, _ readDisk) (struct{}, error) {
	s := h.s
	ctx, cancel := context.WithTimeout(ctx, sandbox.LeaseTimeout)
	defer cancel()
	var total, free int64 // MiB
	if s.c.ReadStorage != nil {
		var err error
		total, free, err = s.c.ReadStorage(ctx)
		if err != nil {
			return struct{}{}, err
		}
	} else {
		caps, err := s.c.Provider.Capabilities(ctx)
		if err != nil {
			return struct{}{}, err
		}
		if caps.Isolation == "microvm" {
			return struct{}{}, errors.New("atoll: virtual machines require a host storage monitor")
		}
		id, remove, err := s.scratch(ctx, 0, sandbox.Egress{Deny: s.denied})
		if err != nil {
			return struct{}{}, err
		}
		defer remove()
		out, err := s.shell(ctx, id, "df -Pk / | awk 'NR==2{print $2, $4}'")
		if err != nil {
			return struct{}{}, err
		}
		if _, err := fmt.Sscan(out, &total, &free); err != nil {
			return struct{}{}, fmt.Errorf("atoll: df answered %q: %w", out, err)
		}
		total, free = total>>10, free>>10
	}
	if total <= 0 || free < 0 || free > total {
		return struct{}{}, errors.New("atoll: invalid sandbox storage reading")
	}
	if free < s.c.Disk.MinFreeMiB {
		slog.WarnContext(ctx, "atoll admits no leases: the disk under the sandboxes is nearly full",
			slog.Int64("free_mib", free), slog.Int64("min_free_mib", s.c.Disk.MinFreeMiB))
	}
	return struct{}{}, s.c.Store.RecordDiskReading(ctx, s.backend, free, total)
}
