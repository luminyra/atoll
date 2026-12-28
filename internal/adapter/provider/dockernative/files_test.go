package dockernative

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/luminyra/isle"
)

func TestParseFiles(t *testing.T) {
	b := []byte("z\x0041ed 128 300\nname with \n\x0081ed 0 21\n")
	fs, err := parseFiles("/work", b)
	if err != nil || len(fs) != 2 || fs[0].Path != "/work/name with \n" || fs[0].Dir || fs[1].Path != "/work/z" || !fs[1].Dir || fs[1].Size != 128 || !fs[1].Modified.Equal(time.Unix(300, 0)) {
		t.Fatalf("entries %+v, error %v", fs, err)
	}
	for _, s := range []string{"a\x00", "/a\x0081ed 9 0\n", "..\x0081ed 9 0\n", "a\x0081ed -9 0\n", "a\x00fffff x 0\n"} {
		if _, err := parseFiles("/", []byte(s)); !errors.Is(err, isle.ErrUnknown) {
			t.Errorf("%q: %v", s, err)
		}
	}
	if _, err := parseFiles("/", bytes.Repeat([]byte("a\x0081ed 1 2\n"), 5001)); !errors.Is(err, isle.ErrTooLarge) {
		t.Fatal(err)
	}
}

func TestFilePathValidation(t *testing.T) {
	p, err := New(Config{Owner: "test"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	for _, bad := range []string{"/", "relative", "/a/../b", "/a\n"} {
		if err := p.Upload(ctx, "bad", bad, strings.NewReader("")); !errors.Is(err, isle.ErrInvalid) {
			t.Fatal(err)
		}
		if _, err := p.Download(ctx, "bad", bad); !errors.Is(err, isle.ErrInvalid) {
			t.Fatal(err)
		}
		if err := p.Remove(ctx, "bad", bad); !errors.Is(err, isle.ErrInvalid) {
			t.Fatal(err)
		}
	}
	if err := p.Upload(ctx, "bad", "/work/data", nil); !errors.Is(err, isle.ErrInvalid) {
		t.Fatal(err)
	}
}

// Exercise the same shell helpers without requiring a daemon in unit CI.
func TestFileHelpers(t *testing.T) {
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("no POSIX shell")
	}
	name := filepath.Join(t.TempDir(), "quoted '$() dir", "file")
	run := func(script, target, input string, want int) string {
		t.Helper()
		args := fileArgs(script, target)
		cmd := exec.CommandContext(t.Context(), args[0], args[1:]...)
		cmd.Stdin = strings.NewReader(input)
		out, err := cmd.Output()
		if err != nil && cmd.ProcessState == nil {
			t.Fatal(err)
		}
		if code := cmd.ProcessState.ExitCode(); code != want {
			t.Fatalf("file helper exit %d, want %d: %v", code, want, err)
		}
		return string(out)
	}
	data := string([]byte{0, '\n', 0xff, 1})
	if s := run(writeFile, name, data, 0); s != "+" {
		t.Fatalf("open acknowledgement %q", s)
	}
	if s := run(readFile, name, "", 0); s != "+"+data {
		t.Fatalf("file contents %q", s)
	}
	if err := os.Chmod(name, 0700); err != nil {
		t.Fatal(err)
	}
	run(writeFile, name, "", 0)
	st, err := os.Stat(name)
	if err != nil || st.Mode().Perm() != 0700 || st.Size() != 0 {
		t.Fatalf("replacement %+v %v", st, err)
	}
	link := name + "-link"
	if err := os.Symlink(name, link); err != nil {
		t.Fatal(err)
	}
	run(readFile, link, "", 22)
	run(writeFile, link, "new", 22)
	run(removeFile, link, "", 0)
	run(removeFile, filepath.Dir(name), "", 22)
	run(removeFile, name, "", 0)
	run(readFile, name, "", 2)
}
