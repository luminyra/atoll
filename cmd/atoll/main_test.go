package main

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

func none(string) (string, bool) { return "", false }

func TestUsage(t *testing.T) {
	for _, args := range [][]string{
		{"nonsense"}, {"template"}, {"template", "nonsense"}, {"template", "publish"}, {"template", "rollback", "a"},
		{"quota"}, {"quota", "set", "a", "1", "2"}, {"quota", "clear"}, {"resolve-absent", "a", "3"},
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
	if err := run(t.Context(), []string{"check", "-config", "../../deploy/atoll.toml"}, &out, none); err != nil || out.String() != "configuration ok\n" {
		t.Errorf("%q, %v", out.String(), err)
	}
	b, err := os.ReadFile("../../deploy/template.toml")
	if err != nil {
		t.Fatal(err)
	}
	if d, err := definition(b); err != nil || d.Validate() != nil {
		t.Errorf("%+v, %v, %v", d, err, d.Validate())
	}
	_, err = definition([]byte("name = \"a\"\nprivileged = true\n"))
	if err == nil {
		t.Error("an unknown setting is ignored")
	}
}
