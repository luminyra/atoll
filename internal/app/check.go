package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"time"

	"github.com/luminyra/ioc"
	"github.com/luminyra/obs/oteltrans"
	"github.com/luminyra/sl"
	"github.com/luminyra/srv"
	"github.com/luminyra/ward/sdk/go/leavers"
)

// Check checks the configuration that args name and says so on stdout. With
// keys in ward.secret_keys it asks Ward about them; nothing else is connected
// to.
func Check(ctx context.Context, args []string, o Options, stdout io.Writer) error {
	cfg, err := Load(args, o.Lookup, stdout)
	if err != nil {
		return err
	}
	if len(cfg.Ward.SecretKeys) > 0 {
		if err := checkKeys(ctx, cfg, o); err != nil {
			return err
		}
	}
	_, err = fmt.Fprintln(stdout, "configuration ok")
	return err
}

func checkKeys(ctx context.Context, cfg Config, o Options) (err error) {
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
	return confirmKeys(ctx, client, cfg.Ward.SecretKeys)
}

// confirmKeys asks Ward whether each of keys is the app's, and only reads. That
// Ward does not answer is an error of its own, which says nothing of the key.
func confirmKeys(ctx context.Context, client *oteltrans.HTTPClient, keys map[string]string) error {
	for _, app := range slices.Sorted(maps.Keys(keys)) {
		err := leavers.Checker{Ward: client.Origin, App: app, Key: keys[app], Client: client.Client}.ConfirmReader(ctx)
		switch {
		case errors.Is(err, leavers.ErrKey), errors.Is(err, leavers.ErrUsage):
			return srv.UsageError(fmt.Errorf("ward.secret_keys: %w", err))
		case err != nil:
			return fmt.Errorf("the configuration is well formed, but whether the key of %q in ward.secret_keys only reads is not known; check again when Ward answers: %w", app, err)
		}
	}
	return nil
}
