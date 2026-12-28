package cubesandbox

import (
	"context"
	"errors"
	"net"
	"net/netip"
)

// DialMicroVMProbe connects only while Cube still assigns the exact mapping to
// this installation's disposable probe. Never follow a changed mapping.
func (p *Provider) DialMicroVMProbe(ctx context.Context, id string, expected netip.AddrPort) (net.Conn, error) {
	current, err := p.MicroVMProbeEndpoint(ctx, id)
	if err != nil {
		return nil, err
	}
	if current != expected {
		return nil, errors.New("atoll: Cube probe mapping changed")
	}
	return (&net.Dialer{}).DialContext(ctx, "tcp4", current.String())
}
