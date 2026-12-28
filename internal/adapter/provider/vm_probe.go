package provider

import (
	"context"
	"net"
	"net/netip"

	"github.com/luminyra/atoll/internal/application/sandboxes"
	"github.com/luminyra/atoll/internal/domain/sandbox"
)

func (a *Adapter) MicroVMProbeEndpoint(ctx context.Context, id string) (netip.AddrPort, error) {
	probe, ok := a.p.(sandboxes.MicroVMProbeRouter)
	if !ok {
		return netip.AddrPort{}, sandbox.ErrUnsupported
	}
	endpoint, err := probe.MicroVMProbeEndpoint(ctx, id)
	return endpoint, mapErr(err)
}

func (a *Adapter) DialMicroVMProbe(ctx context.Context, id string, ep netip.AddrPort) (net.Conn, error) {
	probe, ok := a.p.(sandboxes.MicroVMProbeRouter)
	if !ok {
		return nil, sandbox.ErrUnsupported
	}
	conn, err := probe.DialMicroVMProbe(ctx, id, ep)
	return conn, mapErr(err)
}

// ValidateTemplate lets adapters with a local image mapping filter unusable offers.
func (a *Adapter) ValidateTemplate(image string, cpu, memoryMiB int) error {
	validator, ok := a.p.(sandboxes.TemplateValidator)
	if !ok {
		return nil
	}
	return mapErr(validator.ValidateTemplate(image, cpu, memoryMiB))
}
