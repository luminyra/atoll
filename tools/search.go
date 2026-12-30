package tools

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"regexp/syntax"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/luminyra/keel"
	keeltools "github.com/luminyra/keel/tools"
	"github.com/luminyra/keel/tools/search"

	atoll "github.com/luminyra/atoll/sdk/go"
)

type globTool struct{ f *finder }

func (t *globTool) Spec() keel.ToolSpec { return keeltools.Glob(keeltools.Options{}).Spec() }

func (t *globTool) Scope(call *keel.Call) (keel.Scope, error) {
	g, err := search.NewGlob(call)
	if err != nil {
		return keel.Scope{}, err
	}
	sc, err := t.f.o.scope(call, "Glob", g.Path)
	if err != nil || len(g.Literals()) == 0 || call.ReadRules() == nil {
		return sc, err
	}
	// A pattern without wildcards names a file, for ask rules. For others,
	// the directory counts.
	ctx, stop := context.WithTimeout(context.Background(), scopeTimeout)
	defer stop()
	l, err := t.f.at(ctx, call, "Glob", g.Path)
	if err != nil {
		return keel.Scope{}, err
	}
	for _, p := range g.Literals() {
		if r, _ := l.rules.Match(l.paths(path.Join(l.real, p))...); r.Effect == keel.Ask {
			sc.Paths = append(sc.Paths, path.Join(l.name, p))
		}
	}
	return sc, nil
}

func (t *globTool) Run(ctx context.Context, call *keel.Call) (keel.Result, error) {
	g, err := search.NewGlob(call)
	if err != nil {
		return keel.Result{}, err
	}
	done, err := t.f.wait(ctx)
	if err != nil {
		return keel.Result{}, err
	}
	defer done()
	l, err := t.f.at(ctx, call, "Glob", g.Path)
	if err != nil {
		return keel.Result{}, err
	}
	for _, p := range g.Literals() {
		l.named = append(l.named, path.Join(l.real, p))
	}
	files, err := t.f.list(ctx, "Glob", l, true)
	if err != nil {
		return keel.Result{}, err
	}
	if l.kind != "dir" {
		return keel.Result{}, fmt.Errorf("%s is not a directory", l.name)
	}
	for _, e := range files {
		if !l.skip(e, g.Wants(e.rel)) {
			g.Add(path.Join(l.name, e.rel), e.modified)
		}
	}
	return g.Result(l.note()), nil
}

type grepTool struct{ f *finder }

func (t *grepTool) Spec() keel.ToolSpec { return keeltools.Grep(keeltools.Options{}).Spec() }

func (t *grepTool) Scope(call *keel.Call) (keel.Scope, error) {
	g, err := search.NewGrep(call)
	if err != nil {
		return keel.Scope{}, err
	}
	return t.f.o.scope(call, "Grep", g.Path)
}

const (
	// atOnce is how many files Grep downloads at a time, and maxDownloads how
	// many in all. From sift on, it first has the sandbox look for the ones
	// that may match.
	atOnce, sift, maxDownloads = 8, 32, 3000
)

func (t *grepTool) Run(ctx context.Context, call *keel.Call) (keel.Result, error) {
	g, err := search.NewGrep(call)
	if err != nil {
		return keel.Result{}, err
	}
	done, err := t.f.wait(ctx)
	if err != nil {
		return keel.Result{}, err
	}
	defer done()
	l, err := t.f.at(ctx, call, "Grep", g.Path)
	if err != nil {
		return keel.Result{}, err
	}
	files, err := t.f.list(ctx, "Grep", l, false)
	if err != nil {
		return keel.Result{}, err
	}
	var wanted []entry
	switch l.kind {
	case "dir":
		for _, e := range files {
			if !e.link && !l.skip(e, g.Wants(e.rel)) && e.size <= search.MaxFileBytes {
				wanted = append(wanted, e)
			}
		}
	case "file":
		if g.Wants(path.Base(l.name)) {
			wanted = []entry{{real: l.real}}
		}
	default:
		return keel.Result{}, fmt.Errorf("cannot search %s: it does not exist, or is no file or directory", l.name)
	}
	if len(wanted) > sift {
		if wanted, err = t.f.sift(ctx, l, g.Regexp, wanted); err != nil {
			return keel.Result{}, err
		}
	}
	note := l.note()
	if n := len(wanted); n > maxDownloads {
		wanted = wanted[:maxDownloads]
		note += fmt.Sprintf("\n[Only %d of the %d files that may match were searched. Use a more specific pattern, path or glob.]\n", maxDownloads, n)
	}
	for len(wanted) > 0 {
		batch := wanted[:min(len(wanted), atOnce)]
		wanted = wanted[len(batch):]
		contents, errs := make([][]byte, len(batch)), make([]error, len(batch))
		var wg sync.WaitGroup
		for i, e := range batch {
			wg.Go(func() { contents[i], errs[i] = t.f.text(ctx, e.real) })
		}
		wg.Wait()
		if err := errors.Join(errs...); err != nil {
			return keel.Result{}, t.f.o.hide(ctx, "Grep", err)
		}
		for i, e := range batch {
			g.Add(path.Join(l.name, e.rel), contents[i])
		}
	}
	return g.Result(note), nil
}

// text returns the content of a file, or none if it is binary, too large, or
// gone or unreadable by now.
func (f *finder) text(ctx context.Context, real string) ([]byte, error) {
	r, err := f.o.Sandbox.Download(ctx, real)
	if e, ok := errors.AsType[*atoll.Error](err); ok && (e.Status == 400 || e.Status == 404) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer r.Close()
	head := make([]byte, 8000)
	n, err := io.ReadFull(r, head)
	head = head[:n]
	if err == io.EOF || err == io.ErrUnexpectedEOF && n < len(head) {
		return head, nil
	}
	if err != nil && err != io.ErrUnexpectedEOF {
		return nil, err
	}
	if bytes.IndexByte(head, 0) >= 0 {
		return nil, nil
	}
	b, err := io.ReadAll(io.LimitReader(io.MultiReader(bytes.NewReader(head), r), search.MaxFileBytes+1))
	if err != nil || len(b) > search.MaxFileBytes {
		return nil, err
	}
	return b, nil
}

// sift returns the files that hold one of the texts without which re cannot
// match, or all if there are none such.
func (f *finder) sift(ctx context.Context, l *place, re *regexp.Regexp, files []entry) ([]entry, error) {
	texts, fold := needles(re)
	if len(texts) == 0 {
		return files, nil
	}
	var flags strings.Builder
	flags.WriteString("-lsF")
	if fold {
		flags.WriteString("i")
	}
	for _, s := range texts {
		flags.WriteString(" -e " + quote(s))
	}
	// -size counts blocks of 512 bytes.
	out, err := f.run(ctx, "Grep", "command -v grep >/dev/null || exit 127\nr="+quote(l.real)+"\n"+
		l.where("")+"-type f -size -"+strconv.Itoa(search.MaxFileBytes/512+1)+" -exec grep "+flags.String()+" {} +\nexit 0")
	if err != nil {
		return nil, err
	}
	found := map[string]bool{}
	for s := range strings.Lines(out) {
		found[strings.TrimSuffix(s, "\n")] = true
	}
	var some []entry
	for _, e := range files {
		if found[e.real] {
			some = append(some, e)
		}
	}
	return some, nil
}

// needles returns texts of which every match of re holds at least one, if it
// can tell, and whether their case does not matter.
func needles(re *regexp.Regexp) (texts []string, fold bool) {
	x, err := syntax.Parse(re.String(), syntax.Perl)
	if err != nil {
		return nil, false
	}
	texts = needed(x.Simplify(), &fold)
	if len(texts) > 50 {
		return nil, false
	}
	return texts, fold
}

func needed(x *syntax.Regexp, fold *bool) []string {
	switch x.Op {
	case syntax.OpLiteral:
		folded := x.Flags&syntax.FoldCase != 0
		// Lines are searched one by one. An invalid byte matches U+FFFD, and
		// in the C locale grep knows the two cases of ASCII letters only, not
		// that K and S have a third form.
		parts := strings.FieldsFunc(string(x.Rune), func(r rune) bool {
			return r < ' ' && r != '\t' || r == utf8.RuneError || folded && (r >= utf8.RuneSelf || strings.ContainsRune("kKsS", r))
		})
		best := ""
		for _, p := range parts {
			if len(p) > len(best) {
				best = p
			}
		}
		if len(best) < 2 {
			return nil
		}
		*fold = *fold || folded
		return []string{best}
	case syntax.OpCapture, syntax.OpPlus:
		return needed(x.Sub[0], fold)
	case syntax.OpRepeat:
		if x.Min > 0 {
			return needed(x.Sub[0], fold)
		}
	case syntax.OpConcat:
		var best []string
		for _, sub := range x.Sub {
			if s := needed(sub, fold); shortest(s) > shortest(best) {
				best = s
			}
		}
		return best
	case syntax.OpAlternate:
		var all []string
		for _, sub := range x.Sub {
			s := needed(sub, fold)
			if len(s) == 0 {
				return nil
			}
			all = append(all, s...)
		}
		return all
	}
	return nil
}

// shortest returns the length of the shortest text, 0 if there is none.
func shortest(texts []string) int {
	n := 0
	for i, s := range texts {
		if i == 0 || len(s) < n {
			n = len(s)
		}
	}
	return n
}
