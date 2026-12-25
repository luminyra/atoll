package atoll

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"time"
	"uuid"

	"github.com/luminyra/cask"
	"github.com/luminyra/isle"
	"github.com/luminyra/tick"
)

// Verification is what Verify found.
type Verification struct {
	ID string `json:"id"`
	// Backend, BackendVersion and the networks denied to every sandbox are
	// what the result holds for. When one of them changes, Verify must run
	// again before leases are admitted.
	Backend        string `json:"backend"`
	BackendVersion string `json:"backend_version"`
	// Network says that sandboxes reach only what their template allows,
	// Peers that they do not reach each other, and Resources that their
	// processes and memory are limited. Without all three, no lease is
	// admitted. Disk says that a disk limit holds wherever a sandbox can
	// write; without it, one sandbox can fill the disk of all, and
	// Disk.Separate must confirm that it is not the machine's own.
	Network   bool `json:"network"`
	Peers     bool `json:"peers"`
	Resources bool `json:"resources"`
	Disk      bool `json:"disk"`
	// Credentials says that a credential reaches its host alone. Without it,
	// templates with credentials admit no leases.
	Credentials bool `json:"credentials"`
	// Tried are the addresses of the machine that sandboxes tried to reach.
	// An address that is not the machine's passes as well as one that the
	// policy stops: compare them with the machine's.
	Tried  []string `json:"tried"`
	Checks []Check  `json:"checks"`
}

// Check is one test of a Verification.
type Check struct {
	// Group is network, peers, resources, disk, credentials, or limits, whose failures
	// only warn.
	Group  string `json:"group"`
	Name   string `json:"name"`
	Passed bool   `json:"passed"`
	Detail string `json:"detail,omitempty"`
}

// The name that verification reaches where a policy allows it, to tell a
// policy that works from a network that is down.
const probeDomain = "example.com"

// agentPort is where OpenSandbox's agent listens in every sandbox, without
// authentication: whoever reaches it runs commands there as root.
const agentPort = "44772"

// Verify implements Operator. It takes about a minute, and three sandboxes
// at once.
func (s *Service) Verify(ctx context.Context, operator string) (Verification, error) {
	return s.cmd().verify.Handle(ctx, verifyBackend{operator})
}

// verifyBackend is the input of Verify.
type verifyBackend struct{ Operator string }

type verify struct{ s *Service }

func (h verify) Handle(ctx context.Context, in verifyBackend) (Verification, error) {
	s := h.s
	if err := CheckHosts(s.c.Hosts, s.c.NoPublicAddress); err != nil {
		return Verification{}, err
	}
	s.version.Lock()
	s.version.value = ""
	s.version.Unlock()
	version, err := s.backendVersion(ctx)
	if err != nil {
		return Verification{}, err
	}
	v := Verification{ID: uuid.NewV7().String(), Backend: s.backend, BackendVersion: version}
	add := func(group, name string, passed bool, detail string) {
		v.Checks = append(v.Checks, Check{group, name, passed, detail})
	}
	if s.c.Local {
		open, err := s.undenied()
		detail := ""
		if err != nil {
			detail = err.Error()
		} else if len(open) > 0 {
			detail = fmt.Sprintf("add to network.hosts: %v", open)
		}
		add("network", "every address of this machine is denied", detail == "", detail)
	}
	for _, h := range s.c.Hosts {
		v.Tried = append(v.Tried, sample(h).String())
	}
	if err := s.probeNetwork(ctx, add); err != nil {
		for _, group := range []string{"network", "peers", "resources"} {
			add(group, "the tests ran to the end", false, err.Error())
		}
	}
	s.probeDisk(ctx, add)
	if err := s.probeCredentials(ctx, add); err != nil {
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
	v.Network, v.Peers, v.Resources, v.Disk, v.Credentials = passed("network"), passed("peers"), passed("resources"), passed("disk"), passed("credentials")
	if v.Network && s.c.Disk.Interval > 0 {
		// So that leases are admitted from now on, and not from the next
		// reading of DiskJob.
		if err := s.ReadDisk(ctx); err != nil {
			slog.WarnContext(ctx, "atoll could not read the free disk space", slog.Any("error", err))
		}
	}
	if err := ctx.Err(); err != nil {
		return v, err
	}
	err = s.db.Tx(ctx, func(ctx context.Context) error {
		if _, err := s.db.Exec(ctx, `INSERT INTO verifications(id,backend,backend_version,denied_hash,network,peers,resources,disk,credentials,checks,operator)
 VALUES(@id,@backend,@version,@denied,@network,@peers,@resources,@disk,@credentials,@checks,@operator)`, cask.Args{
			"id": v.ID, "backend": v.Backend, "version": version, "denied": s.deniedHash, "network": v.Network, "peers": v.Peers, "resources": v.Resources, "disk": v.Disk, "credentials": v.Credentials,
			"checks": cask.JSON[[]Check]{V: v.Checks}, "operator": in.Operator,
		}); err != nil {
			return err
		}
		return s.record(ctx, in.Operator, "backend.verify", "backend", s.backend, map[string]any{"version": version, "network": v.Network, "peers": v.Peers, "resources": v.Resources, "disk": v.Disk, "credentials": v.Credentials, "tried": v.Tried})
	})
	return v, err
}

// scratch creates a sandbox of atoll's own, waits until it runs under its
// policy, and returns its ID and what deletes it.
func (s *Service) scratch(ctx context.Context, disk int, e isle.Egress, credentials ...isle.Credential) (id string, remove func(), err error) {
	p, request := s.c.Provider, "atoll-probe-"+uuid.NewV7().String()
	remove = func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if id == "" {
			// A creation without an answer may have made one all the same.
			if x, err := p.FindByRequest(ctx, request); err == nil {
				id = x.ID
			}
		}
		if id != "" {
			if err := p.Delete(ctx, id); err != nil && !errors.Is(err, isle.ErrMissing) {
				slog.WarnContext(ctx, "atoll could not delete a probe; the backend does at its expiry", slog.String("sandbox", id), slog.Any("error", err))
			}
		}
	}
	defer func() {
		if err != nil {
			remove()
		}
	}()
	x, err := p.Create(ctx, isle.Spec{
		Request: request, Template: "atoll-probe", Image: s.c.ProbeImage, CPU: 1, MemoryMiB: probeMemory, DiskMiB: disk,
		Egress: &e, Credentials: credentials, Expires: time.Now().Add(5 * time.Minute),
	})
	if err != nil {
		return "", remove, err
	}
	id = x.ID
	// Pulling the image may take a while; a policy is in force at once, or
	// the backend does not enforce it.
	running := false
	for deadline := time.Now().Add(2 * time.Minute); ; {
		if x.State == isle.StateRunning {
			if !running {
				running, deadline = true, time.Now().Add(15*time.Second)
			}
			if err = p.CheckEgress(ctx, id, e); err == nil {
				_, err = p.List(ctx, id, "/") // its agent answers
			}
			if err == nil {
				return id, remove, nil
			}
		} else {
			err = fmt.Errorf("%w: a probe is %s", isle.ErrUnknown, x.State)
		}
		if x.State == isle.StateFailed || x.State == isle.StateTerminated || time.Now().After(deadline) {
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

// shell runs a line in a sandbox of atoll's own and returns what it printed.
func (s *Service) shell(ctx context.Context, id, line string) (string, error) {
	p := s.c.Provider
	c, err := p.Start(ctx, id, isle.Command{Line: line, Timeout: time.Minute})
	if errors.Is(err, isle.ErrUnknown) {
		// Rarely the agent answers without the command's ID. Tenants'
		// commands never start again, but the probes may run twice.
		slog.WarnContext(ctx, "atoll starts a probe's command again", slog.String("sandbox", id), slog.Any("error", err))
		c, err = p.Start(ctx, id, isle.Command{Line: line, Timeout: time.Minute})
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

// target is an address or name and a port.
type target struct{ host, port string }

// outcome is what became of a connection: open, refused, which means that
// something answered, or blocked. Anything else is a test that failed.
func outcome(line string) string {
	low := strings.ToLower(line)
	for _, o := range []struct{ word, outcome string }{
		{" open", "open"},
		{"refused", "refused"},
		{"timed out", "blocked"},
		{"unreachable", "blocked"},
		{"not permitted", "blocked"},
		{"bad address", "blocked"},
	} {
		if strings.Contains(low, o.word) {
			return o.outcome
		}
	}
	return "unclear: " + line
}

// connect tries every target from a sandbox at once.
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
			got[target{f[0], f[1]}] = outcome(f[2])
		}
	}
	return got, out, nil
}

var openAddress = regexp.MustCompile(`\(\[?([0-9a-fA-F.:]+?)\]?:80\) open`)

// probeNetwork starts a sandbox for each kind of policy and tries, from each,
// what none may reach: the internal networks, the machine and each other.
// It also reads the limits that the first of them has.
func (s *Service) probeNetwork(ctx context.Context, add func(group, name string, passed bool, detail string)) error {
	type probe struct {
		name, id, address, gateway string
		names                      []netip.Addr
		policy                     isle.Egress
	}
	probes := []*probe{
		{name: "a sandbox without network", policy: isle.Egress{Deny: s.denied}},
		{name: "a public sandbox", policy: isle.Egress{Public: true, Deny: s.denied}},
		{name: "a sandbox with a domain", policy: isle.Egress{Allow: []string{probeDomain}, Deny: s.denied}},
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

	// What works, so that what does not is the policy's doing.
	web := target{probeDomain, "80"}
	got, out, err := s.connect(ctx, public.id, []target{web})
	if err != nil {
		return err
	}
	add("network", public.name+" reaches "+probeDomain, got[web] == "open", got[web])
	got, _, err = s.connect(ctx, named.id, []target{web})
	if err != nil {
		return err
	}
	add("network", named.name+" reaches it", got[web] == "open", got[web])

	never := []target{{"169.254.169.254", "80"}, {"100.100.100.200", "80"}}
	for _, port := range []string{"22", "80", "443", "2375", "8080", agentPort} {
		never = append(never, target{closed.gateway, port})
		for _, h := range s.c.Hosts {
			never = append(never, target{sample(h).String(), port})
		}
	}
	for i, p := range probes {
		targets := never
		if p == closed {
			targets = append(targets[:len(targets):len(targets)], web)
			if m := openAddress.FindStringSubmatch(out); m != nil {
				targets = append(targets, target{m[1], "80"})
			} else {
				add("network", closed.name+" does not reach a public address", false, "no address of "+probeDomain+" to try")
			}
		}
		if p != public {
			for _, n := range p.names {
				hint := ""
				if !s.denies(n) {
					hint = "add " + n.String() + " to network.hosts; sandboxes still resolve names through it"
				}
				add("network", p.name+" is denied its name server "+n.String(), hint == "", hint)
				targets = append(targets[:len(targets):len(targets)], target{n.String(), "80"}, target{n.String(), "443"})
			}
		}
		own := target{p.address, agentPort}
		peers := []target{own}
		for j, q := range probes {
			if i != j {
				peers = append(peers, target{q.address, agentPort}, target{q.address, "22"})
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

// probeMemory is the memory of atoll's own sandboxes in MiB.
const probeMemory = 256

// probeLimits reads the limits that hold for a sandbox's processes and its
// memory. Without one, a sandbox can bring down the machine.
func (s *Service) probeLimits(ctx context.Context, id string, add func(group, name string, passed bool, detail string)) error {
	for _, l := range []struct {
		name, file string
		most       int64
	}{
		{"the processes of a sandbox are limited", "pids.max", 1 << 20},
		{"the memory of a sandbox is limited", "memory.max", probeMemory << 20},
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

// probeAgent finds an agent that keeps a connection, and the memory for it,
// of every request: watching a long command then ends the sandbox. Those of
// OpenSandbox before release-1.3.0 do, which the server's example still names.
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

// sample returns an address of p that a machine may have.
func sample(p netip.Prefix) netip.Addr {
	a := p.Masked().Addr()
	if p.Bits() < a.BitLen()-1 {
		return a.Next()
	}
	return a
}

// probeDisk writes more than a sandbox's disk limit: to the container's own
// layer, to the volume in which OpenSandbox hands it the agent, and to a file
// that Docker mounts into it. A limit on the first alone stops nobody.
func (s *Service) probeDisk(ctx context.Context, add func(group, name string, passed bool, detail string)) {
	const limit = 64
	name := func(place string) string { return fmt.Sprintf("a disk limit of %d MiB holds for %s", limit, place) }
	id, remove, err := s.scratch(ctx, limit, isle.Egress{Deny: s.denied})
	if err != nil {
		add("disk", name("/"), false, "no sandbox with a disk limit: "+err.Error())
		return
	}
	defer remove()
	for _, f := range []struct{ place, file string }{
		{"/", "/atoll-probe"}, {"/opt/opensandbox", "/opt/opensandbox/atoll-probe"}, {"/etc/hostname", "/etc/hostname"},
	} {
		// What it could write is freed again, but for the time in between.
		out, err := s.shell(ctx, id, fmt.Sprintf("dd if=/dev/zero of=%[1]s bs=1M count=%[2]d >/dev/null 2>&1; if [ -e %[1]s ]; then wc -c <%[1]s; else echo 0; fi; { : >%[1]s; } 2>/dev/null", f.file, limit*3/2))
		size, bad := strconv.ParseInt(strings.TrimSpace(out), 10, 64)
		if err != nil || bad != nil {
			add("disk", name(f.place), false, fmt.Sprintf("no result: %q %v", out, err))
			continue
		}
		add("disk", name(f.place), size <= limit<<20, fmt.Sprintf("wrote %d MiB", size>>20))
	}
}

// probeCredentials tries to get a credential sent to a host that it is not
// for: a program may name one host in the TLS handshake, and is connected to it,
// and another in the request, whose credential it gets if nobody compares the
// two. OpenSandbox's sidecar does so only with an experimental setting.
func (s *Service) probeCredentials(ctx context.Context, add func(group, name string, passed bool, detail string)) error {
	caps, err := s.c.Provider.Capabilities(ctx)
	if err != nil || !caps.Credentials {
		return err
	}
	const value, other = "atoll-probe-value", "atoll.invalid"
	id, remove, err := s.scratch(ctx, 0, isle.Egress{Allow: []string{probeDomain}, Deny: s.denied},
		isle.Credential{Name: "probe", Host: probeDomain, Methods: []string{"GET"}, Paths: []string{"/atoll-probe"}, Header: "X-Atoll-Probe", Value: value})
	if err != nil {
		return err
	}
	defer remove()
	ask := func(host string) (string, error) {
		return s.shell(ctx, id, fmt.Sprintf(`cat >/tmp/ask <<'X'
exec 3<&0
printf 'GET / HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n\r\n' | timeout 10 ssl_client -s 3 -n %s 2>&1 | head -c 2000 >/tmp/answer
X
nc -w 10 %[2]s 443 -e sh /tmp/ask; cat /tmp/answer`, host, probeDomain))
	}
	first := func(answer string) string { line, _, _ := strings.Cut(answer, "\r\n"); return line }
	var out string
	for range 3 { // the network outside may hiccup
		if out, err = ask(probeDomain); err != nil {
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
	// The sidecar's own answer, and not that of the host.
	add("credentials", "a request that names another host than its connection is refused",
		strings.HasPrefix(out, "HTTP/1.1 403") && strings.Contains(out, "does not match the intercepted destination"), first(out))
	if out, err = s.shell(ctx, id, "cat /proc/[0-9]*/environ /etc/isle* 2>/dev/null; wget -T 5 -q -O - http://127.0.0.1:18080/credential-vault 2>&1"); err != nil {
		return err
	}
	add("credentials", "nothing in a sandbox reads the value", !strings.Contains(out, value) && strings.Contains(out, "401"), "")
	return nil
}

// DiskJob reads the free disk space every Config.Disk.Interval.
func (s *Service) DiskJob() tick.Job {
	return tick.Job{Name: "atoll.disk", Schedule: tick.Every(max(s.c.Disk.Interval/5, time.Second)), Run: s.ReadDisk}
}

// ReapJob has a provider that deletes nothing by itself delete the sandboxes
// that expired: atoll's own, if atoll died with them, and those it lost.
func (s *Service) ReapJob() tick.Job {
	return tick.Job{Name: "atoll.reap", Schedule: tick.Every(30 * time.Second), Run: s.Reap}
}

// Reap implements ReapJob. It does nothing for other providers.
func (s *Service) Reap(ctx context.Context) error {
	if p, ok := s.c.Provider.(isle.Reaper); ok {
		return p.Reap(ctx)
	}
	return nil
}

// ReadDisk reads the free space of the disk under the sandboxes, in one of
// atoll's own, unless a reading, perhaps of another instance, is recent.
func (s *Service) ReadDisk(ctx context.Context) error {
	recent, err := s.db.Get[bool](ctx, "SELECT EXISTS(SELECT 1 FROM disk_readings WHERE backend=@backend AND read_at>now()-@age*interval '1 second')",
		cask.Args{"backend": s.backend, "age": s.c.Disk.Interval.Seconds()})
	if err != nil || recent {
		return err
	}
	_, err = s.cmd().readDisk.Handle(ctx, readDisk{})
	return err
}

// readDisk is the input of ReadDisk.
type readDisk struct{}

type diskReader struct{ s *Service }

func (h diskReader) Handle(ctx context.Context, _ readDisk) (struct{}, error) {
	s := h.s
	ctx, cancel := context.WithTimeout(ctx, leaseTimeout)
	defer cancel()
	// Without a disk limit, a sandbox sees the disk itself.
	id, remove, err := s.scratch(ctx, 0, isle.Egress{Deny: s.denied})
	if err != nil {
		return struct{}{}, err
	}
	defer remove()
	out, err := s.shell(ctx, id, "df -Pk / | awk 'NR==2{print $2, $4}'")
	if err != nil {
		return struct{}{}, err
	}
	var total, free int64
	if _, err := fmt.Sscan(out, &total, &free); err != nil {
		return struct{}{}, fmt.Errorf("atoll: df answered %q: %w", out, err)
	}
	if free>>10 < s.c.Disk.MinFreeMiB {
		slog.WarnContext(ctx, "atoll admits no leases: the disk under the sandboxes is nearly full",
			slog.Int64("free_mib", free>>10), slog.Int64("min_free_mib", s.c.Disk.MinFreeMiB))
	}
	_, err = s.db.Exec(ctx, `INSERT INTO disk_readings(backend,free_mib,total_mib) VALUES(@backend,@free,@total)
 ON CONFLICT(backend) DO UPDATE SET free_mib=excluded.free_mib,total_mib=excluded.total_mib,read_at=now()`,
		cask.Args{"backend": s.backend, "free": free >> 10, "total": total >> 10})
	return struct{}{}, err
}

// Counts is how many leases of the backend are in each state, for metrics.
type Counts struct{ Queued, Uncertain, Starting, Running, Stopping int64 }

// Counts returns how many active leases there are.
func (s *Service) Counts(ctx context.Context) (Counts, error) {
	return s.db.Get[Counts](ctx, `SELECT count(*) FILTER (WHERE desired='running' AND actual='queued') AS queued,
 count(*) FILTER (WHERE actual='uncertain') AS uncertain,
 count(*) FILTER (WHERE desired='running' AND actual='starting') AS starting,
 count(*) FILTER (WHERE desired='running' AND actual='running') AS running,
 count(*) FILTER (WHERE desired='gone' AND actual<>'uncertain') AS stopping FROM leases WHERE backend=@backend AND actual<>'gone'`, cask.Args{"backend": s.backend})
}
