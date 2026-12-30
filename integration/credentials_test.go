//go:build integration

package integration

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/luminyra/keel"

	atoll "github.com/luminyra/atoll/sdk/go"
	"github.com/luminyra/atoll/tools"
)

// TestCredentials signs in to a site with a password that the sandbox does not
// have, and that nothing of atoll's keeps.
func TestCredentials(t *testing.T) {
	if err := w.publish("signed", 1, `domains = ["httpbin.org"]
[[credentials]]
name = "echo"
host = "httpbin.org"
methods = ["GET"]
paths = ["/basic-auth/*"]
scheme = "basic"`); err != nil {
		t.Fatal(err)
	}
	s := create(t, "alice", "signed")
	if err := s.Upload(t.Context(), "/work/x", strings.NewReader("")); err != nil {
		t.Fatal(err)
	}
	get := func(path string) bool {
		for range 3 { // the site is not always well
			if _, r := sh(t, s, "wget -T 15 -q -O /dev/null https://httpbin.org"+path); r.State == atoll.CommandSucceeded {
				return true
			}
		}
		return false
	}
	if !get("/basic-auth/user/" + credential) {
		t.Error("the credential was not added")
	}
	if get("/hidden-basic-auth/user/"+credential) || !get("/get") {
		t.Error("another path got it, or none works")
	}
	out, _ := sh(t, s, "cat /proc/[0-9]*/environ; grep -rs acceptance- /etc /opt /tmp /root /run /var | grep -v opensandbox-execd")
	if strings.Contains(out, credential) {
		t.Errorf("the sandbox has the value: %q", out)
	}
	log, err := os.ReadFile(filepath.Join(w.dir, "atoll.log"))
	if err != nil || strings.Contains(string(log), credential) {
		t.Error("atoll's log has the value: ", err)
	}
	list, err := w.people["alice"].client.Templates(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range list {
		if o.Name == "signed" && (len(o.Credentials) != 1 || o.Credentials[0].Host != "httpbin.org") {
			t.Errorf("%+v", o)
		}
	}
}

// TestPreviewTool has the tool make a link that opens.
func TestPreviewTool(t *testing.T) {
	if err := w.publish("shown", 1, "previews = true"); err != nil {
		t.Fatal(err)
	}
	s := create(t, "alice", "shown")
	if _, err := s.Start(t.Context(), atoll.Run{Command: `while :; do printf 'HTTP/1.0 200 OK\r\n\r\nhello' | nc -l -s 127.0.0.1 -p 3000 >/dev/null; done`}); err != nil {
		t.Fatal(err)
	}
	r, err := tools.Preview(tools.Options{Sandbox: s}).Run(t.Context(), &keel.Call{Args: []byte(`{"port":3000}`)})
	if err != nil {
		t.Fatal(err)
	}
	res, err := browser(t).Get(r.Details.(tools.PreviewDetails).URL)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		t.Error(res.Status)
	}
}
