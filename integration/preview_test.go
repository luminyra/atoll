//go:build integration

package integration

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/luminyra/keel"
	"github.com/luminyra/keel/keeltest"
	"github.com/luminyra/loom"

	atoll "github.com/luminyra/atoll/sdk/go"
	"github.com/luminyra/atoll/tools"
)

// TestSearch has an agent find its way in a project with Glob and Grep, with
// what Alpine has for find, stat and grep.
func TestSearch(t *testing.T) {
	s := create(t, "alice", "shell")
	for name, content := range map[string]string{
		".gitignore": "node_modules/\n", ".env": "TOKEN=hunter2\n", "src/app.js": "const token = load()\n", "src/it's odd.js": "no Token here\n", "node_modules/x/index.js": "token\n",
	} {
		if err := s.Upload(t.Context(), "/work/"+name, strings.NewReader(content)); err != nil {
			t.Fatal(err)
		}
	}
	// Enough files that the sandbox looks through them first.
	if out, r := sh(t, s, "cd /work && mkdir .git many && for i in $(seq 300); do echo \"file $i\" >many/$i.txt; done && ln -s ../.env src/link"); r.State != atoll.CommandSucceeded {
		t.Fatal(out)
	}
	deny, err := keel.ParseRule(keel.Deny, "Read(.env)")
	if err != nil {
		t.Fatal(err)
	}
	model := keeltest.New(
		keeltest.Reply{Calls: []loom.ToolCall{
			keeltest.Call("Glob", `{"pattern":"**/*.js"}`), keeltest.Call("Glob", `{"pattern":"**/{.env,link}"}`),
			keeltest.Call("Grep", `{"pattern":"token","-i":true}`), keeltest.Call("Grep", `{"pattern":"^file 2(5|6)7$","output_mode":"content"}`),
		}},
		keeltest.Reply{Text: "done"},
	)
	agent := &keel.Agent{Model: model, Tools: tools.All(tools.Options{Sandbox: s}), Dir: "/work", Policy: keel.Policy{Rules: []keel.Rule{deny}}}
	session, err := agent.Open(t.Context(), "search")
	if err != nil {
		t.Fatal(err)
	}
	run, err := session.Submit(t.Context(), keel.Input{Text: "Look around."})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := run.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range model.Requests()[1].Messages {
		for _, p := range m.Parts {
			if p.ToolResult != nil {
				got = append(got, p.ToolResult.Content[0].Text)
			}
		}
	}
	if len(got) != 4 {
		t.Fatalf("%q", got)
	}
	if !strings.Contains(got[0], "/work/src/app.js\n") || !strings.Contains(got[0], "/work/src/it's odd.js\n") || strings.Contains(got[0], "node_modules") {
		t.Errorf("Glob: %q", got[0])
	}
	if got[1] != "No files found." {
		t.Errorf("Glob of what is denied: %q", got[1])
	}
	if got[2] != "Found 2 files\n/work/src/app.js\n/work/src/it's odd.js\n" {
		t.Errorf("Grep: %q", got[2])
	}
	if got[3] != "/work/many/257.txt:1:file 257\n/work/many/267.txt:1:file 267\n" {
		t.Errorf("Grep: %q", got[3])
	}
}

// browser goes to the previews by the names that their links have.
func browser(t *testing.T) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Client{Jar: jar, Timeout: 20 * time.Second, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, "tcp", w.previews)
	}}}
}

// TestPreview opens what a program in a sandbox without network serves on its
// loopback, for nobody but who has the link.
func TestPreview(t *testing.T) {
	if err := w.publish("site", 1, "previews = true"); err != nil {
		t.Fatal(err)
	}
	if _, err := create(t, "alice", "shell").Preview(t.Context(), 3000, 0); !errors.Is(err, atoll.ErrDenied) {
		t.Errorf("a template without previews: %v", err)
	}
	s := create(t, "alice", "site")
	const answer = `read -r first
while read -r l && [ "$l" != "$(printf '\r')" ]; do case "$l" in Host:*|Cookie:*|Upgrade:*) all="$all$l;";; esac; done
case "$all" in *Upgrade:*) printf 'HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n'; exec cat;; esac
printf 'HTTP/1.0 200 OK\r\nContent-Type: text/html\r\nSet-Cookie: app=1\r\n\r\n%s|%s' "$first" "$all"
`
	if err := s.Upload(t.Context(), "/work/answer", strings.NewReader(answer)); err != nil {
		t.Fatal(err)
	}
	link, err := s.Preview(t.Context(), 3000, 0)
	if err != nil {
		t.Fatal(err)
	}
	b := browser(t)
	open := func(c *http.Client, url string) (int, string) {
		t.Helper()
		res, err := c.Get(url)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		text, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(text)
	}
	if status, text := open(b, link.URL); status != 502 || !strings.Contains(text, "Nothing answers on port 3000") {
		t.Errorf("before the program runs: %d %q", status, text)
	}
	if _, err := s.Start(t.Context(), atoll.Run{Command: "exec nc -lk -s 127.0.0.1 -p 3000 -e sh /work/answer", Timeout: 5 * time.Minute}); err != nil {
		t.Fatal(err)
	}
	site, _, _ := strings.Cut(link.URL, "/.atoll/")
	if err := await("the program", 10*time.Second, func() error {
		if status, text := open(b, site+"/page?q=1"); status != 200 {
			return fmt.Errorf("%d %s", status, text)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if status, text := open(b, site+"/page?q=1"); status != 200 || !strings.Contains(text, "GET /page?q=1 ") || !strings.Contains(text, "Host: localhost:3000") || !strings.Contains(text, "Cookie: app=1") || strings.Contains(text, "atoll-preview") {
		t.Errorf("%d %q", status, text)
	}
	started := time.Now()
	for range 50 {
		if status, _ := open(b, site+"/"); status != 200 {
			t.Fatal(status)
		}
	}
	t.Logf("%v a request", time.Since(started)/50)
	if status, _ := open(browser(t), site+"/"); status != 401 {
		t.Errorf("without the link: %d", status)
	}

	// A WebSocket's connection carries bytes both ways.
	c, err := net.Dial("tcp", w.previews)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(15 * time.Second))
	at, _ := url.Parse(site)
	cookie := ""
	for _, x := range b.Jar.Cookies(at) {
		cookie += x.String() + ";"
	}
	fmt.Fprintf(c, "GET /ws HTTP/1.1\r\nHost: %s\r\nOrigin: %s\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\nCookie: %s\r\n\r\n", at.Host, site, strings.TrimSuffix(cookie, ";"))
	in, head := bufio.NewReader(c), ""
	for !strings.HasSuffix(head, "\r\n\r\n") {
		line, err := in.ReadString('\n')
		if err != nil {
			t.Fatal(head, err)
		}
		head += line
	}
	if !strings.HasPrefix(head, "HTTP/1.1 101 ") {
		t.Fatal(head)
	}
	fmt.Fprint(c, "hello\n")
	if line, err := in.ReadString('\n'); err != nil || line != "hello\n" {
		t.Errorf("%q %v", line, err)
	}

	// OpenSandbox's own ports stay shut.
	for _, port := range []int{44772, 18080, 18081} {
		if _, err := s.Preview(t.Context(), port, 0); !errors.Is(err, atoll.ErrInvalid) {
			t.Errorf("port %d: %v", port, err)
		}
	}
	for _, path := range []string{"/../44772/command", "/%2e%2e/44772/files/info?path=/etc/passwd", "/..%2f44772/ping"} {
		r, err := http.NewRequest(http.MethodGet, site, nil)
		if err != nil {
			t.Fatal(err)
		}
		r.URL.Opaque = path
		res, err := b.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != 400 {
			t.Errorf("%s: %s", path, res.Status)
		}
	}
	if err := s.ClosePreview(t.Context(), link.ID); err != nil {
		t.Fatal(err)
	}
	if status, _ := open(b, site+"/"); status != 401 {
		t.Errorf("a closed preview: %d", status)
	}
	if b, err := json.Marshal(link); err != nil || !strings.Contains(string(b), "token=") {
		t.Error(string(b), err)
	}
}
