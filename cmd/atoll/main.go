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
//	atoll lease list [--actor ID] [--tenant TENANT]  list active leases, whose they are and what they run
//	atoll lease stop ID | --actor ID | --tenant TENANT
//	                                                 end leases at once, with everything in them
//	atoll caller delete APP [ID...] [-yes]           end what users and machines have whom Ward deleted and atoll missed
//	atoll review                                     list leases that need review
//	atoll upgrade-v0.1.0 BACKEND REVISION EVIDENCE_REF
//	                                                 archive a drained v0.1.0 installation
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
	"slices"
	"strconv"
	"strings"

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
       atoll upgrade-v0.1.0 BACKEND REVISION EVIDENCE_REF [flags]
       atoll template publish FILE | list | rollback NAME VERSION | disable NAME | enable NAME | revoke NAME VERSION [flags]
       atoll lease list [--actor ID] [--tenant TENANT] | stop ID | stop --actor ID | stop --tenant TENANT [flags]
       atoll quota set TENANT LEASES CPU MEMORY_MIB | clear TENANT [flags]
       atoll caller delete APP [ID...] [-yes] [flags]`

// operation is an operators' command: its arguments, before the flags, and
// what it does, returning what to print. One that selects leases gets the ID,
// the actor and the tenant, empty where not given.
type operation struct {
	args    int
	selects bool
	run     func(ctx context.Context, op atoll.Operator, operator string, args []string) (any, error)
}

var operations = map[string]operation{
	"verify": {args: 0, run: func(ctx context.Context, op atoll.Operator, operator string, _ []string) (any, error) {
		v, err := op.Verify(ctx, operator)
		if err == nil && (!v.Network || !v.Peers || !v.Resources) {
			err = errors.New("the backend does not contain its sandboxes: no leases are admitted")
		}
		if err == nil {
			err = op.Admits(ctx)
		}
		return v, err
	}},
	"review": {args: 0, run: func(ctx context.Context, op atoll.Operator, _ string, _ []string) (any, error) { return op.Review(ctx) }},
	"resolve-absent": {args: 3, run: func(ctx context.Context, op atoll.Operator, operator string, args []string) (any, error) {
		n, err := number(args[1])
		if err != nil {
			return nil, err
		}
		return nil, op.ResolveAbsent(ctx, args[0], n, operator, args[2])
	}},
	"template publish": {args: 1, run: func(ctx context.Context, op atoll.Operator, operator string, args []string) (any, error) {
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
	"template list": {args: 0, run: func(ctx context.Context, op atoll.Operator, _ string, _ []string) (any, error) {
		return op.Templates(ctx)
	}},
	"template rollback": {args: 2, run: func(ctx context.Context, op atoll.Operator, operator string, args []string) (any, error) {
		n, err := number(args[1])
		if err != nil {
			return nil, err
		}
		return nil, op.Rollback(ctx, operator, args[0], n)
	}},
	"template disable": {args: 1, run: func(ctx context.Context, op atoll.Operator, operator string, args []string) (any, error) {
		return nil, op.Disable(ctx, operator, args[0], true)
	}},
	"template enable": {args: 1, run: func(ctx context.Context, op atoll.Operator, operator string, args []string) (any, error) {
		return nil, op.Disable(ctx, operator, args[0], false)
	}},
	"template revoke": {args: 2, run: func(ctx context.Context, op atoll.Operator, operator string, args []string) (any, error) {
		n, err := number(args[1])
		if err != nil {
			return nil, err
		}
		ended, err := op.Revoke(ctx, operator, args[0], n)
		return map[string]any{"leases_ended": ended}, err
	}},
	"lease list": {selects: true, run: func(ctx context.Context, op atoll.Operator, _ string, args []string) (any, error) {
		return op.Leases(ctx, atoll.LeaseFilter{ID: args[0], Actor: args[1], Tenant: args[2]})
	}},
	"lease stop": {selects: true, run: func(ctx context.Context, op atoll.Operator, operator string, args []string) (any, error) {
		n, err := op.StopLeases(ctx, operator, atoll.LeaseFilter{ID: args[0], Actor: args[1], Tenant: args[2]})
		return map[string]any{"leases_ended": n}, err
	}},
	"quota set": {args: 4, run: func(ctx context.Context, op atoll.Operator, operator string, args []string) (any, error) {
		var n [3]int
		for i := range n {
			var err error
			if n[i], err = number(args[i+1]); err != nil {
				return nil, err
			}
		}
		return nil, op.SetQuota(ctx, operator, args[0], &atoll.Quota{Leases: n[0], CPU: n[1], MemoryMiB: n[2]})
	}},
	"quota clear": {args: 1, run: func(ctx context.Context, op atoll.Operator, operator string, args []string) (any, error) {
		return nil, op.SetQuota(ctx, operator, args[0], nil)
	}},
}

func definition(data []byte) (d atoll.Definition, err error) {
	if err := toml.Unmarshal(data, &d); err != nil {
		return d, srv.UsageError(err)
	}
	return d, nil
}

// selection takes an ID in front, and --actor and --tenant anywhere, out of
// the arguments of a command. What is left are flags.
func selection(args []string) (chosen, flags []string, err error) {
	chosen = make([]string, 3)
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		chosen[0], args = args[0], args[1:]
	}
	for i := 0; i < len(args); i++ {
		name, value, given := strings.Cut(args[i], "=")
		at := slices.Index([]string{"actor", "tenant"}, strings.TrimLeft(name, "-")) + 1
		if at == 0 || !strings.HasPrefix(name, "-") {
			flags = append(flags, args[i])
			continue
		}
		if !given && i+1 < len(args) {
			i++
			value = args[i]
		}
		// An empty one, perhaps an unset variable of a script, must not
		// select everything.
		if value == "" || strings.HasPrefix(value, "-") || chosen[at] != "" {
			return nil, nil, errors.New(usage)
		}
		chosen[at] = value
	}
	return chosen, flags, nil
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
	case "upgrade-v0.1.0":
		if len(args) < 4 || slices.ContainsFunc(args[1:4], func(s string) bool {
			return strings.TrimSpace(s) == "" || strings.HasPrefix(s, "-")
		}) {
			return srv.UsageError(errors.New(usage))
		}
		return app.UpgradeV010(ctx, args[4:], o, args[1], args[2], args[3])
	case "check":
		return app.Check(ctx, args[1:], o, stdout)
	case "caller":
		if len(args) < 2 || args[1] != "delete" {
			return srv.UsageError(errors.New(usage))
		}
		return app.DeleteCallers(ctx, args[2:], o, stdout)
	case "version":
		_, err := fmt.Fprintln(stdout, srv.Version())
		return err
	}
	name, rest := args[0], args[1:]
	if (name == "template" || name == "quota" || name == "lease") && len(rest) > 0 {
		name, rest = name+" "+rest[0], rest[1:]
	}
	c, ok := operations[name]
	if !ok || len(rest) < c.args {
		return srv.UsageError(errors.New(usage))
	}
	given, flags := rest[:c.args], rest[c.args:]
	if c.selects {
		var err error
		if given, flags, err = selection(rest); err != nil || name == "lease stop" && strings.Join(given, "") == "" {
			return srv.UsageError(errors.New(usage))
		}
	}
	return app.Operate(ctx, flags, o, func(op atoll.Operator, operator string) error {
		out, err := c.run(ctx, op, operator, given)
		if out != nil {
			enc := json.NewEncoder(stdout)
			enc.SetIndent("", "  ")
			err = errors.Join(err, enc.Encode(out))
		}
		return err
	})
}
