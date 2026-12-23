package atoll

import (
	"context"
	"errors"
	"strings"

	"github.com/luminyra/isle"
)

// RealPath returns where a path of the caller's sandbox leads, without any
// symbolic link. What does not exist yet is given beneath the directory that
// does, so that it can be asked before a file is written. isle.ErrMissing is
// a link that leads nowhere.
//
// It is as true as the sandbox is honest, and only until something there
// changes a link.
func (s *Service) RealPath(ctx context.Context, token, lease, path string) (string, error) {
	return s.cmd().realPath.Handle(ctx, findRealPath{Token: token, Lease: lease, Path: path})
}

// findRealPath is the input of RealPath.
type findRealPath struct{ Token, Lease, Path string }

func (in findRealPath) bearer() string  { return in.Token }
func (in findRealPath) Validate() error { return validPath(in.Path) }

type realPath struct{ s *Service }

func (h realPath) Handle(ctx context.Context, in findRealPath) (string, error) {
	l, err := h.s.live(ctx, in.Lease)
	if err != nil {
		return "", err
	}
	out, err := h.s.c.Provider.Exec(ctx, l.ExternalID, resolver(in.Path))
	if failed, ok := errors.AsType[*isle.CommandError](err); ok {
		if failed.Exit == leadsNowhere {
			return "", refuse(isle.ErrMissing, "the path leads through a link to nowhere")
		}
		return "", refuse(isle.ErrInvalid, "the sandbox cannot tell where the path leads; its image needs readlink")
	}
	if err != nil {
		return "", err
	}
	if !isle.ValidPath(out) {
		return "", refuse(isle.ErrInvalid, "the path leads to one that is not valid")
	}
	return out, nil
}

// leadsNowhere is the exit code of a resolver that found no place.
const leadsNowhere = 3

// resolver is a shell command that prints where path leads. It goes up to
// what exists, a link that leads nowhere among it, and asks readlink there.
func resolver(path string) string {
	return "p='" + strings.ReplaceAll(path, "'", `'\''`) + `'; rest=
command -v readlink >/dev/null || exit 127
while [ "$p" != / ] && [ ! -e "$p" ] && [ ! -L "$p" ]; do rest=/${p##*/}$rest; p=${p%/*}; p=${p:-/}; done
r=$(readlink -f "$p") && [ -n "$r" ] || exit 3
[ "$r" != / ] || r=
r=$r$rest
printf '%s\n' "${r:-/}"`
}
