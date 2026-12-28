//go:build integration

package atoll

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/luminyra/isle"
)

func TestCredentials(t *testing.T) {
	ctx := t.Context()
	p := newFake()
	s := ready(t, p, Config{Credentials: map[string]string{"git": "bot:hunter2"}})
	with := build
	with.Domains = []string{"git.example.com"}
	with.Credentials = []Credential{{Name: "git", Host: "git.example.com", Methods: []string{"GET"}, Paths: []string{"/a.git/*"}, Scheme: "basic"}}
	unknown := with
	unknown.Credentials = []Credential{with.Credentials[0]}
	unknown.Credentials[0].Name = "other"
	if _, err := s.Publish(ctx, "op", unknown); !errors.Is(err, isle.ErrInvalid) || !strings.Contains(err.Error(), "other") {
		t.Errorf("a credential without a value: %v", err)
	}
	for range 2 { // the second is the same version
		if n, err := s.Publish(ctx, "op", with); err != nil || n != 2 {
			t.Fatal(n, err)
		}
	}
	// The template is told to its callers, and the value to nobody.
	offers, err := s.Offers(ctx, "alice")
	if err != nil || len(offers[0].Credentials) != 1 || offers[0].Credentials[0].Host != "git.example.com" {
		t.Error(offers, err)
	}
	if _, err := s.Apply(ctx, "alice", "one", Order{Template: "build"}); !errors.Is(err, ErrClosed) || !strings.Contains(err.Error(), "atoll verify") {
		t.Fatalf("before atoll verify found it safe: %v", err)
	}
	execute(t, s, "UPDATE verifications SET credentials=true")
	l := begin(t, s, "alice", "one")
	got := p.sandboxes["s1"].spec.Credentials
	if len(got) != 1 || got[0].Value != "Basic Ym90Omh1bnRlcjI=" || got[0].Host != "git.example.com" {
		t.Errorf("%+v", got)
	}
	var all string
	if err := s.db.Pool().QueryRow("SELECT (SELECT json_agg(l)::text FROM leases l)||(SELECT json_agg(v)::text FROM template_versions v)||(SELECT json_agg(e)::text FROM wake_events e)").Scan(&all); err != nil {
		t.Fatal(err)
	}
	templates, err := s.Templates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal([]any{templates, offers, l})
	for _, secret := range []string{"hunter2", "Ym90Omh1bnRlcjI"} {
		if strings.Contains(all+string(b), secret) {
			t.Error("the value was stored or told")
		}
	}

	// The value goes from the configuration.
	queued, err := s.Apply(ctx, "alice", "two", Order{Template: "build"})
	if err != nil {
		t.Fatal(err)
	}
	cfg := s.c
	cfg.Credentials = nil
	s = open(t, s.db, cfg)
	if _, err := s.Apply(ctx, "alice", "three", Order{Template: "build"}); !errors.Is(err, ErrClosed) || strings.Contains(err.Error(), "git") {
		t.Errorf("without the value: %v", err)
	}
	if err := s.Sweep(ctx); err == nil {
		t.Error("nothing said")
	}
	if l := state(t, s, "alice", queued.ID, "ended"); l.EndReason != "refused" || p.created != 1 {
		t.Errorf("%+v, %d created", l, p.created)
	}
	state(t, s, "alice", l.ID, "running")
}
