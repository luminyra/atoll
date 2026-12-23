// Command atoll runs the sandbox controller, and its operators' commands.
//
//	atoll [-config atoll.toml]                       serve
//	atoll verify                                     test the backend's isolation; leases wait for it
//	atoll template publish FILE                      publish a version of a template
//	atoll template list                              list templates, their versions and who may use them
//	atoll template rollback NAME VERSION             make an earlier version the current one
//	atoll template disable NAME                      stop new leases of a template
//	atoll template enable NAME                       allow them again
//	atoll template revoke NAME VERSION               end every lease of a version, for good
//	atoll quota set TENANT LEASES CPU MEMORY_MIB     give a tenant limits of its own
//	atoll quota clear TENANT                         give it the configured ones again
//	atoll review                                     list leases that need review
//	atoll resolve-absent LEASE CHECKS EVIDENCE_REF   confirm a lease's sandbox is gone
//	atoll check                                      validate the configuration and exit
//	atoll version                                    print the version
//
// Every command takes flags after its arguments. Settings come from flags,
// ATOLL_ variables and the TOML file that -config or ATOLL_CONFIG names;
// atoll -h lists them.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/luminyra/atoll"
	"github.com/luminyra/atoll/internal/app"
	"github.com/luminyra/codec/toml"
	"github.com/luminyra/srv"
)

func main() {
	srv.Main(func(ctx context.Context) error { return run(ctx, os.Args[1:], os.Stdout, nil) })
}

const usage = `usage: atoll [flags]
       atoll verify | review | check | version [flags]
       atoll resolve-absent LEASE CHECKS EVIDENCE_REF [flags]
       atoll template publish FILE | list | rollback NAME VERSION | disable NAME | enable NAME | revoke NAME VERSION [flags]
       atoll quota set TENANT LEASES CPU MEMORY_MIB | clear TENANT [flags]`

// operation is an operators' command: its arguments, before the flags, and
// what it does, returning what to print.
type operation struct {
	args int
	run  func(ctx context.Context, op atoll.Operator, operator string, args []string) (any, error)
}

var operations = map[string]operation{
	"verify": {0, func(ctx context.Context, op atoll.Operator, operator string, _ []string) (any, error) {
		v, err := op.Verify(ctx, operator)
		if err == nil && (!v.Network || !v.Peers) {
			err = errors.New("the backend does not contain its sandboxes: no leases are admitted")
		}
		return v, err
	}},
	"review": {0, func(ctx context.Context, op atoll.Operator, _ string, _ []string) (any, error) { return op.Review(ctx) }},
	"resolve-absent": {3, func(ctx context.Context, op atoll.Operator, operator string, args []string) (any, error) {
		n, err := number(args[1])
		if err != nil {
			return nil, err
		}
		return nil, op.ResolveAbsent(ctx, args[0], n, operator, args[2])
	}},
	"template publish": {1, func(ctx context.Context, op atoll.Operator, operator string, args []string) (any, error) {
		data, err := os.ReadFile(args[0])
		if err != nil {
			return nil, err
		}
		d, err := definition(data)
		if err != nil {
			return nil, err
		}
		n, err := op.Publish(ctx, operator, d)
		return map[string]any{"template": d.Name, "version": n}, err
	}},
	"template list": {0, func(ctx context.Context, op atoll.Operator, _ string, _ []string) (any, error) {
		return op.Templates(ctx)
	}},
	"template rollback": {2, func(ctx context.Context, op atoll.Operator, operator string, args []string) (any, error) {
		n, err := number(args[1])
		if err != nil {
			return nil, err
		}
		return nil, op.Rollback(ctx, operator, args[0], n)
	}},
	"template disable": {1, func(ctx context.Context, op atoll.Operator, operator string, args []string) (any, error) {
		return nil, op.Disable(ctx, operator, args[0], true)
	}},
	"template enable": {1, func(ctx context.Context, op atoll.Operator, operator string, args []string) (any, error) {
		return nil, op.Disable(ctx, operator, args[0], false)
	}},
	"template revoke": {2, func(ctx context.Context, op atoll.Operator, operator string, args []string) (any, error) {
		n, err := number(args[1])
		if err != nil {
			return nil, err
		}
		ended, err := op.Revoke(ctx, operator, args[0], n)
		return map[string]any{"leases_ended": ended}, err
	}},
	"quota set": {4, func(ctx context.Context, op atoll.Operator, operator string, args []string) (any, error) {
		var n [3]int
		for i := range n {
			var err error
			if n[i], err = number(args[i+1]); err != nil {
				return nil, err
			}
		}
		return nil, op.SetQuota(ctx, operator, args[0], &atoll.Quota{Leases: n[0], CPU: n[1], MemoryMiB: n[2]})
	}},
	"quota clear": {1, func(ctx context.Context, op atoll.Operator, operator string, args []string) (any, error) {
		return nil, op.SetQuota(ctx, operator, args[0], nil)
	}},
}

func definition(data []byte) (d atoll.Definition, err error) {
	if err := toml.Unmarshal(data, &d); err != nil {
		return d, srv.UsageError(err)
	}
	return d, nil
}

func number(s string) (int, error) {
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, srv.UsageError(fmt.Errorf("%q is not a number", s))
	}
	return n, nil
}

func run(ctx context.Context, args []string, stdout io.Writer, lookup func(string) (string, bool)) error {
	o := app.Options{Version: srv.Version(), Lookup: lookup}
	if len(args) == 0 || args[0] == "" || args[0][0] == '-' {
		return app.Run(ctx, args, o)
	}
	switch args[0] {
	case "check":
		if _, err := app.Load(args[1:], lookup, stdout); err != nil {
			return err
		}
		_, err := fmt.Fprintln(stdout, "configuration ok")
		return err
	case "version":
		_, err := fmt.Fprintln(stdout, srv.Version())
		return err
	}
	name, rest := args[0], args[1:]
	if (name == "template" || name == "quota") && len(rest) > 0 {
		name, rest = name+" "+rest[0], rest[1:]
	}
	c, ok := operations[name]
	if !ok || len(rest) < c.args {
		return srv.UsageError(errors.New(usage))
	}
	return app.Operate(ctx, rest[c.args:], o, func(op atoll.Operator, operator string) error {
		out, err := c.run(ctx, op, operator, rest[:c.args])
		if out != nil {
			enc := json.NewEncoder(stdout)
			enc.SetIndent("", "  ")
			err = errors.Join(err, enc.Encode(out))
		}
		return err
	})
}
