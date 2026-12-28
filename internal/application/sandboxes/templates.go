package sandboxes

import (
	"context"

	"github.com/luminyra/atoll/internal/domain/sandbox"
)

// Publish adds a version (or keeps the current unchanged version) and updates access.
func (s *Service) Publish(ctx context.Context, operator string, d sandbox.Definition) (int, error) {
	return s.cmd().publish.Handle(ctx, publishTemplate{Operator: operator, Definition: d})
}

type publishTemplate struct {
	Operator string
	sandbox.Definition
}

type publish struct{ s *Service }

func (h publish) Handle(ctx context.Context, in publishTemplate) (int, error) {
	caps, err := h.s.c.Provider.Capabilities(ctx)
	if err != nil {
		return 0, err
	}
	if err := templateCompatibility(h.s.c.Provider, caps, sandbox.Version{Image: in.Image, CPU: in.CPU, MemoryMiB: in.MemoryMiB, Public: in.Public, Domains: in.Domains, Previews: in.Previews, Credentials: in.Credentials, Warm: in.Warm, DiskMiB: in.DiskMiB}); err != nil {
		return 0, err
	}
	if _, err := h.s.credentials(in.Credentials); err != nil {
		return 0, err
	}
	number, err := h.s.c.Store.PublishTemplate(ctx, in.Operator, in.Definition)
	if err != nil {
		return 0, err
	}
	return number, h.s.record(ctx, in.Operator, "template.publish", "template", in.Name, map[string]any{
		"version": number, "image": in.Image, "public": in.Public, "domains": in.NormalizedDomains(),
		"previews": in.Previews, "credentials": in.Credentials, "warm": in.Warm, "allow": in.Allow,
	})
}

// TemplateValidator checks the local image mapping and requested resources before admission.
type TemplateValidator interface {
	ValidateTemplate(image string, cpu, memoryMiB int) error
}

func templateCompatibility(provider Provider, c sandbox.Capabilities, v sandbox.Version) error {
	if c.Network == "none" && (v.Public || len(v.Domains) > 0 || v.Previews || len(v.Credentials) > 0 || v.Warm > 0 || v.DiskMiB > 0) {
		return sandbox.Refuse(sandbox.ErrInvalid, "this backend requires an offline template: omit public, domains, previews, credentials, warm and disk_mib, or set them to their empty values")
	}
	if validator, ok := provider.(TemplateValidator); ok {
		if err := validator.ValidateTemplate(v.Image, v.CPU, v.MemoryMiB); err != nil {
			return sandbox.Refuse(sandbox.ErrInvalid, "this template image or resource size is not configured for the backend")
		}
	}
	return nil
}

// Rollback makes an earlier unrevoked version current.
func (s *Service) Rollback(ctx context.Context, operator, template string, version int) error {
	_, err := s.cmd().rollback.Handle(ctx, rollbackTemplate{Operator: operator, Name: template, Version: version})
	return err
}

type rollbackTemplate struct {
	Operator, Name string
	Version        int
}

type rollback struct{ s *Service }

func (h rollback) Handle(ctx context.Context, in rollbackTemplate) (struct{}, error) {
	ok, err := h.s.c.Store.RollbackTemplate(ctx, in.Name, in.Version)
	if err != nil {
		return struct{}{}, err
	}
	if !ok {
		return struct{}{}, sandbox.Refuse(sandbox.ErrInvalid, "no such template or version, or it was revoked")
	}
	// RollbackTemplate and this check share the write transaction.
	caps, err := h.s.c.Provider.Capabilities(ctx)
	if err != nil {
		return struct{}{}, err
	}
	if caps.Network == "none" {
		v, err := h.s.c.Store.GetTemplateVersion(ctx, in.Name, in.Version)
		if err != nil {
			return struct{}{}, err
		}
		if err := templateCompatibility(h.s.c.Provider, caps, v); err != nil {
			return struct{}{}, err
		}
	}
	return struct{}{}, h.s.record(ctx, in.Operator, "template.rollback", "template", in.Name, map[string]any{"version": in.Version})
}

// Disable disables or re-enables a template.
func (s *Service) Disable(ctx context.Context, operator, template string, disabled bool) error {
	_, err := s.cmd().disable.Handle(ctx, disableTemplate{Operator: operator, Name: template, Disabled: disabled})
	return err
}

type disableTemplate struct {
	Operator, Name string
	Disabled       bool
}

type disable struct{ s *Service }

func (h disable) Handle(ctx context.Context, in disableTemplate) (struct{}, error) {
	ok, err := h.s.c.Store.DisableTemplate(ctx, in.Name, in.Disabled)
	if err != nil {
		return struct{}{}, err
	}
	if !ok {
		return struct{}{}, sandbox.Refuse(sandbox.ErrInvalid, "no such template or version, or it was revoked")
	}
	action := "template.enable"
	if in.Disabled {
		action = "template.disable"
	}
	return struct{}{}, h.s.record(ctx, in.Operator, action, "template", in.Name, nil)
}

// Revoke revokes a template version and ends all its active leases.
func (s *Service) Revoke(ctx context.Context, operator, template string, version int) (int, error) {
	return s.cmd().revoke.Handle(ctx, revokeVersion{Operator: operator, Name: template, Version: version})
}

type revokeVersion struct {
	Operator, Name string
	Version        int
}

type revoke struct{ s *Service }

func (h revoke) Handle(ctx context.Context, in revokeVersion) (int, error) {
	found, ended, err := h.s.c.Store.RevokeTemplateVersion(ctx, in.Name, in.Version)
	if err != nil {
		return 0, err
	}
	if !found {
		return 0, sandbox.Refuse(sandbox.ErrInvalid, "no such template or version, or it was revoked")
	}
	return ended, h.s.record(ctx, in.Operator, "template.revoke", "template", in.Name, map[string]any{"version": in.Version, "leases": int64(ended)})
}
