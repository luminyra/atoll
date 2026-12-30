package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	"github.com/luminyra/atoll"
	"github.com/luminyra/ioc"
	"github.com/luminyra/obs/oteltrans"
	"github.com/luminyra/sl"
	"github.com/luminyra/srv"
	"github.com/luminyra/ward/sdk/go/leavers"
)

// DeleteCallers finds the users and machines of an app whom Ward deleted
// without atoll hearing of it, and says on stdout what each has; with -yes it
// ends that, as the event would have. args are what follows "atoll caller
// delete": APP [ID...] [-yes] and then flags. It asks Ward with the app's key
// in ward.secret_keys, and acts on nobody whom Ward does not say to be gone.
func DeleteCallers(ctx context.Context, args []string, o Options, stdout io.Writer) (err error) {
	app, ids, yes, flags, err := leavers.Args(args)
	if err != nil {
		return srv.UsageError(errors.New("usage: atoll caller delete APP [ID...] [-yes] [flags]"))
	}
	cfg, err := Load(flags, o.Lookup, output(o))
	if err != nil {
		return err
	}
	key := cfg.Ward.SecretKeys[app]
	switch {
	case key == "":
		return srv.UsageError(fmt.Errorf("asking Ward takes ward.secret_keys of %q", app))
	case cfg.WardOrigin == "":
		return srv.UsageError(errors.New("asking Ward takes ward_origin"))
	}
	c := ioc.New()
	register(c, cfg, o, sl.New(output(o), cfg.Log))
	defer func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		err = errors.Join(err, c.Close(ctx))
	}()
	client, err := c.Resolve[*oteltrans.HTTPClient]()
	if err != nil {
		return err
	}
	return Operate(ctx, flags, o, func(op atoll.Operator, _ string) error {
		err := leavers.Sweep{
			Ward: client.Origin, App: app, Key: key, Client: client.Client, IDs: ids, Yes: yes, Out: stdout,
			Known: func(ctx context.Context) ([]string, error) { return op.Callers(ctx, app) },
			Describe: func(ctx context.Context, id string) (string, error) {
				h, err := op.Holdings(ctx, app, id)
				if err == nil && h == (atoll.Holdings{}) {
					err = leavers.ErrUnknown
				}
				return describe(h), err
			},
			Delete: func(ctx context.Context, id string) (string, error) {
				h, err := op.Holdings(ctx, app, id)
				if err != nil {
					return "", err
				}
				err = op.CallerDeleted(ctx, app, id, time.Now())
				if err == nil {
					slog.InfoContext(ctx, "caller deleted by an operator", slog.String("app", app), slog.String("caller", id), slog.Int("leases", h.Leases))
				}
				return describe(h), err
			},
		}.Run(ctx)
		if errors.Is(err, leavers.ErrUsage) {
			return srv.UsageError(err)
		}
		return err
	})
}

// describe says what h is.
func describe(h atoll.Holdings) string {
	var parts []string
	switch {
	case h.Leases == 1:
		parts = append(parts, "1 active lease")
	case h.Leases > 1:
		parts = append(parts, fmt.Sprintf("%d active leases", h.Leases))
	}
	if h.Quota {
		parts = append(parts, "a quota of their own")
	}
	if parts == nil {
		return "nothing"
	}
	return strings.Join(parts, ", ")
}
