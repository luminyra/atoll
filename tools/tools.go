// Package tools gives a keel agent the shell and the files of an atoll
// sandbox: Bash, BashOutput, KillShell, Read, Write, Edit, Glob and Grep.
//
// The agent itself runs outside; only its commands and files go to the
// sandbox. The tools have the names and arguments of github.com/luminyra/keel/tools,
// so prompts and permission rules such as Bash(npm run *) or
// Edit(src/**) work for both, and an agent takes one or the other.
package tools

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/luminyra/keel"
	"github.com/luminyra/loom"

	atoll "github.com/luminyra/atoll/sdk/go"
)

// Options configure the tools.
type Options struct {
	// Sandbox is where the commands run and the files are. It must run.
	Sandbox *atoll.Sandbox
	// Env is added to the environment of every command. It is no place for
	// secrets: whatever runs in the sandbox can read them.
	Env map[string]string
	// BackgroundTimeout ends commands that run in the background: one hour
	// when zero, a day at most. The end of the sandbox ends them too.
	BackgroundTimeout time.Duration
	// OnError is told what the model is not: why atoll could not be reached,
	// with its address. Nil logs it with slog. It must be safe for concurrent
	// use.
	OnError func(ctx context.Context, tool string, err error)
}

// All returns every tool but Preview. Relative paths and commands start from the agent's
// Dir, which must name a directory of the sandbox, such as /work, and not
// one of the machine the agent runs on.
func All(o Options) []keel.Tool { return append(Shell(o), Files(o)...) }

// Shell returns Bash, BashOutput and KillShell.
func Shell(o Options) []keel.Tool {
	return []keel.Tool{&bashTool{o}, bashOutput(o), killShell(o)}
}

// Files returns Read, Write, Edit, Glob and Grep. The last two need find, stat,
// head, tr and grep in the image, as nearly every one has, and take one of the
// commands that a sandbox runs at once.
func Files(o Options) []keel.Tool {
	f := &finder{o, make(chan struct{}, 1)}
	return []keel.Tool{&readTool{o}, &writeTool{o}, &editTool{o}, &globTool{f}, &grepTool{f}}
}

const (
	// maxFile is the largest file that Read and Edit take.
	maxFile = 10 << 20
	// maxText is how much of a file the model sees at once, and maxLine how
	// much of a line.
	maxText, maxLine = 50 << 10, 2000
)

func resolve(call *keel.Call, p string) string {
	if !path.IsAbs(p) {
		p = path.Join("/", call.Dir, p)
	}
	return path.Clean(p)
}

// readKey is the key in keel.State of the hash of a file as the session last
// saw it.
type readKey struct{ sandbox, path string }

func (o Options) remember(call *keel.Call, p string, content []byte) {
	if call.State != nil {
		call.State.Store(readKey{o.Sandbox.ID(), p}, sha256.Sum256(content))
	}
}

// seen reports whether the session read the file, and whether it is as it was.
func (o Options) seen(call *keel.Call, p string, content []byte) (read, same bool) {
	if call.State == nil {
		return false, false
	}
	v, ok := call.State.Load(readKey{o.Sandbox.ID(), p})
	return ok, ok && v == sha256.Sum256(content)
}

// content returns the file at real, which the model knows as p.
func (o Options) content(ctx context.Context, tool, p, real string) ([]byte, error) {
	r, err := o.Sandbox.Download(ctx, real)
	if errors.Is(err, atoll.ErrNotFound) {
		return nil, fmt.Errorf("file does not exist: %s", p)
	}
	if err != nil {
		return nil, o.hide(ctx, tool, err)
	}
	defer r.Close()
	b, err := io.ReadAll(io.LimitReader(r, maxFile+1))
	if err != nil {
		return nil, o.hide(ctx, tool, err)
	}
	if len(b) > maxFile {
		return nil, fmt.Errorf("%s is larger than 10 MiB; use Bash with grep, sed or tail", p)
	}
	return b, nil
}

type readTool struct{ o Options }

type readArgs struct {
	FilePath string `json:"file_path"`
	Offset   int    `json:"offset,omitzero"`
	Limit    int    `json:"limit,omitzero"`
}

func (a readArgs) Validate() error {
	switch {
	case a.FilePath == "":
		return errors.New("file_path is required")
	case a.Offset < 0:
		return errors.New("offset must not be negative")
	case a.Limit < 0:
		return errors.New("limit must not be negative")
	}
	return nil
}

func (t *readTool) Spec() keel.ToolSpec {
	return keel.ToolSpec{
		Name: "Read",
		Description: `Reads a file of the sandbox.

- file_path may be absolute or relative to the working directory.
- By default it reads up to 2000 lines from the start. For long files, pass offset (the 1-based line to start at) and limit (the number of lines).
- Lines longer than 2000 characters are cut. The output is numbered like cat -n: line number, a tab, then the line. The numbers and the tab are not part of the file.
- It reads PNG, JPEG, GIF and WebP images and shows them to you.
- It cannot read directories or other binary files; use Bash for them.
- Read a file before editing or overwriting it with Edit or Write.`,
		Schema: []byte(`{"type":"object","properties":{` +
			`"file_path":{"type":"string","description":"The path of the file to read"},` +
			`"offset":{"type":"integer","minimum":1,"description":"The line number to start reading from"},` +
			`"limit":{"type":"integer","minimum":1,"description":"The number of lines to read"}},` +
			`"required":["file_path"],"additionalProperties":false}`),
		ReadOnly: true, Idempotent: true,
	}
}

func (t *readTool) Scope(call *keel.Call) (keel.Scope, error) {
	var a readArgs
	if err := call.Decode(&a); err != nil {
		return keel.Scope{}, err
	}
	return t.o.scope(call, "Read", a.FilePath)
}

func (t *readTool) Run(ctx context.Context, call *keel.Call) (keel.Result, error) {
	var a readArgs
	if err := call.Decode(&a); err != nil {
		return keel.Result{}, err
	}
	p, real, err := t.o.file(ctx, call, "Read", a.FilePath)
	if err != nil {
		return keel.Result{}, err
	}
	b, err := t.o.content(ctx, "Read", p, real)
	if err != nil {
		return keel.Result{}, err
	}
	if want := imageTypes[strings.ToLower(path.Ext(p))]; want {
		return t.image(call, p, real, b)
	}
	if !utf8.Valid(b) || strings.ContainsRune(string(b), 0) {
		return keel.Result{}, fmt.Errorf("%s is not UTF-8 text", p)
	}
	t.o.remember(call, real, b)
	if len(b) == 0 {
		return keel.Text("(The file is empty.)"), nil
	}
	lines := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	start, limit := max(a.Offset, 1), a.Limit
	if limit == 0 {
		limit = 2000
	}
	if start > len(lines) {
		return keel.Result{}, fmt.Errorf("the file has %d lines; offset %d is past the end", len(lines), start)
	}
	var out strings.Builder
	end := start - 1
	for _, line := range lines[start-1 : min(len(lines), start-1+min(limit, len(lines)))] {
		line = strings.TrimSuffix(line, "\r")
		if cut := strings.ToValidUTF8(line[:min(len(line), maxLine)], ""); len(line) > maxLine {
			line = cut + "… [line truncated]"
		}
		if out.Len() > 0 && out.Len()+len(line)+8 > maxText {
			break
		}
		end++
		fmt.Fprintf(&out, "%6d\t%s\n", end, line)
	}
	if end < len(lines) {
		fmt.Fprintf(&out, "\n[Showing lines %d-%d of %d. Use offset=%d to continue.]\n", start, end, len(lines), end+1)
	}
	return keel.Text(out.String()), nil
}

// The images that models take, by the ends of their names, and the most that
// one may have.
var imageTypes = map[string]bool{".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true}

const maxImage = 5 << 20

// ReadDetails are the details of a Read result that is an image.
type ReadDetails struct {
	Path string `json:"path"`
	// Image is its media type.
	Image string `json:"image"`
}

func (t *readTool) image(call *keel.Call, p, real string, b []byte) (keel.Result, error) {
	if len(b) > maxImage {
		return keel.Result{}, fmt.Errorf("the image %s is %d bytes, more than the %d bytes Read returns", p, len(b), maxImage)
	}
	// By what it is, not by its name: a model's provider refuses the whole
	// conversation for an image that is none.
	kind := http.DetectContentType(b)
	if !slices.Contains([]string{"image/png", "image/jpeg", "image/gif", "image/webp"}, kind) {
		return keel.Result{}, fmt.Errorf("%s is named like an image, but is none", p)
	}
	t.o.remember(call, real, b)
	return keel.Result{
		Content: []loom.Part{
			loom.Text(fmt.Sprintf("Image %s (%s, %d bytes):", p, kind, len(b))),
			{Kind: loom.PartImage, Media: &loom.Media{MIMEType: kind, Data: base64.StdEncoding.EncodeToString(b), Filename: path.Base(p)}},
		},
		Details: ReadDetails{Path: p, Image: kind},
	}, nil
}

type writeTool struct{ o Options }

type writeArgs struct {
	FilePath string `json:"file_path"`
	Content  string `json:"content"`
}

func (a writeArgs) Validate() error {
	if a.FilePath == "" {
		return errors.New("file_path is required")
	}
	return nil
}

func (t *writeTool) Spec() keel.ToolSpec {
	return keel.ToolSpec{
		Name: "Write",
		Description: `Writes a file of the sandbox, replacing it if it exists.

- file_path may be absolute or relative to the working directory. Missing parent directories are created.
- To overwrite an existing file you must Read it first in this session. Prefer Edit for changing part of a file; it sends only the change.
- Do not create documentation or README files unless asked.`,
		Schema: []byte(`{"type":"object","properties":{` +
			`"file_path":{"type":"string","description":"The path of the file to write"},` +
			`"content":{"type":"string","description":"The content to write"}},` +
			`"required":["file_path","content"],"additionalProperties":false}`),
		Idempotent: true, Edits: true,
	}
}

func (t *writeTool) Scope(call *keel.Call) (keel.Scope, error) {
	var a writeArgs
	if err := call.Decode(&a); err != nil {
		return keel.Scope{}, err
	}
	return t.o.scope(call, "Write", a.FilePath)
}

func (t *writeTool) Run(ctx context.Context, call *keel.Call) (keel.Result, error) {
	var a writeArgs
	if err := call.Decode(&a); err != nil {
		return keel.Result{}, err
	}
	p, real, err := t.o.file(ctx, call, "Write", a.FilePath)
	if err != nil {
		return keel.Result{}, err
	}
	verb := "Updated"
	r, err := t.o.Sandbox.Download(ctx, real)
	switch {
	case errors.Is(err, atoll.ErrNotFound):
		verb = "Created"
	case err != nil:
		return keel.Result{}, t.o.hide(ctx, "Write", err)
	default:
		h := sha256.New()
		_, err := io.Copy(h, r)
		r.Close()
		if err != nil {
			return keel.Result{}, t.o.hide(ctx, "Write", err)
		}
		var was any
		if call.State != nil {
			was, _ = call.State.Load(readKey{t.o.Sandbox.ID(), real})
		}
		if was == nil {
			return keel.Result{}, fmt.Errorf("%s exists and has not been read in this session. Read it first, then write it", p)
		}
		if was != [sha256.Size]byte(h.Sum(nil)) {
			return keel.Result{}, fmt.Errorf("%s changed since it was read. Read it again before overwriting it", p)
		}
	}
	if err := t.o.Sandbox.Upload(ctx, real, strings.NewReader(a.Content)); err != nil {
		return keel.Result{}, t.o.hide(ctx, "Write", err)
	}
	t.o.remember(call, real, []byte(a.Content))
	return keel.Text(fmt.Sprintf("%s %s (%d bytes).", verb, p, len(a.Content))), nil
}

type editTool struct{ o Options }

type editArgs struct {
	FilePath   string `json:"file_path"`
	OldString  string `json:"old_string"`
	NewString  string `json:"new_string"`
	ReplaceAll bool   `json:"replace_all,omitzero"`
}

func (a editArgs) Validate() error {
	switch {
	case a.FilePath == "":
		return errors.New("file_path is required")
	case a.OldString == "":
		return errors.New("old_string must not be empty; use Write to create a file")
	case a.OldString == a.NewString:
		return errors.New("old_string and new_string are the same; there is nothing to change")
	}
	return nil
}

func (t *editTool) Spec() keel.ToolSpec {
	return keel.ToolSpec{
		Name: "Edit",
		Description: `Replaces text in a file of the sandbox.

- Read the file first in this session; Edit fails otherwise.
- old_string must match the file exactly, including indentation, and must occur exactly once, unless replace_all is true. Add surrounding lines to make it unique. Do not include the line-number prefix that Read shows.
- new_string replaces it and must differ from it.
- replace_all replaces every occurrence, for example to rename a variable.`,
		Schema: []byte(`{"type":"object","properties":{` +
			`"file_path":{"type":"string","description":"The path of the file to change"},` +
			`"old_string":{"type":"string","description":"The text to replace"},` +
			`"new_string":{"type":"string","description":"The text to replace it with"},` +
			`"replace_all":{"type":"boolean","description":"Replace every occurrence of old_string","default":false}},` +
			`"required":["file_path","old_string","new_string"],"additionalProperties":false}`),
		Edits: true,
	}
}

func (t *editTool) Scope(call *keel.Call) (keel.Scope, error) {
	var a editArgs
	if err := call.Decode(&a); err != nil {
		return keel.Scope{}, err
	}
	sc, err := t.o.scope(call, "Edit", a.FilePath)
	sc.Reads = slices.Concat(sc.Paths, sc.Aliases)
	return sc, err
}

func (t *editTool) Run(ctx context.Context, call *keel.Call) (keel.Result, error) {
	var a editArgs
	if err := call.Decode(&a); err != nil {
		return keel.Result{}, err
	}
	p, real, err := t.o.file(ctx, call, "Edit", a.FilePath)
	if err != nil {
		return keel.Result{}, err
	}
	b, err := t.o.content(ctx, "Edit", p, real)
	if err != nil {
		return keel.Result{}, err
	}
	read, same := t.o.seen(call, real, b)
	if !read {
		return keel.Result{}, fmt.Errorf("%s has not been read in this session. Read it first, then edit it", p)
	}
	if !utf8.Valid(b) {
		return keel.Result{}, fmt.Errorf("%s is not UTF-8 text", p)
	}
	was, old, now := string(b), a.OldString, a.NewString
	n := strings.Count(was, old)
	if crlf := strings.NewReplacer("\r\n", "\r\n", "\n", "\r\n"); n == 0 && strings.Contains(was, "\r\n") {
		// Read does not show the carriage returns.
		old, now = crlf.Replace(old), crlf.Replace(now)
		n = strings.Count(was, old)
	}
	changed := ""
	if !same {
		changed = " The file changed since you read it."
	}
	switch {
	case n == 0:
		return keel.Result{}, errors.New("old_string was not found in the file. It must match exactly, including whitespace and indentation; read the file again if unsure." + changed)
	case n > 1 && !a.ReplaceAll:
		return keel.Result{}, fmt.Errorf("old_string occurs %d times in the file. Add surrounding lines to make it unique, or set replace_all to replace every occurrence.%s", n, changed)
	}
	is := strings.ReplaceAll(was, old, now)
	if err := t.o.Sandbox.Upload(ctx, real, strings.NewReader(is)); err != nil {
		return keel.Result{}, t.o.hide(ctx, "Edit", err)
	}
	t.o.remember(call, real, []byte(is))
	s := ""
	if n > 1 {
		s = "s"
	}
	return keel.Text(fmt.Sprintf("Edited %s: %d replacement%s.%s", p, n, s, changed)), nil
}
