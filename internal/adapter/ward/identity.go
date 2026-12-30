// Package ward adapts Ward token verification and authorization checks to the
// sandboxes.Identity outbound port.
package ward

import (
	"context"
	"errors"
	"fmt"

	"github.com/luminyra/atoll/internal/application/sandboxes"
	"github.com/luminyra/atoll/internal/domain/sandbox"
	"github.com/luminyra/seal"
	"github.com/luminyra/ward/authz"
	wardsdk "github.com/luminyra/ward/sdk/go"
)

var _ sandboxes.Identity = Identity{}

// Identity asks a Ward: Verifier checks tokens with Ward's public keys, and
// Authz looks callers up.
type Identity struct {
	Verifier *wardsdk.Verifier
	Authz    *authz.Client
}

// Verify validates a bearer token offline using Ward's JWKS keys.
func (w Identity) Verify(ctx context.Context, token string) (sandbox.Caller, error) {
	id, err := w.Verifier.Verify(ctx, token)
	switch {
	case errors.Is(err, seal.ErrKeysUnavailable):
		return sandbox.Caller{}, fmt.Errorf("%w: %w: %w", sandbox.ErrUnavailable, authz.ErrUnavailable, err)
	case err != nil:
		return sandbox.Caller{}, fmt.Errorf("%w: %w", sandbox.ErrUnauthenticated, err)
	case id.UserID == "" || id.AppID == "":
		return sandbox.Caller{}, sandbox.ErrUnauthenticated
	}
	return sandbox.Caller{App: id.AppID, Org: id.OrganizationID, ID: id.UserID}, nil
}

// Builder confirms online with Ward that the caller may create sandboxes.
func (w Identity) Builder(ctx context.Context, token string) (sandbox.Caller, error) {
	p, err := w.Authz.Principals(ctx, token)
	if err != nil {
		return sandbox.Caller{}, TranslateError(err)
	}
	c := p.Caller
	if !c.Active || !c.Builder || c.ID == "" || c.App == "" {
		return sandbox.Caller{}, fmt.Errorf("%w: %w", sandbox.ErrDenied, authz.ErrDenied)
	}
	return sandbox.Caller{App: c.App, Org: c.Org, ID: c.ID}, nil
}

// TranslateError maps authz sentinel errors onto sandbox domain errors while
// preserving the original authz error in the unwrap chain.
func TranslateError(err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, authz.ErrDenied):
		return fmt.Errorf("%w: %w", sandbox.ErrDenied, err)
	case errors.Is(err, authz.ErrRateLimited):
		return fmt.Errorf("%w: %w", sandbox.ErrRateLimited, err)
	case errors.Is(err, authz.ErrUnavailable):
		return fmt.Errorf("%w: %w", sandbox.ErrUnavailable, err)
	default:
		return err
	}
}
