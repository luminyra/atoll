package persistence

import (
	"context"

	"github.com/luminyra/atoll/internal/application/sandboxes"
	"github.com/luminyra/cask"
	"github.com/luminyra/wake"
)

var _ sandboxes.Auditor = (*Auditor)(nil)

// Auditor wraps wake.Recorder to implement sandboxes.Auditor.
type Auditor struct {
	recorder *wake.Recorder
}

// NewAuditor creates a chained SQL wake audit recorder on db.
func NewAuditor(db *cask.DB) (*Auditor, error) {
	store, err := wake.NewSQL(db, wake.SQLConfig{})
	if err != nil {
		return nil, err
	}
	rec, err := wake.New(store, wake.Options{Chain: true})
	if err != nil {
		return nil, err
	}
	return &Auditor{recorder: rec}, nil
}

// Recorder exposes the underlying wake.Recorder (used by integration tests).
func (a *Auditor) Recorder() *wake.Recorder { return a.recorder }

// Record appends an audit event in the transaction of ctx.
func (a *Auditor) Record(ctx context.Context, operator, action, kind, id string, attrs map[string]any) error {
	actor := wake.UserActor(operator)
	if operator == "" {
		actor = wake.SystemActor("atoll")
	}
	_, err := a.recorder.Record(ctx, wake.Event{
		Actor: actor, Action: action, Resource: wake.Resource{Type: kind, ID: id}, Outcome: wake.Success, Attrs: attrs,
	})
	return err
}
