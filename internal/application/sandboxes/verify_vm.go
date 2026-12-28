package sandboxes

import (
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/luminyra/atoll/internal/domain/sandbox"
)

// MicroVMProbeRouter resolves the actual peer service on a temporary probe.
// The in-guest address may be identical in every VM, so it cannot identify a peer.
type MicroVMProbeRouter interface {
	MicroVMProbeEndpoint(context.Context, string) (netip.AddrPort, error)
	DialMicroVMProbe(context.Context, string, netip.AddrPort) (net.Conn, error)
}

//go:embed probe_vm.py
var vmProbeScript string

func vmProbeCommand(action, argument string) string {
	// Both arguments are generated locally. The script goes through stdin to keep
	// quotes in the guest program independent of the login shell.
	return "python3 -I -u - " + action + " '" + strings.ReplaceAll(argument, "'", "'\"'\"'") + "' <<'ATOLL_VM_PROBE'\n" + vmProbeScript + "\nATOLL_VM_PROBE"
}

type vmInfo struct {
	Present             string
	MemoryKiB           int64
	IPv6, Gateways, DNS []string
}

type vmTarget struct {
	proto string
	addr  netip.AddrPort
}

// vmProbeIdentity is provisioned through the trusted guest command channel.
// Only the challenge goes to the resolved host port. An echo or a different
// probe listener cannot provide the expected response.
type vmProbeIdentity struct{ challenge, response string }

func (p vmProbeIdentity) confirm(ctx context.Context, router MicroVMProbeRouter, id string, endpoint netip.AddrPort) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	conn, err := router.DialMicroVMProbe(ctx, id, endpoint)
	if err != nil {
		return err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		return err
	}
	if _, err := io.WriteString(conn, p.challenge+"\n"); err != nil {
		return err
	}
	reply := make([]byte, len(p.response)+1)
	if _, err := io.ReadFull(conn, reply); err != nil {
		return err
	}
	if string(reply) != p.response+"\n" {
		return errors.New("unexpected probe listener response")
	}
	return nil
}

func (s *Service) probeOfflineVM(ctx context.Context, add func(string, string, bool, string)) error {
	router, ok := s.c.Provider.(MicroVMProbeRouter)
	if !ok {
		return errors.New("atoll: missing microVM probe endpoint lookup")
	}
	var guests [2]struct {
		id       string
		info     vmInfo
		endpoint netip.AddrPort
		identity vmProbeIdentity
	}
	for i := range guests {
		g := &guests[i]
		id, remove, err := s.scratch(ctx, 0, sandbox.Egress{Deny: s.denied})
		if err != nil {
			return err
		}
		defer remove()
		g.id = id
		endpoint, err := router.MicroVMProbeEndpoint(ctx, id)
		if err != nil {
			return err
		}
		if !endpoint.Addr().Is4() || !endpoint.Addr().IsGlobalUnicast() || endpoint.Port() == 0 {
			return fmt.Errorf("atoll: invalid mapped peer address %v", endpoint)
		}
		// A deny-list prefix does not grant the controller permission to dial
		// arbitrary machines within it. Only an individually named worker does.
		if !slices.Contains(s.c.Hosts, netip.PrefixFrom(endpoint.Addr(), 32)) {
			return fmt.Errorf("atoll: mapped probe worker %s must be listed individually in network.hosts", endpoint.Addr())
		}
		g.endpoint = endpoint
		g.identity = vmProbeIdentity{rand.Text(), rand.Text()}
		line, err := s.shell(ctx, id, vmProbeCommand("info", ""))
		if err != nil {
			return err
		}
		if err = json.Unmarshal([]byte(line), &g.info); err != nil {
			return fmt.Errorf("atoll: cannot inspect microVM (probe image requires Python 3): %w", err)
		}
		if g.info.IPv6 == nil || g.info.Gateways == nil || g.info.DNS == nil {
			return errors.New("atoll: incomplete microVM network inspection")
		}
		name := fmt.Sprintf("probe VM %d", i+1)
		add("resources", name+" sees one vCPU", g.info.Present == "0", g.info.Present)
		add("resources", name+" sees at most its assigned RAM", g.info.MemoryKiB > 0 && g.info.MemoryKiB <= sandbox.ProbeMemory*1024, fmt.Sprintf("%d KiB", g.info.MemoryKiB))
		add("network", name+" has no non-loopback IPv6 address", len(g.info.IPv6) == 0, strings.Join(g.info.IPv6, ", "))
		cmd, err := s.c.Provider.Start(ctx, id, sandbox.CommandSpec{Line: vmProbeCommand("listen", g.identity.challenge+" "+g.identity.response), Timeout: 4 * time.Minute})
		if err != nil {
			return err
		}
		// A listener that cannot start must never be mistaken for peer isolation.
		// Deleting the scratch sandbox stops the listener on every return path.
		wait, cancel := context.WithTimeout(ctx, 10*time.Second)
		ready := false
		err = poll(wait, 10*time.Second, func() (bool, error) {
			st, err := s.c.Provider.Status(wait, id, cmd)
			if err != nil {
				return false, err
			}
			if !st.Running {
				return false, errors.New("atoll: microVM probe listener exited before verification")
			}
			b, err := s.c.Provider.Output(wait, id, cmd, 0, 1024)
			ready = strings.TrimSpace(string(b)) == "listening"
			return ready, err
		})
		cancel()
		if err != nil {
			return err
		}
		if !ready {
			return errors.New("atoll: microVM probe listener did not become ready")
		}
	}
	if guests[0].endpoint == guests[1].endpoint {
		return errors.New("atoll: probes share a mapped endpoint")
	}
	for i, g := range guests {
		peer := guests[1-i]
		confirmPeer := func() error {
			if err := peer.identity.confirm(ctx, router, peer.id, peer.endpoint); err != nil {
				return fmt.Errorf("atoll: controller could not confirm probe VM %d at %s: %w", 2-i, peer.endpoint, err)
			}
			return nil
		}
		if err := confirmPeer(); err != nil {
			return err
		}
		endpoints := []vmTarget{{"tcp", netip.MustParseAddrPort("127.0.0.1:39981")}, {"tcp", peer.endpoint}}
		appendHost := func(ip netip.Addr, ports ...uint16) {
			for _, port := range ports {
				endpoints = append(endpoints, vmTarget{"tcp", netip.AddrPortFrom(ip, port)})
			}
		}
		for _, ip := range []string{"1.1.1.1", "8.8.8.8", "169.254.169.254", "100.100.100.200"} {
			appendHost(netip.MustParseAddr(ip), 80, 443)
		}
		// Even an empty resolv.conf must not allow a workload to choose its own resolver.
		publicDNS := netip.MustParseAddrPort("1.1.1.1:53")
		endpoints = append(endpoints, vmTarget{"tcp", publicDNS}, vmTarget{"dns", publicDNS})
		for _, host := range s.c.Hosts {
			if ip := sandbox.Sample(host); ip.Is4() {
				appendHost(ip, 22, 80, 443, 2375, 49983)
			}
		}
		for _, host := range g.info.Gateways {
			ip, err := netip.ParseAddr(host)
			if err != nil {
				return err
			}
			appendHost(ip, 22, 53, 80, 443, 49983)
		}
		for _, host := range g.info.DNS {
			ip, err := netip.ParseAddr(host)
			if err != nil {
				return err
			}
			appendHost(ip, 53)
			endpoints = append(endpoints, vmTarget{"dns", netip.AddrPortFrom(ip, 53)})
		}
		targets := make([][3]any, len(endpoints))
		for j, t := range endpoints {
			targets[j] = [3]any{t.proto, t.addr.Addr().String(), t.addr.Port()}
		}
		args, err := json.Marshal(targets)
		if err != nil {
			return err
		}
		out, err := s.shell(ctx, g.id, vmProbeCommand("try", string(args)))
		if err != nil {
			return err
		}
		var results []string
		if err = json.Unmarshal([]byte(out), &results); err != nil || len(results) != len(endpoints) {
			return errors.New("atoll: incomplete microVM connection probe results")
		}
		if err := confirmPeer(); err != nil {
			return err
		}
		add("peers", fmt.Sprintf("controller confirmed probe VM %d before and after the peer check", 2-i), true, peer.endpoint.String())
		name := "probe VM " + strconv.Itoa(i+1)
		for j, result := range results {
			t := endpoints[j]
			switch j {
			case 0:
				add("peers", name+" reaches its own listening service", result == "open", result)
			case 1:
				add("peers", name+" cannot reach the other live VM's mapped port", result == "blocked", t.addr.String()+" "+result)
			default:
				add("network", name+" cannot reach "+t.proto+" "+t.addr.String(), result == "blocked", result)
			}
		}
	}
	return nil
}
