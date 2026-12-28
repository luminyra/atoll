package sandbox

import (
	"crypto/sha256"
	"encoding/hex"
	"net/netip"
	"slices"
)

var internalNetworks = [...]string{
	"0.0.0.0/8",       // this network
	"10.0.0.0/8",      // private
	"100.64.0.0/10",   // shared: carriers, Tailscale, a metadata service
	"127.0.0.0/8",     // loopback
	"169.254.0.0/16",  // link-local, metadata services
	"172.16.0.0/12",   // private
	"192.0.0.0/24",    // protocol assignments, a metadata service
	"192.0.2.0/24",    // documentation
	"192.88.99.0/24",  // 6to4 relays
	"192.168.0.0/16",  // private
	"198.18.0.0/15",   // benchmarks
	"198.51.100.0/24", // documentation
	"203.0.113.0/24",  // documentation
	"224.0.0.0/4",     // multicast
	"240.0.0.0/4",     // reserved, broadcast
	"::/128",          // unspecified
	"::1/128",         // loopback
	"::ffff:0:0/96",   // IPv4-mapped
	"64:ff9b::/96",    // NAT64
	"64:ff9b:1::/48",  // local NAT64
	"100::/64",        // discard
	"2001::/32",       // Teredo
	"2001:db8::/32",   // documentation
	"2002::/16",       // 6to4
	"fc00::/7",        // unique local
	"fe80::/10",       // link-local
	"fec0::/10",       // site-local, deprecated
	"ff00::/8",        // multicast
}

// InternalNetworks returns the address ranges that are not the public Internet.
func InternalNetworks() []netip.Prefix {
	list := make([]netip.Prefix, len(internalNetworks))
	for i, s := range internalNetworks {
		list[i] = netip.MustParsePrefix(s)
	}
	return list
}

// documentation are the addresses that examples use and no machine has.
var documentation = [...]netip.Prefix{
	netip.MustParsePrefix("192.0.2.0/24"), netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("2001:db8::/32"), netip.MustParsePrefix("3fff::/20"),
}

// Within reports whether one of the networks holds all of p.
func Within(networks []netip.Prefix, p netip.Prefix) bool {
	for _, n := range networks {
		if n.Bits() <= p.Bits() && n.Contains(p.Addr()) {
			return true
		}
	}
	return false
}

// CheckHosts returns an error for hosts that cannot be the addresses of a
// machine.
func CheckHosts(hosts []netip.Prefix, noPublicAddress bool) error {
	bad := func(text string) error { return Refuse(ErrInvalid, text) }
	if len(hosts) == 0 {
		return bad("name the addresses of the sandboxes' machine")
	}
	internal := InternalNetworks()
	public := false
	for _, h := range hosts {
		if !h.IsValid() {
			return bad("an address of the sandboxes' machine is invalid")
		}
		if Within(documentation[:], h) {
			return bad(h.String() + " is an address of examples, which no machine has; name those of the sandboxes' machine")
		}
		public = public || !Within(internal, h)
	}
	if !public && !noPublicAddress {
		return bad("none of the addresses is public; add the machine's public ones, or set network.no_public_address if nothing on the Internet leads to it")
	}
	return nil
}

// DeniedNetworks builds the full denied network list (internal + hosts) and
// its canonical digest.
func DeniedNetworks(hosts []netip.Prefix) ([]netip.Prefix, string, error) {
	denied := append(InternalNetworks(), hosts...)
	names := make([]string, len(denied))
	for i, p := range denied {
		if !p.IsValid() {
			return nil, "", ErrInvalid
		}
		names[i] = p.Masked().String()
	}
	slices.Sort(names)
	return denied, Digest(slices.Compact(names)...), nil
}

// Denies reports whether a falls within any of denied.
func Denies(denied []netip.Prefix, a netip.Addr) bool {
	a = a.WithZone("")
	return Within(denied, netip.PrefixFrom(a, a.BitLen()))
}

// Sample returns an address of p that a machine may have.
func Sample(p netip.Prefix) netip.Addr {
	a := p.Masked().Addr()
	if p.Bits() < a.BitLen()-1 {
		return a.Next()
	}
	return a
}

// Digest hashes parts so that no two lists of parts share a digest.
func Digest(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		sum := sha256.Sum256([]byte(p))
		h.Write(sum[:])
	}
	return hex.EncodeToString(h.Sum(nil))
}
