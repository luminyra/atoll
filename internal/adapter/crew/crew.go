// Package crew adapts github.com/luminyra/crew.Hub to the sandboxes.Sessions
// outbound port.
package crew

import (
	"context"

	"github.com/luminyra/atoll/internal/application/sandboxes"
	"github.com/luminyra/atoll/internal/domain/sandbox"
	crewlib "github.com/luminyra/crew"
)

var _ sandboxes.Sessions = (*Adapter)(nil)

// Adapter wraps a *crew.Hub to implement sandboxes.Sessions.
type Adapter struct {
	hub *crewlib.Hub
}

// New wraps hub as a sandboxes.Sessions port. Returns nil if hub is nil.
func New(hub *crewlib.Hub) *Adapter {
	if hub == nil {
		return nil
	}
	return &Adapter{hub: hub}
}

func (a *Adapter) Open(ctx context.Context, executor string, req any) (sandbox.OpenedSession, error) {
	open, _ := req.(crewlib.Open)
	o, err := a.hub.Open(ctx, executor, open)
	if err != nil {
		return sandbox.OpenedSession{}, err
	}
	return sandbox.OpenedSession{
		Session: sandbox.Session{Executor: o.Session.Executor, Generation: o.Session.Generation},
		Payload: o,
	}, nil
}

func (a *Adapter) Close(ctx context.Context, session sandbox.Session, reason string) error {
	return a.hub.Close(ctx, crewlib.Session{Executor: session.Executor, Generation: session.Generation}, reason)
}

func (a *Adapter) Heartbeat(ctx context.Context, session sandbox.Session) error {
	_, err := a.hub.Heartbeat(ctx, crewlib.Session{Executor: session.Executor, Generation: session.Generation})
	return err
}
