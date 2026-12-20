package atoll

import (
	"context"
	"time"

	"github.com/luminyra/isle"
)

// Exec runs command in the running sandbox of the lease id of the caller of
// token and returns its output. It returns ErrStale when the lease is not
// running, or stopped, expired or was attached while the command ran.
func (s *Service) Exec(ctx context.Context, token, id, command string) (string, error) {
	return s.cmd().exec.Handle(ctx, execLease{Token: token, ID: id, Command: command})
}

// execLease is the input of Exec.
type execLease struct{ Token, ID, Command string }

// execute reads the lease through Get before and after the command, so
// that Ward decides on the caller twice and a lease that changed while the
// command ran is stale.
type execute struct{ s *Service }

func (h execute) Handle(ctx context.Context, in execLease) (string, error) {
	get := getLease{Token: in.Token, ID: in.ID}
	l, err := h.s.cmd().get.Handle(ctx, get)
	if err != nil {
		return "", err
	}
	if l.Revision != h.s.revision || l.Desired != "running" || l.Actual != "running" || !l.Expires.After(time.Now()) {
		return "", ErrStale
	}
	runner, ok := h.s.c.Provider.(isle.Executor)
	if !ok {
		return "", isle.ErrUnsupported
	}
	ctx, cancel := context.WithDeadline(ctx, l.Expires)
	defer cancel()
	result, err := runner.Exec(ctx, l.External, in.Command)
	if err != nil {
		return "", err
	}
	current, err := h.s.cmd().get.Handle(ctx, get)
	if err != nil || current.Desired != "running" || current.Actual != "running" || current.Generation != l.Generation || !current.Expires.After(time.Now()) {
		return "", ErrStale
	}
	return result, nil
}
