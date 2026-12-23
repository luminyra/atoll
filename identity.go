package atoll

import (
	"context"
	"errors"
	"fmt"

	"github.com/luminyra/seal"
	"github.com/luminyra/ward/authz"
	ward "github.com/luminyra/ward/sdk"
)

// Caller is a person or a machine of a Ward app.
type Caller struct {
	App string
	// Org is the organization the token speaks for, empty without one.
	Org string
	// ID is the user's or machine's ID.
	ID string
}

// tenant names whose quota the caller's leases count against: the
// organization's, or the caller's own.
func (c Caller) tenant() string {
	if c.Org != "" {
		return c.App + "/org/" + c.Org
	}
	return c.App + "/user/" + c.ID
}

// Identity tells who a token is of and whether they may have sandboxes.
type Identity interface {
	// Verify returns who the token is of, without asking Ward: long polls
	// and file transfers come too often for that. A caller who lost access
	// stays known until the token expires. A bad token is
	// ErrUnauthenticated.
	Verify(ctx context.Context, token string) (Caller, error)
	// Builder asks Ward whether the caller may create sandboxes now. It is
	// ErrDenied when not, and authz.ErrUnavailable when Ward cannot tell.
	Builder(ctx context.Context, token string) (Caller, error)
}

// WardIdentity asks a Ward: Verifier checks tokens with Ward's public keys,
// and Authz looks callers up.
type WardIdentity struct {
	Verifier *ward.Verifier
	Authz    *authz.Client
}

func (w WardIdentity) Verify(ctx context.Context, token string) (Caller, error) {
	id, err := w.Verifier.Verify(ctx, token)
	switch {
	case errors.Is(err, seal.ErrKeysUnavailable):
		return Caller{}, fmt.Errorf("%w: %w", authz.ErrUnavailable, err)
	case err != nil:
		return Caller{}, fmt.Errorf("%w: %w", ErrUnauthenticated, err)
	case id.UserID == "" || id.AppID == "":
		return Caller{}, ErrUnauthenticated
	}
	return Caller{App: id.AppID, Org: id.OrganizationID, ID: id.UserID}, nil
}

func (w WardIdentity) Builder(ctx context.Context, token string) (Caller, error) {
	p, err := w.Authz.Principals(ctx, token)
	if err != nil {
		return Caller{}, err
	}
	c := p.Caller
	if !c.Active || !c.Builder || c.ID == "" || c.App == "" {
		return Caller{}, ErrDenied
	}
	return Caller{App: c.App, Org: c.Org, ID: c.ID}, nil
}
