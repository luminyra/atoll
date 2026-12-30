package tools

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/luminyra/keel"
	"github.com/luminyra/keel/tools/search"

	atoll "github.com/luminyra/atoll/sdk/go"
)

const (
	// searchTimeout bounds each command of a search.
	searchTimeout = time.Minute
	// maxListing is the most text about files that a search takes.
	maxListing = 64 << 20
	// fewFiles is how many files a search lists before it looks for ignored
	// directories to pass over, and maxFiles how many at most.
	fewFiles, maxFiles = 20000, 200000
	// maxPrunes is how many ignored directories find is told of. The files of
	// others are left out once they are listed.
	maxPrunes = 200
)

// finder finds files of the sandbox for Glob and Grep. A search runs commands,
// of which a sandbox runs only a few at once: turn lets one search at a time.
type finder struct {
	o    Options
	turn chan struct{}
}

func (f *finder) wait(ctx context.Context) (done func(), err error) {
	select {
	case f.turn <- struct{}{}:
		return func() { <-f.turn }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// place is the directory or file that a call searches.
type place struct {
	// name is its path as the model knows it, and real where it leads.
	name, real string
	kind       string // "dir", "file" or "none"
	// dir is the working directory, and dirReal where it leads.
	dir, dirReal string

	rules *keel.ReadRules
	asks  []keel.Rule
	// named are the real paths of files that the call names itself.
	named []string
	// asked reports that a file was left out because a rule asks first.
	asked bool

	ignore  search.Ignore
	ignored map[string]bool
	// prunes are ignored directories, and cut reports that there are more
	// files than a search lists.
	prunes []string
	cut    bool
}

// entry is a file, or a link, of the sandbox.
type entry struct {
	real, rel string
	link      bool // and no regular file
	size      int64
	modified  time.Time
	// leads is where a link leads, if the rules matter.
	leads string
}

// at returns the place of a call and the rules that hold in it.
func (f *finder) at(ctx context.Context, call *keel.Call, tool, p string) (*place, error) {
	name, real, err := f.o.file(ctx, call, tool, p)
	if err != nil {
		return nil, err
	}
	l := &place{name: name, real: real, dir: path.Join("/", call.Dir), ignored: map[string]bool{}}
	if l.dirReal, err = f.o.locate(ctx, tool, l.dir); err != nil {
		return nil, err
	}
	l.rules = call.ReadRules(l.paths(real)...)
	l.asks = l.rules.Asks()
	return l, nil
}

// beneath returns what p has after the directory dir.
func beneath(p, dir string) (rel string, ok bool) {
	if p == dir {
		return "", true
	}
	return strings.CutPrefix(p, strings.TrimSuffix(dir, "/")+"/")
}

// paths returns the paths by which rules may know the file at real: as the
// model sees it, as it is, and as it is reached from the working directory.
func (l *place) paths(real string) []string {
	out := []string{real}
	for _, x := range [][2]string{{l.real, l.name}, {l.dirReal, l.dir}} {
		if rel, ok := beneath(real, x[0]); ok {
			if p := path.Join(x[1], rel); !slices.Contains(out, p) {
				out = append(out, p)
			}
		}
	}
	return out
}

// skip reports whether a search leaves out a file. For one that it does not
// look for, wanted is false, and skip only sees to it that the note on ask
// rules does not depend on what the search looks for, which would tell the
// names of the files.
func (l *place) skip(e entry, wanted bool) bool {
	if l.rules == nil || !wanted && (l.asked || len(l.asks) == 0) {
		return !wanted
	}
	paths := l.paths(e.real)
	if e.leads != "" {
		paths = append(paths, l.paths(e.leads)...)
	}
	r, _ := l.rules.Match(paths...)
	if r.Effect == keel.Ask {
		if slices.Contains(l.named, e.real) {
			return !wanted
		}
		l.asked = true
	}
	return !wanted || r.Effect != ""
}

func (l *place) note() (s string) {
	if l.asked {
		s = search.Unasked(l.asks)
	}
	if l.cut {
		s += fmt.Sprintf("\n[Not everything here was searched: there are more than %d files. Search again with a directory further down as the path.]\n", maxFiles)
	}
	return s
}

// hidden reports whether .gitignore files exclude a directory beneath the
// place, or one above it.
func (l *place) hidden(dir string) bool {
	if rel, ok := beneath(dir, l.real); !ok || rel == "" {
		return false
	}
	h, ok := l.ignored[dir]
	if !ok {
		h = l.hidden(path.Dir(dir)) || l.ignore.Ignored(dir, true)
		l.ignored[dir] = h
	}
	return h
}

func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// where returns find's arguments up to what it shall do with the files: it
// passes over .git, the kernel's directories, the ignored ones of l, and names
// with control characters, which could forge a listing.
func (l *place) where(depth string) string {
	var b strings.Builder
	b.WriteString(`find "$r" -mindepth 1 ` + depth + ` \( -type d -name .git -o -name '*[[:cntrl:]]*' -o -path /proc -o -path /sys -o -path /dev`)
	for _, p := range l.prunes {
		b.WriteString(" -o -path " + quote(globEscaper.Replace(p)))
	}
	b.WriteString(` \) -prune -o `)
	return b.String()
}

var globEscaper = strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`)

// list returns the files of the place that .gitignore files do not exclude, in
// lexical order. It returns none when the place is no directory. With links it
// finds out where links lead, if there are rules.
func (f *finder) list(ctx context.Context, tool string, l *place, links bool) ([]entry, error) {
	files, more, err := f.listOnce(ctx, tool, l, links, fewFiles)
	if err == nil && more {
		files, l.cut, err = f.listOnce(ctx, tool, l, links, maxFiles)
	}
	if err != nil {
		return nil, err
	}
	files = slices.DeleteFunc(files, func(e entry) bool {
		return l.hidden(path.Dir(e.real)) || l.ignore.Ignored(e.real, false)
	})
	order := strings.NewReplacer("/", "\x00")
	slices.SortFunc(files, func(a, b entry) int { return strings.Compare(order.Replace(a.rel), order.Replace(b.rel)) })
	return files, nil
}

// listOnce lists up to limit files, and says whether there are more. It learns
// what the place is, its .gitignore files and which directories they exclude.
//
// The listing is a list of parts that end in NUL: the kind of the place, the
// files, one a line, the directories near the top, the shallowest first, the
// links with where they lead, an empty part, and the .gitignore files, each
// with its directory.
func (f *finder) listOnce(ctx context.Context, tool string, l *place, links bool, limit int) (files []entry, more bool, err error) {
	line := `for c in find stat head tr; do command -v $c >/dev/null || exit 127; done
r=` + quote(l.real) + `
if [ -d "$r" ]; then printf 'dir\0'; elif [ -f "$r" ]; then printf 'file\0'; exit; else printf 'none\0'; exit; fi
` + l.where("") + `\( -type f -o -type l \) -exec stat -c '%f %s %Y %n' {} + | head -n ` + strconv.Itoa(limit+1) + `
printf '\0'
for n in 1 2 3 4; do ` + l.where("-maxdepth $n") + `-type d -print | head -n 2000; done
printf '\0'
`
	if links && l.rules != nil {
		line += l.where("") + `-type l -exec sh -c 'for f; do printf "%s\0%s\0" "$f" "$(readlink -f "$f")"; done' sh {} +
`
	}
	line += `printf '\0'
ignores() { printf '%s\0' "${1%/.gitignore}"; head -c 65536 "$1" | tr -d '\000'; printf '\0'; }
d=$r top=
while :; do
  if [ -e "$d/.git" ]; then top=$d; break; fi
  [ "$d" != / ] || break
  d=${d%/*}; d=${d:-/}
done
d=$r
while [ -n "$top" ] && [ "$d" != "$top" ]; do
  d=${d%/*}; d=${d:-/}
  [ ! -f "$d/.gitignore" ] || ignores "$d/.gitignore"
done
` + l.where("") + `-name .gitignore -type f -print | head -n 5000 | while IFS= read -r f; do ignores "$f"; done`
	out, err := f.run(ctx, tool, line)
	if err != nil {
		return nil, false, err
	}
	parts := strings.Split(out, "\x00")
	if l.kind = parts[0]; l.kind != "dir" && len(parts) > 1 {
		return nil, false, nil
	}
	if len(parts) < 5 {
		return nil, false, errListing
	}
	leads, rest := pairs(parts[3:])
	excludes, _ := pairs(rest)
	// Those of deeper directories win.
	slices.SortStableFunc(excludes, func(a, b [2]string) int { return cmp.Compare(len(a[0]), len(b[0])) })
	l.ignore, l.ignored = search.Ignore{}, map[string]bool{}
	for _, x := range excludes {
		l.ignore.Add(cmp.Or(x[0], "/"), x[1])
	}
	for dir := range strings.Lines(parts[2]) {
		if dir = strings.TrimSuffix(dir, "\n"); len(l.prunes) < maxPrunes && l.hidden(dir) && !l.hidden(path.Dir(dir)) && !slices.Contains(l.prunes, dir) {
			l.prunes = append(l.prunes, dir)
		}
	}
	at := map[string]string{}
	for _, x := range leads {
		at[x[0]] = strings.TrimSuffix(x[1], "\n")
	}
	n := 0
	for s := range strings.Lines(parts[1]) {
		n++
		fields := strings.SplitN(strings.TrimSuffix(s, "\n"), " ", 4)
		if len(fields) != 4 {
			return nil, false, errListing
		}
		mode, err1 := strconv.ParseUint(fields[0], 16, 32)
		size, err2 := strconv.ParseInt(fields[1], 10, 64)
		modified, err3 := strconv.ParseInt(fields[2], 10, 64)
		rel, ok := beneath(fields[3], l.real)
		if errors.Join(err1, err2, err3) != nil || !ok || path.Clean(fields[3]) != fields[3] {
			return nil, false, errListing
		}
		if n <= limit {
			files = append(files, entry{real: fields[3], rel: rel, link: mode&0xf000 != 0x8000, size: size, modified: time.Unix(modified, 0), leads: at[fields[3]]})
		}
	}
	return files, n > limit, nil
}

// pairs takes pairs from the front of parts, up to an empty part.
func pairs(parts []string) (list [][2]string, rest []string) {
	for len(parts) > 1 && parts[0] != "" {
		list, parts = append(list, [2]string{parts[0], parts[1]}), parts[2:]
	}
	return list, parts[min(1, len(parts)):]
}

var errListing = errors.New("the sandbox's list of files makes no sense; use Bash with find or grep")

// run runs a command of a search to its end and returns what it printed.
func (f *finder) run(ctx context.Context, tool, line string) (string, error) {
	// As with Bash, an abort must not leave a command that nobody knows of.
	startCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer stop()
	c, err := f.o.Sandbox.Start(startCtx, atoll.Run{Command: "exec 2>/dev/null\n" + line, Env: map[string]string{"LC_ALL": "C"}, Timeout: searchTimeout})
	if err != nil {
		return "", f.o.hide(startCtx, tool, err)
	}
	r := c.Stream(ctx, 0)
	defer r.Close()
	b, err := io.ReadAll(io.LimitReader(r, maxListing+1))
	if err != nil || len(b) > maxListing {
		cancelCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer stop()
		_ = c.Cancel(cancelCtx)
		if err != nil {
			return "", f.o.hide(ctx, tool, err)
		}
		return "", errTooMany
	}
	x, err := c.Result(ctx)
	switch {
	case err != nil:
		return "", f.o.hide(ctx, tool, err)
	case x.State == atoll.CommandTimedOut, x.Reason == "output_limit":
		return "", errTooMany
	case x.ExitCode != nil && *x.ExitCode == 127:
		return "", errors.New("the sandbox's image lacks find, stat, head, tr or grep; use Bash")
	case x.ExitCode == nil || *x.ExitCode < 0:
		return "", errors.New("the search ended before it was done. " + strings.TrimSpace(note(x)))
	}
	return string(b), nil
}

var errTooMany = errors.New("there are too many files to search here; search a directory further down, or use Bash")
