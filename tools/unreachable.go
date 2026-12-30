package tools

import (
	"context"
	"errors"
	"log/slog"

	atoll "github.com/luminyra/atoll/sdk/go"
)

var errUnreachable = errors.New("the sandbox service is not available right now; the call may not have taken effect. Try again later, and tell the user if it goes on")

// hide returns what the model may read of an error of the SDK: atoll's own
// words about a request it refused, or that the call was canceled. Any other
// error names addresses of the private network, which the model could pass on
// from a sandbox that reaches the Internet: that one goes to o.OnError.
func (o Options) hide(ctx context.Context, tool string, err error) error {
	if err == nil {
		return nil
	}
	if e, ok := errors.AsType[*atoll.Error](err); ok && e.Status < 500 {
		return e
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		return ctx.Err()
	}
	if o.OnError != nil {
		o.OnError(ctx, tool, err)
	} else {
		slog.WarnContext(ctx, "a sandbox tool failed", slog.String("tool", tool), slog.Any("error", err))
	}
	return errUnreachable
}
