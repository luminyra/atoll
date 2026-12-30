package tools

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/luminyra/keel"

	atoll "github.com/luminyra/atoll/sdk/go"
)

// PreviewDetails are the details of a Preview result.
type PreviewDetails struct {
	ID string `json:"id"`
	// URL lets in whoever has it.
	URL       string    `json:"url"`
	ExpiresAt time.Time `json:"expires_at"`
}

type previewTool struct{ o Options }

type previewArgs struct {
	Port    int `json:"port"`
	Minutes int `json:"minutes,omitzero"`
}

func (a previewArgs) Validate() error {
	switch {
	case a.Port < 1 || a.Port > 65535:
		return errors.New("port must be between 1 and 65535")
	case a.Minutes < 0 || a.Minutes > 24*60:
		return errors.New("minutes must be between 1 and 1440")
	}
	return nil
}

// Preview returns a tool that makes a link to a program in the sandbox, for a
// browser. It is not one of All, since the sandbox's template must allow
// previews.
//
// A person approves every link, in every mode, and no rule allows it for good:
// whoever has the link gets in, and the page can take out of the sandbox what
// its network does not let through. Agents that run without asking, in the
// modes plan and dontAsk, make none.
func Preview(o Options) keel.Tool { return &previewTool{o} }

func (t *previewTool) Spec() keel.ToolSpec {
	return keel.ToolSpec{
		Name: "Preview",
		Description: `Makes a link with which a person opens, in a browser, a web page that a program in the sandbox serves.

- Start the program first, with Bash and run_in_background. It must serve HTTP on 127.0.0.1 or every address; WebSockets work.
- port is the program's. minutes is how long the link opens, 60 by default and 1440 at most; it ends with the sandbox at the latest.
- A person must approve each link. Whoever has it gets in without signing in: give it to the user, and put it nowhere else.
- The link is for people. To look at the page yourself, use curl in the sandbox.`,
		Schema: []byte(`{"type":"object","properties":{` +
			`"port":{"type":"integer","minimum":1,"maximum":65535,"description":"The port that the program listens on"},` +
			`"minutes":{"type":"integer","minimum":1,"maximum":1440,"description":"How long the link opens"}},` +
			`"required":["port"],"additionalProperties":false}`),
	}
}

// Scope has a person asked whatever the rules and the mode say.
func (t *previewTool) Scope(call *keel.Call) (keel.Scope, error) {
	var a previewArgs
	return keel.Scope{Unsandboxed: true}, call.Decode(&a)
}

func (t *previewTool) Run(ctx context.Context, call *keel.Call) (keel.Result, error) {
	var a previewArgs
	if err := call.Decode(&a); err != nil {
		return keel.Result{}, err
	}
	p, err := t.o.Sandbox.Preview(ctx, a.Port, time.Duration(a.Minutes)*time.Minute)
	if errors.Is(err, atoll.ErrDenied) {
		return keel.Result{}, errors.New("this sandbox allows no previews")
	}
	if err != nil {
		return keel.Result{}, t.o.hide(ctx, "Preview", err)
	}
	r := keel.Text(fmt.Sprintf("%s\n\nIt opens until %s.", p.URL, p.ExpiresAt.UTC().Format("2006-01-02 15:04 MST")))
	r.Details = PreviewDetails{ID: p.ID, URL: p.URL, ExpiresAt: p.ExpiresAt}
	return r, nil
}
