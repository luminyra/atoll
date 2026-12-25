package tools

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/luminyra/keel"
	"github.com/luminyra/keel/keeltest"
	"github.com/luminyra/loom"
)

// linuxTools returns a directory with a stat that takes the arguments of
// Linux's, on a Mac.
func linuxTools(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if runtime.GOOS == "darwin" {
		if err := os.WriteFile(filepath.Join(dir, "stat"), []byte("#!/bin/sh\nshift 2\nexec /usr/bin/stat -f '%Xp %z %m %N' \"$@\"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func (h *harness) write(files map[string]string) {
	h.t.Helper()
	for name, content := range files {
		name = filepath.Join(h.root, name)
		if err := errors.Join(os.MkdirAll(filepath.Dir(name), 0o700), os.WriteFile(name, []byte(content), 0o600)); err != nil {
			h.t.Fatal(err)
		}
	}
}

func (h *harness) tree() {
	h.write(map[string]string{
		"work/.git/config": "hello", "work/.gitignore": "*.log\n/build/\nnode_modules/\n!keep.log\n",
		"work/main.go": "package main\n\nfunc Hello() {}\n", "work/app.log": "hello", "work/keep.log": "hello\r\n",
		"work/build/out.go": "hello", "work/src/build/inner.go": "package inner // HELLO\n", "work/src/.gitignore": "gen/\n",
		"work/src/gen/g.go": "hello", "work/src/a b.ts": "say hello\nbye\n", "work/src/it's.tsx": "x\x00hello", "work/node_modules/m/i.js": "hello",
		"work/src/-e": "nothing", "work/src/bad\nname": "hello", "outside/o.go": "hello",
	})
	if err := os.Symlink("../outside", filepath.Join(h.root, "work/out")); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) globbed(t *testing.T, args m) []string {
	t.Helper()
	got, failed := h.run(t.Context(), "Glob", args)
	if failed {
		t.Fatalf("%v: %s", args, got)
	}
	var list []string
	for s := range strings.Lines(got) {
		if s = strings.TrimSuffix(s, "\n"); strings.HasPrefix(s, "/") {
			list = append(list, s)
		}
	}
	slices.Sort(list)
	return list
}

func TestGlob(t *testing.T) {
	h := setup(t)
	h.tree()
	for _, tc := range []struct {
		args m
		want string
	}{
		{m{"pattern": "**/*.go"}, "/work/main.go /work/src/build/inner.go"},
		{m{"pattern": "*"}, "/work/.gitignore /work/keep.log /work/main.go /work/out"},
		{m{"pattern": "src/*.{ts,tsx}"}, "/work/src/a b.ts /work/src/it's.tsx"},
		{m{"pattern": "/work/src/*.ts"}, "/work/src/a b.ts"},
		// Those of the directories above count.
		{m{"pattern": "**", "path": "src"}, "/work/src/-e /work/src/.gitignore /work/src/a b.ts /work/src/build/inner.go /work/src/it's.tsx"},
		{m{"pattern": "*.go", "path": "out"}, "/work/out/o.go"},
		{m{"pattern": "*.nothing"}, ""},
	} {
		if got := strings.Join(h.globbed(t, tc.args), " "); got != tc.want {
			t.Errorf("%v: %s, want %s", tc.args, got, tc.want)
		}
	}
	h.expect(t, false, "No files found.", "Glob", m{"pattern": "*.nothing"})
	h.expect(t, true, "/work/main.go is not a directory", "Glob", m{"pattern": "*", "path": "main.go"})
	h.expect(t, true, "/work/none is not a directory", "Glob", m{"pattern": "*", "path": "none"})
	h.expect(t, true, "pattern is required", "Glob", m{})
	// The latest first.
	now := time.Now()
	if err := os.Chtimes(filepath.Join(h.root, "work/src/build/inner.go"), now, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	h.expect(t, false, "/work/src/build/inner.go\n/work/main.go\n", "Glob", m{"pattern": "**/*.go"})
}

func TestGrep(t *testing.T) {
	h := setup(t)
	h.tree()
	for _, tc := range []struct {
		args m
		want string
	}{
		{m{"pattern": "hello"}, "Found 2 files\n/work/keep.log\n/work/src/a b.ts\n"},
		{m{"pattern": "hello", "-i": true, "type": "go"}, "Found 2 files\n/work/main.go\n/work/src/build/inner.go\n"},
		{m{"pattern": "hello$", "output_mode": "content", "-A": 1}, "/work/keep.log:1:hello\n/work/src/a b.ts:1:say hello\n/work/src/a b.ts-2-bye\n"},
		{m{"pattern": "func", "path": "main.go", "output_mode": "count"}, "Found 1 matches in 1 files\n/work/main.go:1\n"},
		{m{"pattern": "main.*Hello", "multiline": true, "output_mode": "count"}, "Found 1 matches in 1 files\n/work/main.go:1\n"},
		{m{"pattern": "hello", "path": "out"}, "Found 1 files\n/work/out/o.go\n"},
		{m{"pattern": "hello", "path": "main.go", "glob": "*.ts"}, "No matches found."},
		{m{"pattern": "nothing here"}, "No matches found."},
	} {
		if got, failed := h.run(t.Context(), "Grep", tc.args); failed || got != tc.want {
			t.Errorf("%v: %q, want %q", tc.args, got, tc.want)
		}
	}
	h.expect(t, true, "invalid regular expression", "Grep", m{"pattern": "("})
	h.expect(t, true, "cannot search /work/none", "Grep", m{"pattern": "x", "path": "none"})
}

// Of many files, only those are downloaded that may match.
func TestGrepSifts(t *testing.T) {
	h := setup(t)
	files := map[string]string{}
	for i := range 200 {
		files[fmt.Sprintf("work/f%03d.txt", i)] = fmt.Sprintf("this is number %d\nKelvin\n", i)
	}
	files["work/odd.txt"] = "the \u212aelvin sign\n" // which (?i)k matches
	h.write(files)
	h.expect(t, false, "Found 1 files\n/work/f123.txt\n", "Grep", m{"pattern": `number\s+123`})
	if n := h.downloads.Swap(0); n > 201 {
		t.Errorf("%d downloads", n)
	}
	h.expect(t, false, "Found 1 files\n/work/f123.txt\n", "Grep", m{"pattern": `(is|was) number 12[3]$`})
	h.downloads.Store(0)
	h.expect(t, false, "Found 1 files\n/work/odd.txt\n", "Grep", m{"pattern": `the kelvin sign`, "-i": true})
	if n := h.downloads.Load(); n != 1 {
		t.Errorf("%d downloads", n)
	}
	h.expect(t, false, "No matches found.", "Grep", m{"pattern": "it's no 'number'"})
}

func TestNeedles(t *testing.T) {
	for expr, want := range map[string]string{
		"hello": "[hello] false", "(?i)Hello": "[HELLO] true", `func \w+Name\(`: "[func ] false", "foo|barbaz": "[foo barbaz] false",
		"foo|.*": "[] false", "(abc)+x?": "[abc] false", "(abc)*": "[] false", "(?s)one\ntwo.*": "[one] false", "a.b": "[] false",
		"(?i)task": "[TA] true", "(?i)ékk": "[] false", "x{0,3}yy": "[yy] false", "[ab]cd": "[cd] false",
	} {
		texts, fold := needles(regexp.MustCompile(expr))
		if got := fmt.Sprint(texts, " ", fold); !strings.EqualFold(strings.ReplaceAll(got, "  ", " "), want) {
			t.Errorf("%s: %s, want %s", expr, got, want)
		}
	}
}

// Whatever runs in the sandbox can forge a list.
func TestForgedList(t *testing.T) {
	h := setup(t)
	for _, out := range []string{
		"", "dir", `dir\0x\0\0\0`, `dir\0zz 1 2 /work/a\n\0\0\0`, `dir\08180 1 2 /etc/passwd\n\0\0\0`, `dir\08180 1 2 /work/../etc/passwd\n\0\0\0`,
	} {
		if err := os.WriteFile(filepath.Join(h.bin, "head"), []byte("#!/bin/sh\n[ -e "+h.bin+"/once ] && exit; touch "+h.bin+"/once\nprintf '"+strings.TrimPrefix(out, `dir\0`)+"'\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		_ = os.Remove(filepath.Join(h.bin, "once"))
		if got, _ := h.run(t.Context(), "Glob", m{"pattern": "**"}); strings.Contains(got, "passwd") {
			t.Errorf("%q: %q", out, got)
		}
	}
}

// A sandbox runs few commands at once: searches must not use them up.
func TestSearchesTakeTurns(t *testing.T) {
	h := setup(t)
	h.tree()
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			if got, failed := h.run(t.Context(), "Grep", m{"pattern": "hello"}); failed || !strings.Contains(got, "Found 2 files") {
				t.Error(got)
			}
		})
	}
	wg.Wait()
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := 1; i < len(h.commands); i++ {
		if h.commands[i].result.StartedAt.Before(*h.commands[i-1].result.FinishedAt) {
			t.Fatal("two searches ran at once")
		}
	}
}

// TestSearchRules: files that rules keep from Read do not show in a search,
// by whatever path the rule or the search knows them.
func TestSearchRules(t *testing.T) {
	h := setup(t)
	h.write(map[string]string{"work/.env": "SECRET=1", "work/sub/.env": "SECRET=1", "work/keys/k": "SECRET=1", "work/fine": "no SECRET", "outside/x": "SECRET=1"})
	if err := errors.Join(os.Symlink(".env", filepath.Join(h.root, "work/notes")), os.Symlink("work", filepath.Join(h.root, "home"))); err != nil {
		t.Fatal(err)
	}
	const grep, glob = `{"pattern":"SECRET"}`, `{"pattern":"**"}`
	for _, tc := range []struct {
		effect          keel.Effect
		rule, dir       string
		tool, args      string
		shows, hides    string
		waits, mentions bool
	}{
		{keel.Deny, "Read(.env)", "/work", "Grep", grep, "/work/fine /work/keys/k", ".env notes", false, false},
		{keel.Deny, "Read(.env)", "/work", "Glob", glob, "/work/fine /work/keys/k", ".env notes", false, false},
		{keel.Deny, "Read(keys)", "/work", "Grep", grep, "/work/fine /work/.env", "keys", false, false},
		{keel.Deny, "Grep(keys/**)", "/work", "Grep", grep, "/work/fine", "keys", false, false},
		{keel.Deny, "Read(//work/keys/**)", "/home", "Grep", grep, "/home/fine", "keys", false, false},
		{keel.Deny, "Read(//work/.env)", "/home", "Glob", glob, "/home/fine /home/sub/.env", "/home/.env notes", false, false},
		{keel.Deny, "Read(.env)", "/work", "Grep", `{"pattern":"SECRET","path":".env"}`, "denied by rule", "Found", false, false},
		{keel.Ask, "Read(keys/**)", "/work", "Grep", grep, "/work/fine needs", "/work/keys", false, true},
		{keel.Ask, "Read(keys/**)", "/work", "Grep", `{"pattern":"nothing"}`, "No needs", "/work/keys", false, true},
		{keel.Ask, "Read(keys/k)", "/work", "Glob", `{"pattern":"keys/k"}`, "", "/work/keys/k", true, false},
	} {
		rule, err := keel.ParseRule(tc.effect, tc.rule)
		if err != nil {
			t.Fatal(err)
		}
		model := keeltest.New(keeltest.Reply{Calls: []loom.ToolCall{keeltest.Call(tc.tool, tc.args)}}, keeltest.Reply{Text: "done"})
		agent := &keel.Agent{Model: model, Tools: []keel.Tool{h.tools[tc.tool]}, Dir: tc.dir, Policy: keel.Policy{Mode: keel.ModeDontAsk, Rules: []keel.Rule{rule}}}
		s, err := agent.Open(t.Context(), "search")
		if err != nil {
			t.Fatal(err)
		}
		run, err := s.Submit(t.Context(), keel.Input{Text: "go"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := run.Wait(t.Context()); err != nil {
			t.Fatal(err)
		}
		messages := model.Requests()[1].Messages
		b, _ := json.Marshal(messages[len(messages)-1])
		text := string(b)
		for s := range strings.FieldsSeq(tc.shows) {
			if !strings.Contains(text, s) {
				t.Errorf("%s of %s in %s does not show %s: %s", tc.tool, tc.rule, tc.dir, s, text)
			}
		}
		for s := range strings.FieldsSeq(tc.hides) {
			if strings.Contains(text, s) && !tc.waits {
				t.Errorf("%s of %s in %s shows %s: %s", tc.tool, tc.rule, tc.dir, s, text)
			}
		}
		if strings.Contains(text, "needs approval. To ask") != tc.mentions || tc.waits && !strings.Contains(text, "denied") {
			t.Errorf("%s of %s: %s", tc.tool, tc.rule, text)
		}
	}
}
