package tools

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/luminyra/keel"
	"github.com/luminyra/keel/keeltest"
	"github.com/luminyra/loom"

	atoll "github.com/luminyra/atoll/sdk/go"
)

func TestReadImages(t *testing.T) {
	h := setup(t)
	png := "\x89PNG\r\n\x1a\n and more"
	for name, content := range map[string]string{"a.PNG": png, "fake.png": "<html>", "big.png": png + strings.Repeat("x", maxImage), "photo.jpg": png} {
		_ = os.WriteFile(filepath.Join(h.root, "work", name), []byte(content), 0o600)
	}
	// By what it is, whatever its name says.
	for _, name := range []string{"a.PNG", "photo.jpg"} {
		r, err := h.tools["Read"].Run(t.Context(), h.call("Read", m{"file_path": name}))
		if err != nil || len(r.Content) != 2 || r.Content[1].Kind != loom.PartImage || r.Content[1].Media.MIMEType != "image/png" || r.Content[1].Media.Data != "iVBORw0KGgogYW5kIG1vcmU=" {
			t.Errorf("%s: %+v, %v", name, r, err)
		}
	}
	h.expect(t, true, "is none", "Read", m{"file_path": "fake.png"})
	h.expect(t, true, "more than the", "Read", m{"file_path": "big.png"})
	h.expect(t, false, "Updated", "Write", m{"file_path": "a.PNG", "content": "x"})
}

// A person is asked for every link, whatever allows all else.
func TestPreviewAsks(t *testing.T) {
	var made atomic.Int32
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		made.Add(1)
		if b, _ := io.ReadAll(r.Body); r.URL.Path != "/v1/leases/s1/previews" || string(b) != `{"port":3000,"ttl_seconds":600}` {
			t.Errorf("%s %s", r.URL, b)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"id":"p","port":3000,"url":"https://p.preview.example/.atoll/open?token=t","expires_at":"2030-01-02T03:04:05Z"}`)
	}))
	defer srv.Close()
	c, err := atoll.New(atoll.Config{URL: srv.URL, Token: func(context.Context) (string, error) { return "tok", nil }, Retry: -1})
	if err != nil {
		t.Fatal(err)
	}
	tool := Preview(Options{Sandbox: c.Sandbox("s1")})
	if !json.Valid(tool.Spec().Schema) {
		t.Error("schema")
	}
	rule, err := keel.ParseRule(keel.Allow, "Preview")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		mode        keel.Mode
		allow       bool
		asked, made int32
	}{{keel.ModeBypass, true, 1, 1}, {keel.ModeBypass, false, 1, 0}, {keel.ModeDefault, true, 1, 1}, {keel.ModeDontAsk, true, 0, 0}, {keel.ModePlan, true, 0, 0}} {
		made.Store(0)
		var asked atomic.Int32
		model := keeltest.New(keeltest.Reply{Calls: []loom.ToolCall{keeltest.Call("Preview", `{"port":3000,"minutes":10}`)}}, keeltest.Reply{Text: "done"})
		agent := &keel.Agent{Model: model, Tools: []keel.Tool{tool}, Dir: "/work", Policy: keel.Policy{Mode: tc.mode, Rules: []keel.Rule{rule},
			Approver: keel.ApproverFunc(func(_ context.Context, r keel.ApprovalRequest) (keel.Decision, error) {
				if asked.Add(1); r.Suggest != "" {
					t.Errorf("offers to allow it for good: %s", r.Suggest)
				}
				return keel.Decision{Allow: tc.allow}, nil
			})}}
		s, err := agent.Open(t.Context(), "demo")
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
		if asked.Load() != tc.asked || made.Load() != tc.made || strings.Contains(string(b), "until 2030-01-02 03:04 UTC") != (tc.made > 0) {
			t.Errorf("%+v: asked %d times, made %d links: %s", tc, asked.Load(), made.Load(), b)
		}
	}
	status = http.StatusForbidden
	if _, err := tool.Run(t.Context(), &keel.Call{Args: []byte(`{"port":3000,"minutes":10}`)}); err == nil || err.Error() != "this sandbox allows no previews" {
		t.Error(err)
	}
	for _, args := range []string{`{}`, `{"port":0}`, `{"port":70000}`, `{"port":1,"minutes":1441}`} {
		if _, err := tool.Run(t.Context(), &keel.Call{Args: []byte(args)}); err == nil {
			t.Errorf("%s was taken", args)
		}
	}
}
