package main

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func none(string) (string, bool) { return "", false }

func TestUsage(t *testing.T) {
	for _, args := range [][]string{
		{"nonsense"}, {"template"}, {"template", "nonsense"}, {"template", "publish"}, {"template", "rollback", "a"},
		{"quota"}, {"quota", "set", "a", "1", "2"}, {"quota", "clear"}, {"resolve-absent", "a", "3"},
		{"upgrade-v0.1.0"}, {"upgrade-v0.1.0", "backend", "revision", "-config", "atoll.toml"},
		{"lease"}, {"lease", "stop"}, {"lease", "stop", ""}, {"lease", "stop", "-config", "atoll.toml"}, {"lease", "stop", "--actor"}, {"lease", "stop", "--actor="},
		{"lease", "stop", "--actor", "--tenant", "a"}, {"lease", "stop", "--tenant", "a", "--tenant=b"}, {"lease", "list", "--actor", ""},
	} {
		var out bytes.Buffer
		err := run(t.Context(), args, &out, none)
		if err == nil || !strings.Contains(err.Error(), "usage: atoll") || out.Len() > 0 {
			t.Errorf("%q: %v, printed %q", args, err, out.String())
		}
	}
	var out bytes.Buffer
	if err := run(t.Context(), []string{"version"}, &out, none); err != nil || out.Len() == 0 {
		t.Errorf("version: %q, %v", out.String(), err)
	}
}

// TestSamples keeps the files of deploy valid.
func TestSamples(t *testing.T) {
	var out bytes.Buffer
	// Nobody can deploy the sample as it is: only its reader knows the
	// machine's addresses.
	if err := run(t.Context(), []string{"check", "-config", "../../deploy/atoll.toml"}, &out, none); err == nil || !strings.Contains(err.Error(), "network.hosts") || strings.Contains(out.String(), "ok") {
		t.Errorf("%q, %v", out.String(), err)
	}
	sample, err := os.ReadFile("../../deploy/atoll.toml")
	if err != nil {
		t.Fatal(err)
	}
	placeholder := regexp.MustCompile(`(?m)^hosts = .*$`)
	filled := filepath.Join(t.TempDir(), "atoll.toml")
	if err := os.WriteFile(filled, placeholder.ReplaceAll(sample, []byte(`hosts = ["11.0.0.7"]`)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run(t.Context(), []string{"check", "-config", filled}, &out, none); err != nil || out.String() != "configuration ok\n" {
		t.Errorf("%q, %v", out.String(), err)
	}
	for _, name := range []string{"template.toml", "template-offline.toml", "template-cube.toml"} {
		b, err := os.ReadFile(filepath.Join("../../deploy", name))
		if err != nil {
			t.Fatal(err)
		}
		d, err := definition(b)
		if err != nil || d.Validate() != nil {
			t.Fatalf("%s: %+v, %v, %v", name, d, err, d.Validate())
		}
		if name != "template.toml" && (d.Public || d.Previews || len(d.Domains) != 0 || len(d.Credentials) != 0 || d.Warm != 0 || d.DiskMiB != 0) {
			t.Fatalf("online feature in %s", name)
		}
	}
	_, err = definition([]byte("name = \"a\"\nprivileged = true\n"))
	if err == nil {
		t.Error("an unknown setting is ignored")
	}
}

func TestSelection(t *testing.T) {
	const id = "0190a1b2-c3d4-7e5f-8a6b-7c8d9e0f1a2b"
	for _, tc := range []struct{ args, chosen, flags string }{
		{"", ",,", ""},
		{id, id + ",,", ""},
		{id + " -config a.toml", id + ",,", "-config a.toml"},
		{"--actor 0198c0de-0000-7000-8000-000000000001", ",0198c0de-0000-7000-8000-000000000001,", ""},
		{"-config a.toml -actor=0198c0de-0000-7000-8000-000000000001 --tenant app/org/o -log.level debug", ",0198c0de-0000-7000-8000-000000000001,app/org/o", "-config a.toml -log.level debug"},
	} {
		chosen, flags, err := selection(strings.Fields(tc.args))
		if err != nil || strings.Join(chosen, ",") != tc.chosen || !slices.Equal(flags, strings.Fields(tc.flags)) {
			t.Errorf("%q: %q, %q, %v", tc.args, chosen, flags, err)
		}
	}
}

// Every image that deploy names is fixed by its digest, and is the same as
// the one the tests run.
func TestImagesArePinned(t *testing.T) {
	pinned := regexp.MustCompile(`"[a-z/]+@sha256:[0-9a-f]{64}"`)
	n := 0
	for _, name := range []string{"atoll.toml", "opensandbox.toml", "template.toml"} {
		b, err := os.ReadFile("../../deploy/" + name)
		if err != nil {
			t.Fatal(err)
		}
		for line := range strings.Lines(string(b)) {
			key, value, ok := strings.Cut(line, " = ")
			if !ok || !strings.HasSuffix(key, "image") {
				continue
			}
			n++
			if !pinned.MatchString(value) {
				t.Errorf("%s: %s", name, line)
			}
		}
	}
	if n != 4 {
		t.Errorf("%d images", n)
	}
}
