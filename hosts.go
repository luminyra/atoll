package atoll

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"

	"github.com/luminyra/isle"
)

// documentation are the addresses that examples use and no machine has.
var documentation = [...]netip.Prefix{
	netip.MustParsePrefix("192.0.2.0/24"), netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("2001:db8::/32"), netip.MustParsePrefix("3fff::/20"),
}

// within reports whether one of the networks holds all of p.
func within(networks []netip.Prefix, p netip.Prefix) bool {
	for _, n := range networks {
		if n.Bits() <= p.Bits() && n.Contains(p.Addr()) {
			return true
		}
	}
	return false
}

// CheckHosts returns an error for a Config.Hosts that cannot be the addresses
// of a machine. Nothing else would tell: a connection to an address that
// nobody has times out, just like one that the policy stops.
func CheckHosts(hosts []netip.Prefix, noPublicAddress bool) error {
	bad := func(text string) error { return refuse(isle.ErrInvalid, text) }
	if len(hosts) == 0 {
		return bad("name the addresses of the sandboxes' machine")
	}
	public := false
	for _, h := range hosts {
		if !h.IsValid() {
			return bad("an address of the sandboxes' machine is invalid")
		}
		if within(documentation[:], h) {
			return bad(h.String() + " is an address of examples, which no machine has; name those of the sandboxes' machine")
		}
		public = public || !within(isle.Internal(), h)
	}
	if !public && !noPublicAddress {
		return bad("none of the addresses is public; add the machine's public ones, or set network.no_public_address if nothing on the Internet leads to it")
	}
	return nil
}

// ownAddresses are the addresses of this machine.
var ownAddresses = net.InterfaceAddrs

// undenied returns the addresses of this machine that sandboxes may reach.
func (s *Service) undenied() ([]netip.Addr, error) {
	list, err := ownAddresses()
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
			if ip = ip.Unmap(); !s.denies(ip) {
				out = append(out, ip)
			}
		}
	}
	return out, nil
}

// denies reports whether every sandbox is denied an address.
func (s *Service) denies(a netip.Addr) bool {
	a = a.WithZone("")
	return within(s.denied, netip.PrefixFrom(a, a.BitLen()))
}

// nameservers returns those of a sandbox that are not in the sandbox itself.
// OpenSandbox lets every sandbox connect to them, on every port, unless they
// are among the denied networks; its own lookups pass even then.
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
