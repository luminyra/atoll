package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/luminyra/keel"
	"github.com/luminyra/keel/keeltest"
	"github.com/luminyra/loom"

	atoll "github.com/luminyra/atoll/sdk/go"
)

// box is an atoll with one sandbox: a directory of this machine, whose
// commands sh runs.
type box struct {
	t    *testing.T
	root string
	// bin comes first in the PATH of commands.
	bin string
	// downloads counts the files read.
	downloads atomic.Int32

	mu       sync.Mutex
	commands []*running
	// override replaces the answer about a command.
	override string
}

type running struct {
	result atoll.Result
	out    []byte
	cancel context.CancelFunc
	line   string
	env    map[string]string
}

func (r *running) Write(p []byte) (int, error) { r.out = append(r.out, p...); return len(p), nil }

func (b *box) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/v1/leases/s1/"), "/")
	answer := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	name := filepath.Join(b.root, r.URL.Query().Get("path"))
	var c *running
	if r.Method+" "+strings.Join(parts, "/") == "GET files/real" {
		real, err := b.real(name)
		if err != nil {
			w.WriteHeader(404)
			return
		}
		answer(m{"path": real})
		return
	}
	if len(parts) > 1 {
		b.mu.Lock()
		if i, err := strconv.Atoi(parts[1]); err == nil && i < len(b.commands) {
			c = b.commands[i]
		}
		b.mu.Unlock()
		if c == nil {
			w.WriteHeader(403)
			return
		}
	}
	switch r.Method + " " + parts[0] + strings.Join(parts[min(2, len(parts)):], "") {
	case "GET files":
		b.downloads.Add(1)
		data, err := os.ReadFile(name)
		if errors.Is(err, os.ErrNotExist) {
			w.WriteHeader(404)
			return
		}
		_, _ = w.Write(data)
	case "PUT files":
		_ = os.MkdirAll(filepath.Dir(name), 0o700)
		data, _ := io.ReadAll(r.Body)
		_ = os.WriteFile(name, data, 0o600)
		w.WriteHeader(204)
	case "POST commands":
		var in struct {
			Command string            `json:"command"`
			Dir     string            `json:"dir"`
			Env     map[string]string `json:"env"`
			Timeout int64             `json:"timeout_seconds"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		ctx, cancel := context.WithTimeout(context.Background(), time.Duration(in.Timeout)*time.Second)
		b.mu.Lock()
		now := time.Now()
		c := &running{result: atoll.Result{ID: strconv.Itoa(len(b.commands)), State: atoll.CommandRunning, StartedAt: &now, TimeoutSeconds: in.Timeout}, cancel: cancel, line: in.Command, env: in.Env}
		initial := c.result
		b.commands = append(b.commands, c)
		b.mu.Unlock()
		// Searches name paths of the sandbox: here they are beneath root.
		line := strings.NewReplacer("\nr='/", "\nr='"+b.root+"/", " -path '/", " -path '"+b.root+"/").Replace(in.Command)
		cmd := exec.CommandContext(ctx, "sh", "-c", "exec 2>&1\n"+line)
		cmd.Env = append(os.Environ(), "PATH="+b.bin+":"+os.Getenv("PATH"))
		cmd.Dir, cmd.WaitDelay = filepath.Join(b.root, in.Dir), 100*time.Millisecond
		pipe, _ := cmd.StdoutPipe()
		if err := cmd.Start(); err != nil {
			b.t.Error(err)
		}
		go func() {
			buf, raw := make([]byte, 64<<10), []byte{}
			for {
				n, err := pipe.Read(buf)
				b.mu.Lock()
				raw = append(raw, buf[:n]...)
				// A piece may end within the root's name.
				keep := 0
				for k := 1; err == nil && k < len(b.root) && k <= len(raw); k++ {
					if strings.HasSuffix(string(raw), b.root[:k]) {
						keep = k
					}
				}
				_, _ = c.Write(bytes.ReplaceAll(raw[:len(raw)-keep], []byte(b.root), nil))
				raw = bytes.Clone(raw[len(raw)-keep:])
				b.mu.Unlock()
				if err != nil {
					break
				}
			}
			_ = cmd.Wait()
			b.mu.Lock()
			defer b.mu.Unlock()
			end, code := time.Now(), cmd.ProcessState.ExitCode()
			c.result.FinishedAt, c.result.ExitCode = &end, &code
			switch {
			case errors.Is(ctx.Err(), context.DeadlineExceeded):
				c.result.State = atoll.CommandTimedOut
			case ctx.Err() != nil:
				c.result.State = atoll.CommandCanceled
			case code == 0:
				c.result.State = atoll.CommandSucceeded
			default:
				c.result.State = atoll.CommandFailed
			}
		}()
		answer(initial)
	case "GET commands":
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.override != "" {
			_, _ = io.WriteString(w, b.override)
			return
		}
		answer(c.result)
	case "GET commandsoutput":
		from, _ := strconv.Atoi(r.URL.Query().Get("cursor"))
		wait, _ := time.ParseDuration(r.URL.Query().Get("wait"))
		for deadline := time.Now().Add(wait); ; time.Sleep(10 * time.Millisecond) {
			b.mu.Lock()
			out, done := c.out[from:], c.result.Done()
			out = out[:min(len(out), 256<<10)]
			b.mu.Unlock()
			if len(out) > 0 || done || time.Now().After(deadline) {
				answer(atoll.Output{Data: out, Cursor: int64(from + len(out)), Done: done && len(out) == 0})
				return
			}
		}
	case "POST commandscancel":
		c.cancel()
		w.WriteHeader(204)
	default:
		b.t.Errorf("%s %s", r.Method, r.URL)
	}
}

// real is what atoll finds with readlink.
func (b *box) real(name string) (string, error) {
	rest := ""
	for {
		if _, err := os.Lstat(name); err == nil {
			break
		}
		name, rest = filepath.Dir(name), filepath.Join(filepath.Base(name), rest)
	}
	name, err := filepath.EvalSymlinks(name)
	return filepath.Join("/", strings.TrimPrefix(name, b.root), rest), err
}

type harness struct {
	*box
	tools map[string]keel.Tool
	state keel.State
}

func setup(t *testing.T) *harness {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	b := &box{t: t, root: root, bin: linuxTools(t)}
	if err := os.Mkdir(filepath.Join(b.root, "work"), 0o700); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(b)
	t.Cleanup(srv.Close)
	c, err := atoll.New(atoll.Config{URL: srv.URL, Token: func(context.Context) (string, error) { return "tok", nil }, Retry: -1})
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{box: b, tools: map[string]keel.Tool{}}
	for _, tool := range All(Options{Sandbox: c.Sandbox("s1"), Env: map[string]string{"CI": "1"}}) {
		h.tools[tool.Spec().Name] = tool
		if !json.Valid(tool.Spec().Schema) {
			t.Errorf("%s: schema", tool.Spec().Name)
		}
	}
	return h
}

func (h *harness) call(name string, args map[string]any) *keel.Call {
	b, _ := json.Marshal(args)
	return &keel.Call{Name: name, Args: b, Dir: "/work", State: &h.state, Progress: func(string) {}}
}

// run returns what the model sees, and whether it is an error.
func (h *harness) run(ctx context.Context, name string, args map[string]any) (string, bool) {
	r, err := h.tools[name].Run(ctx, h.call(name, args))
	if err != nil {
		return err.Error(), true
	}
	return r.Content[0].Text, r.IsError
}

func (h *harness) expect(t *testing.T, failed bool, want, name string, args map[string]any) string {
	t.Helper()
	got, isError := h.run(t.Context(), name, args)
	if isError != failed || !strings.Contains(got, want) {
		t.Errorf("%s %v: error %v, %q; want %v, %q", name, args, isError, got[:min(len(got), 400)], failed, want)
	}
	return got
}

type m = map[string]any

func TestFiles(t *testing.T) {
	h := setup(t)
	h.expect(t, true, "does not exist", "Read", m{"file_path": "a.txt"})
	h.expect(t, false, "Created /work/sub/a.txt (12 bytes).", "Write", m{"file_path": "sub/a.txt", "content": "one\ntwo\ntwo\n"})
	h.expect(t, false, "     2\ttwo\n", "Read", m{"file_path": "/work/sub/../sub/a.txt"})
	h.expect(t, true, "occurs 2 times", "Edit", m{"file_path": "sub/a.txt", "old_string": "two", "new_string": "2"})
	h.expect(t, false, "2 replacements", "Edit", m{"file_path": "sub/a.txt", "old_string": "two", "new_string": "2", "replace_all": true})
	h.expect(t, true, "was not found", "Edit", m{"file_path": "sub/a.txt", "old_string": "three", "new_string": "3"})
	name := filepath.Join(h.root, "work/sub/a.txt")
	if b, _ := os.ReadFile(name); string(b) != "one\n2\n2\n" {
		t.Errorf("content %q", b)
	}

	// Somebody else, such as a command, changes it.
	_ = os.WriteFile(name, []byte("one\nnew\n"), 0o600)
	h.expect(t, true, "changed since it was read", "Write", m{"file_path": "sub/a.txt", "content": "x"})
	h.expect(t, false, "The file changed since you read it", "Edit", m{"file_path": "sub/a.txt", "old_string": "one", "new_string": "1"})
	if b, _ := os.ReadFile(name); string(b) != "1\nnew\n" {
		t.Errorf("content %q", b)
	}

	_ = os.WriteFile(filepath.Join(h.root, "work/b.txt"), []byte("a\r\nb\r\n"), 0o600)
	h.expect(t, true, "has not been read", "Edit", m{"file_path": "b.txt", "old_string": "a", "new_string": "b"})
	h.expect(t, true, "has not been read", "Write", m{"file_path": "b.txt", "content": "b"})
	h.expect(t, false, "     1\ta\n     2\tb\n", "Read", m{"file_path": "b.txt"})
	h.expect(t, false, "1 replacement.", "Edit", m{"file_path": "b.txt", "old_string": "a\nb", "new_string": "c\nd"})
	if b, _ := os.ReadFile(filepath.Join(h.root, "work/b.txt")); string(b) != "c\r\nd\r\n" {
		t.Errorf("content %q", b)
	}
	h.expect(t, false, "Updated", "Write", m{"file_path": "b.txt", "content": ""})
	h.expect(t, false, "empty", "Read", m{"file_path": "b.txt"})

	_ = os.WriteFile(filepath.Join(h.root, "work/bin"), []byte{0, 1, 2}, 0o600)
	h.expect(t, true, "not UTF-8 text", "Read", m{"file_path": "bin"})
	_ = os.WriteFile(filepath.Join(h.root, "work/big"), make([]byte, maxFile+1), 0o600)
	h.expect(t, true, "larger than 10 MiB", "Read", m{"file_path": "big"})
	for _, a := range []m{{"file_path": ""}, {"file_path": "a", "offset": -1}, {"file_path": "a", "limit": -1}, {"path": "a"}} {
		h.expect(t, true, "invalid arguments", "Read", a)
	}
	h.expect(t, true, "invalid arguments", "Write", m{"content": "a"})
	for _, a := range []m{{"old_string": "a", "new_string": "b"}, {"file_path": "a", "new_string": "b"}, {"file_path": "a", "old_string": "b", "new_string": "b"}} {
		h.expect(t, true, "invalid arguments", "Edit", a)
	}
}

func TestReadInParts(t *testing.T) {
	h := setup(t)
	var b strings.Builder
	for i := range 3000 {
		fmt.Fprintf(&b, "line %d\n", i+1)
	}
	b.WriteString(strings.Repeat("é", 1500) + "\n")
	_ = os.WriteFile(filepath.Join(h.root, "work/long"), []byte(b.String()), 0o600)
	h.expect(t, false, "[Showing lines 1-2000 of 3001. Use offset=2001 to continue.]", "Read", m{"file_path": "long"})
	h.expect(t, false, "  2999\tline 2999\n  3000\tline 3000\n\n[Showing lines 2999-3000", "Read", m{"file_path": "long", "offset": 2999, "limit": 2})
	h.expect(t, false, strings.Repeat("é", 1000)+"… [line truncated]", "Read", m{"file_path": "long", "offset": 3001})
	h.expect(t, true, "past the end", "Read", m{"file_path": "long", "offset": 3002})
	_ = os.WriteFile(filepath.Join(h.root, "work/wide"), []byte(strings.Repeat(strings.Repeat("x", 1999)+"\n", 100)), 0o600)
	if got := h.expect(t, false, "of 100. Use offset=", "Read", m{"file_path": "wide"}); len(got) > maxText+200 {
		t.Errorf("%d bytes shown", len(got))
	}
}

func TestBash(t *testing.T) {
	h := setup(t)
	h.expect(t, false, "Exit code: 0\nWall time: ", "Bash", m{"command": "pwd"})
	h.expect(t, false, "/work\n", "Bash", m{"command": "pwd"})
	h.expect(t, false, "(no output)", "Bash", m{"command": "true"})
	h.expect(t, true, "Exit code: 3\n", "Bash", m{"command": "echo oops >&2; exit 3"})
	h.expect(t, true, "timed out after 1s and was killed", "Bash", m{"command": "echo before; exec sleep 9", "timeout": 1000})
	got := h.expect(t, false, "Output: (cut to the last 30000 characters)\n", "Bash", m{"command": "yes 0123456789 | head -c 200000; echo; echo last"})
	if !strings.HasSuffix(got, "\nlast\n") || len(got) > maxChars+200 {
		t.Errorf("%d bytes, end %q", len(got), got[len(got)-20:])
	}
	for _, a := range []m{{"command": " "}, {"command": "a", "timeout": -1}, {"command": "a", "timeout": 600001}} {
		h.expect(t, true, "invalid arguments", "Bash", a)
	}
	if c := h.commands[0]; c.env["CI"] != "1" || c.env["PAGER"] != "cat" {
		t.Errorf("environment %v", c.env)
	}

	var progress strings.Builder
	call := h.call("Bash", m{"command": "echo a; sleep 0.5; echo b"})
	call.Progress = func(s string) { fmt.Fprintf(&progress, "[%s]", s) }
	if _, err := h.tools["Bash"].Run(t.Context(), call); err != nil || progress.String() != "[a\n][b\n]" {
		t.Errorf("progress %q, %v", progress.String(), err)
	}

	for answer, want := range map[string]string{
		`{"state":"unknown","reason":"lost"}`:                       "Look at what it should have done",
		`{"state":"failed","reason":"not_started"}`:                 "could not start the command",
		`{"state":"failed","reason":"output_limit","exit_code":-1}`: "printed too much",
		`{"state":"unknown","reason":"sandbox_ended"}`:              "The sandbox ended",
		`{"state":"canceled","exit_code":-1}`:                       "was killed",
	} {
		h.override = answer
		h.expect(t, true, want, "Bash", m{"command": "true"})
	}
}

// TestAbort checks that an aborted call kills its command.
func TestAbort(t *testing.T) {
	h := setup(t)
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	got, failed := h.run(ctx, "Bash", m{"command": "echo before; exec sleep 30"})
	if !failed || !strings.Contains(got, "aborted.\n") || !strings.Contains(got, "before") {
		t.Errorf("%v %q", failed, got)
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		h.mu.Lock()
		state := h.commands[0].result.State
		h.mu.Unlock()
		if state == atoll.CommandCanceled {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the command is %s", state)
		}
	}
}

func TestBackground(t *testing.T) {
	h := setup(t)
	h.expect(t, false, `BashOutput {"bash_id": "0"}`, "Bash", m{"command": "echo one; echo two; sleep 1; echo three; exit 4", "run_in_background": true})
	if got := h.commands[0].result.TimeoutSeconds; got != 3600 {
		t.Errorf("timeout %d", got)
	}
	time.Sleep(300 * time.Millisecond)
	if got := h.expect(t, false, "Status: running\nOutput:\ntwo\n", "BashOutput", m{"bash_id": "0", "filter": "^two$"}); strings.Contains(got, "one") {
		t.Errorf("filtered %q", got)
	}
	h.expect(t, false, "(no output)", "BashOutput", m{"bash_id": "0"})
	time.Sleep(1200 * time.Millisecond)
	if got := h.expect(t, false, "Status: failed, exit code 4\nOutput:\nthree\n", "BashOutput", m{"bash_id": "0"}); strings.Contains(got, "two") {
		t.Errorf("read twice: %q", got)
	}
	// A session that was resumed knows its shells still.
	h.state = keel.State{}
	h.expect(t, false, "one\ntwo\nthree\n", "BashOutput", m{"bash_id": "0"})

	h.expect(t, false, "Started", "Bash", m{"command": "exec sleep 30", "run_in_background": true})
	h.expect(t, false, "Killed shell 1.", "KillShell", m{"shell_id": "1"})
	time.Sleep(300 * time.Millisecond)
	h.expect(t, false, "Status: canceled", "BashOutput", m{"bash_id": "1"})
	h.expect(t, true, "no background shell", "BashOutput", m{"bash_id": "9"})
	h.expect(t, true, "no background shell", "KillShell", m{"shell_id": "9"})
}

// TestRules runs an agent whose rules, written for keel's own tools, decide
// what reaches the sandbox.
func TestRules(t *testing.T) {
	h := setup(t)
	_ = os.WriteFile(filepath.Join(h.root, "work/.env"), []byte("SECRET=1"), 0o600)
	var rules []keel.Rule
	for _, r := range []struct {
		effect keel.Effect
		rule   string
	}{{keel.Allow, "Bash(echo *)"}, {keel.Deny, "Bash(rm *)"}, {keel.Deny, "Read(.env)"}, {keel.Allow, "Write(out/**)"}} {
		rule, err := keel.ParseRule(r.effect, r.rule)
		if err != nil {
			t.Fatal(err)
		}
		rules = append(rules, rule)
	}
	model := keeltest.New(
		keeltest.Reply{Calls: []loom.ToolCall{
			keeltest.Call("Bash", `{"command":"echo fine > ran"}`),
			keeltest.Call("Bash", `{"command":"echo x && rm -rf ran"}`),
			keeltest.Call("Bash", `{"command":"touch unasked"}`),
			keeltest.Call("Read", `{"file_path":".env"}`),
			keeltest.Call("Write", `{"file_path":"/work/out/a","content":"a"}`),
			keeltest.Call("Write", `{"file_path":"/work/b","content":"b"}`),
		}},
		keeltest.Reply{Text: "done"},
	)
	var tools []keel.Tool
	for _, tool := range h.tools {
		tools = append(tools, tool)
	}
	agent := &keel.Agent{Model: model, Tools: tools, Dir: "/work", Policy: keel.Policy{Rules: rules}}
	s, err := agent.Open(t.Context(), "demo")
	if err != nil {
		t.Fatal(err)
	}
	run, err := s.Submit(t.Context(), keel.Input{Text: "go"})
	if err != nil {
		t.Fatal(err)
	}
	if out, err := run.Wait(t.Context()); err != nil || out.Text != "done" {
		t.Fatalf("%+v %v", out, err)
	}
	for name, want := range map[string]bool{"ran": true, "unasked": false, "out/a": true, "b": false} {
		if _, err := os.Stat(filepath.Join(h.root, "work", name)); (err == nil) != want {
			t.Errorf("%s exists: %v", name, err == nil)
		}
	}
	for _, r := range model.Requests()[1].Messages {
		if b, _ := json.Marshal(r); strings.Contains(string(b), "SECRET") {
			t.Error("a denied file was read")
		}
	}
}

// TestLinks checks that rules see where a link leads, and that a call uses
// the file the rules were asked about.
func TestLinks(t *testing.T) {
	h := setup(t)
	at := func(p string) string { return filepath.Join(h.root, p) }
	for _, err := range []error{
		os.WriteFile(at("work/.env"), []byte("SECRET=1"), 0o600), os.WriteFile(at("work/fine"), []byte("fine"), 0o600),
		os.Mkdir(at("work/etc"), 0o700), os.Mkdir(at("outside"), 0o700),
		os.Symlink(".env", at("work/notes")), os.Symlink("../outside", at("work/out")), os.Symlink("nowhere/at/all", at("work/gone")),
		os.Symlink("work", at("home")),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	scope := func(tool, dir, file string) keel.Scope {
		t.Helper()
		call := h.call(tool, map[string]m{
			"Read": {"file_path": file}, "Write": {"file_path": file, "content": ""}, "Edit": {"file_path": file, "old_string": "a", "new_string": "b"},
		}[tool])
		call.Dir = dir
		sc, err := h.tools[tool].(keel.Scoper).Scope(call)
		if err != nil {
			t.Errorf("%s %s: %v", tool, file, err)
		}
		return sc
	}
	for _, tool := range []string{"Read", "Write", "Edit"} {
		for _, tc := range []struct{ dir, file, want, aliases string }{
			{"/work", "fine", "[/work/fine]", "[]"},
			{"/work", "notes", "[/work/notes /work/.env]", "[]"},
			{"/work", "out/new/a", "[/work/out/new/a /outside/new/a]", "[]"},
			// The working directory is a link itself.
			{"/home", "fine", "[/home/fine]", "[/work/fine]"},
			{"/home", "notes", "[/home/notes /home/.env]", "[/work/.env]"},
			{"/home", "/work/fine", "[/work/fine]", "[]"},
		} {
			sc := scope(tool, tc.dir, tc.file)
			if fmt.Sprint(sc.Paths) != tc.want || fmt.Sprint(sc.Aliases) != tc.aliases || tool == "Edit" && !slices.Equal(sc.Reads, slices.Concat(sc.Paths, sc.Aliases)) {
				t.Errorf("%s %s in %s: %+v; want %s", tool, tc.file, tc.dir, sc, tc.want)
			}
		}
	}
	if _, err := h.tools["Read"].(keel.Scoper).Scope(h.call("Read", m{"file_path": "gone"})); err == nil || !strings.Contains(err.Error(), "leads through a link to nowhere") {
		t.Errorf("a link that leads nowhere: %v", err)
	}

	// The link moves between the check and the call.
	if err := errors.Join(os.Remove(at("work/notes")), os.Symlink("fine", at("work/notes"))); err != nil {
		t.Fatal(err)
	}
	call := h.call("Read", m{"file_path": "notes"})
	call.ID = "moved"
	if _, err := h.tools["Read"].(keel.Scoper).Scope(call); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.Remove(at("work/notes")), os.Symlink(".env", at("work/notes"))); err != nil {
		t.Fatal(err)
	}
	if r, err := h.tools["Read"].Run(t.Context(), call); err != nil || !strings.Contains(r.Content[0].Text, "fine") {
		t.Errorf("%+v, %v", r, err)
	}

	deny, err := keel.ParseRule(keel.Deny, "Read(.env)")
	if err != nil {
		t.Fatal(err)
	}
	model := keeltest.New(
		keeltest.Reply{Calls: []loom.ToolCall{keeltest.Call("Read", `{"file_path":"notes"}`), keeltest.Call("Edit", `{"file_path":"notes","old_string":"SECRET","new_string":"x"}`)}},
		keeltest.Reply{Text: "done"},
	)
	agent := &keel.Agent{Model: model, Tools: []keel.Tool{h.tools["Read"], h.tools["Edit"]}, Dir: "/work", Policy: keel.Policy{Mode: keel.ModeBypass, Rules: []keel.Rule{deny}}}
	s, err := agent.Open(t.Context(), "links")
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
	b, _ := json.Marshal(model.Requests()[1].Messages)
	if strings.Contains(string(b), "SECRET=1") || strings.Count(string(b), "denied") < 2 {
		t.Errorf("a denied file was read through a link: %s", b)
	}
}

// TestLinkedDir runs an agent whose working directory is a link and that
// nobody watches: rules by the real path forbid, and all else goes on.
func TestLinkedDir(t *testing.T) {
	h := setup(t)
	if err := errors.Join(os.WriteFile(filepath.Join(h.root, "work/.env"), []byte("SECRET=1"), 0o600), os.WriteFile(filepath.Join(h.root, "work/fine"), []byte("fine"), 0o600), os.Symlink("work", filepath.Join(h.root, "home"))); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ deny, tool, args, want string }{
		{"Read(//work/.env)", "Read", `{"file_path":".env"}`, "denied by rule"},
		{"Read(//work/.env)", "Edit", `{"file_path":".env","old_string":"SECRET","new_string":"x"}`, "denied by rule"},
		{"Edit(//work/.env)", "Edit", `{"file_path":".env","old_string":"SECRET","new_string":"x"}`, "denied by rule"},
		{"Edit(//work/.env)", "Write", `{"file_path":".env","content":"x"}`, "denied by rule"},
		{"Read(//work/.env)", "Read", `{"file_path":"fine"}`, "fine"},
		{"Edit(//work/.env)", "Write", `{"file_path":"src/new","content":"x"}`, "Created /home/src/new"},
	} {
		deny, err := keel.ParseRule(keel.Deny, tc.deny)
		if err != nil {
			t.Fatal(err)
		}
		allow, err := keel.ParseRule(keel.Allow, "Write(src/**)")
		if err != nil {
			t.Fatal(err)
		}
		model := keeltest.New(keeltest.Reply{Calls: []loom.ToolCall{keeltest.Call(tc.tool, tc.args)}}, keeltest.Reply{Text: "done"})
		agent := &keel.Agent{Model: model, Tools: []keel.Tool{h.tools["Read"], h.tools["Write"], h.tools["Edit"]}, Dir: "/home", Policy: keel.Policy{Mode: keel.ModeDontAsk, Rules: []keel.Rule{deny, allow}}}
		s, err := agent.Open(t.Context(), "linked")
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
		if b, _ := json.Marshal(model.Requests()[1].Messages); !strings.Contains(string(b), tc.want) || strings.Contains(string(b), "SECRET=1") {
			t.Errorf("%s with %s denied: %s", tc.tool, tc.deny, b)
		}
	}
}

// TestNoAddresses checks that the model never reads where atoll or Ward is,
// however a call fails, and that whoever runs the agent does.
func TestNoAddresses(t *testing.T) {
	var now atomic.Value // how the server fails: broken, half, 503 or late
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, failure := strings.TrimPrefix(r.URL.Path, "/v1/leases/lease-7/"), now.Load()
		switch {
		case failure == "503":
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(503)
			_, _ = io.WriteString(w, `{"detail":"dial tcp 10.1.2.3:8080: connection refused"}`)
			return
		case path == "files/real" && failure != "broken":
			_ = json.NewEncoder(w).Encode(m{"path": r.URL.Query().Get("path")})
			return
		case path == "files" && r.Method == "GET" && failure == "half":
			w.Header().Set("Content-Length", "100")
			_, _ = io.WriteString(w, "half")
			return
		case path == "commands" && failure == "late":
			_, _ = io.WriteString(w, `{"id":"c1","state":"running"}`)
			return
		}
		c, _, err := http.NewResponseController(w).Hijack()
		if err == nil {
			c.Close()
		}
	}))
	defer srv.Close()
	args := map[string]m{
		"Bash": {"command": "true"}, "BashOutput": {"bash_id": "c1"}, "KillShell": {"shell_id": "c1"},
		"Read": {"file_path": "a"}, "Write": {"file_path": "a", "content": "a"}, "Edit": {"file_path": "a", "old_string": "a", "new_string": "b"},
		"Glob": {"pattern": "*"}, "Grep": {"pattern": "a"},
	}
	secrets := []string{"127.0.0.1", "10.1.2.3", "ward.internal", "http", "dial", "lease-7", strings.TrimPrefix(srv.URL, "http://127.0.0.1:")}
	for _, failure := range []string{"broken", "half", "503", "late", "token", "gone"} {
		now.Store(failure)
		token := func(context.Context) (string, error) { return "tok", nil }
		if failure == "token" {
			token = func(context.Context) (string, error) {
				return "", errors.New(`Post "https://ward.internal/oauth/token": dial tcp 10.1.2.3:443: connect: connection refused`)
			}
		}
		if failure == "gone" {
			srv.Close()
		}
		c, err := atoll.New(atoll.Config{URL: srv.URL, Token: token, Retry: -1})
		if err != nil {
			t.Fatal(err)
		}
		reported := map[string]string{}
		all := All(Options{Sandbox: c.Sandbox("lease-7"), OnError: func(_ context.Context, tool string, err error) { reported[tool] += err.Error() }})
		if len(all) != len(args) {
			t.Fatalf("%d tools", len(all))
		}
		for _, tool := range all {
			name := tool.Spec().Name
			h := &harness{tools: map[string]keel.Tool{name: tool}}
			texts := []string{}
			if s, ok := tool.(keel.Scoper); ok {
				if _, err := s.Scope(h.call(name, args[name])); err != nil {
					texts = append(texts, err.Error())
				}
			}
			text, failed := h.run(t.Context(), name, args[name])
			if !failed || !strings.Contains(text, "not available") {
				t.Errorf("%s, %s: %q", failure, name, text)
			}
			for _, text := range append(texts, text) {
				for _, s := range secrets {
					if strings.Contains(text, s) {
						t.Errorf("%s, %s: the model reads %q in %q", failure, name, s, text)
					}
				}
			}
			if reported[name] == "" {
				t.Errorf("%s, %s: nobody is told", failure, name)
			}
		}
	}
}
