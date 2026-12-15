// Command atoll runs a single-template sandbox controller.
//
//	atoll [-config atoll.yaml]                                  serve
//	atoll review [-config atoll.yaml]                           list leases that need review
//	atoll resolve-absent LEASE CHECKS EVIDENCE_REF [-config …]  confirm a lease's sandbox is gone
//	atoll check [-config atoll.yaml]                            validate the configuration and exit
//	atoll version                                               print the version
//
// Settings come from flags, ATOLL_ variables and the YAML file that -config
// or ATOLL_CONFIG names; atoll -h lists them.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime/debug"
	"strconv"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/luminyra/atoll"
	"github.com/luminyra/atoll/internal/app"
	"github.com/luminyra/cask"
	"github.com/luminyra/srv"
)

func main() {
	srv.Main(func(ctx context.Context) error { return run(ctx, os.Args[1:], os.Stdout, nil) })
}

const usage = "usage: atoll [review | resolve-absent LEASE CHECKS EVIDENCE_REF | check | version] [flags]"

func run(ctx context.Context, args []string, stdout io.Writer, lookup func(string) (string, bool)) error {
	command := ""
	if len(args) > 0 {
		command = args[0]
	}
	o := app.Options{Version: version(), Lookup: lookup}
	switch command {
	case "review":
		return app.Review(ctx, args[1:], o, func(r atoll.Reviewer, _ *cask.DB) error {
			list, err := r.Review(ctx)
			if err != nil {
				return errors.New("review query failed")
			}
			return json.NewEncoder(stdout).Encode(list)
		})
	case "resolve-absent":
		if len(args) < 4 {
			return srv.UsageError(errors.New(usage))
		}
		lease, ref := args[1], args[3]
		checks, err := strconv.Atoi(args[2])
		if err != nil {
			return srv.UsageError(errors.New("invalid check count"))
		}
		return app.Review(ctx, args[4:], o, func(r atoll.Reviewer, db *cask.DB) error {
			var operator string
			if err := db.Pool().QueryRowContext(ctx, "SELECT session_user").Scan(&operator); err != nil {
				return errors.New("cannot identify operator")
			}
			return r.ResolveAbsent(ctx, lease, checks, operator, ref)
		})
	case "check":
		if _, err := app.Load(args[1:], lookup, stdout); err != nil {
			return err
		}
		_, err := fmt.Fprintln(stdout, "configuration ok")
		return err
	case "version":
		_, err := fmt.Fprintln(stdout, version())
		return err
	}
	if command != "" && command[0] != '-' {
		return srv.UsageError(errors.New(usage))
	}
	return app.Run(ctx, args, o)
}

func version() string {
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		return info.Main.Version
	}
	return "devel"
}
