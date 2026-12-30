//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"uuid"

	"github.com/luminyra/keel"
	"github.com/luminyra/keel/keeltest"
	"github.com/luminyra/loom"

	atoll "github.com/luminyra/atoll/sdk/go"
	"github.com/luminyra/atoll/tools"
)

// TestAgent is check 1: a keel agent with a machine's identity gets a project
// whose test fails, finds out, corrects the program and sees the test pass;
// its owner downloads the result. The model is scripted, all else is real.
func TestAgent(t *testing.T) {
	s := create(t, "alice", "shell")
	for name, content := range map[string]string{
		"add.sh":  "#!/bin/sh\necho $(($1 - $2))\n",
		"test.sh": "got=$(./add.sh 2 3)\nif [ \"$got\" != 5 ]; then echo \"FAIL: 2 + 3 = $got\"; exit 1; fi\necho PASS\n",
	} {
		if err := s.Upload(t.Context(), "/work/project/"+name, strings.NewReader(content)); err != nil {
			t.Fatal(err)
		}
	}
	if out, r := sh(t, s, "chmod +x /work/project/add.sh"); r.State != atoll.CommandSucceeded {
		t.Fatal(out, r)
	}
	var rules []keel.Rule
	for _, r := range []string{"Bash(sh test.sh)", "Edit(**)"} {
		rule, err := keel.ParseRule(keel.Allow, r)
		if err != nil {
			t.Fatal(err)
		}
		rules = append(rules, rule)
	}
	model := keeltest.New(
		keeltest.Reply{Calls: []loom.ToolCall{keeltest.Call("Bash", `{"command":"sh test.sh"}`)}},
		keeltest.Reply{Calls: []loom.ToolCall{keeltest.Call("Read", `{"file_path":"add.sh"}`)}},
		keeltest.Reply{Calls: []loom.ToolCall{keeltest.Call("Edit", `{"file_path":"add.sh","old_string":"$1 - $2","new_string":"$1 + $2"}`)}},
		keeltest.Reply{Calls: []loom.ToolCall{keeltest.Call("Bash", `{"command":"sh test.sh"}`)}},
		keeltest.Reply{Calls: []loom.ToolCall{keeltest.Call("Bash", `{"command":"rm -rf /work"}`)}},
		keeltest.Reply{Text: "The test passes."},
	)
	agent := &keel.Agent{Model: model, Tools: tools.All(tools.Options{Sandbox: s}), Dir: "/work/project", Policy: keel.Policy{Rules: rules}}
	session, err := agent.Open(t.Context(), "fix")
	if err != nil {
		t.Fatal(err)
	}
	run, err := session.Submit(t.Context(), keel.Input{Text: "Make the test pass."})
	if err != nil {
		t.Fatal(err)
	}
	if out, err := run.Wait(t.Context()); err != nil || out.Text != "The test passes." {
		t.Fatalf("%+v %v", out, err)
	}
	seen := func(n int) string {
		b, err := json.Marshal(model.Requests()[n].Messages)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if !strings.Contains(seen(1), "FAIL: 2 + 3 = -1") || !strings.Contains(seen(4), "PASS") {
		t.Errorf("the agent saw %s", seen(4))
	}
	r, err := s.Download(t.Context(), "/work/project/add.sh")
	if err != nil {
		t.Fatal("the rule that was not given did not hold:", err)
	}
	defer r.Close()
	if b, err := io.ReadAll(r); err != nil || !strings.Contains(string(b), "$1 + $2") {
		t.Errorf("%q %v", b, err)
	}
}

// TestLongCommand is check 2: a command outlives its client and a crash of
// atoll, and its output is complete. It takes ATOLL_TEST_LONG, 20 seconds
// when unset; the plan asks for 10m.
func TestLongCommand(t *testing.T) {
	long := 20 * time.Second
	if v := os.Getenv("ATOLL_TEST_LONG"); v != "" {
		var err error
		if long, err = time.ParseDuration(v); err != nil {
			t.Fatal(err)
		}
	}
	s := create(t, "alice", "shell")
	if long > 8*time.Minute {
		if _, err := s.Extend(t.Context(), long+5*time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	n := int(long / time.Second)
	c, err := s.Start(t.Context(), atoll.Run{Command: fmt.Sprintf("for i in $(seq %d); do echo line $i; sleep 1; done; exit 7", n), Timeout: long + 2*time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()

	// A client that reads for a while and goes away.
	ctx, cancel := context.WithTimeout(t.Context(), long/4)
	first, err := io.ReadAll(c.Stream(ctx, 0))
	cancel()
	if err == nil || len(first) == 0 {
		t.Fatalf("read %q, %v", first, err)
	}
	time.Sleep(long / 8)
	w.kill()
	time.Sleep(long / 8)
	if err := w.serve(); err != nil {
		t.Fatal(err)
	}

	// Another one that knows the IDs alone, and through another crash.
	again := w.people["alice"].client.Sandbox(s.ID()).Command(c.ID())
	go func() {
		time.Sleep(long / 8)
		w.kill()
		time.Sleep(time.Second)
		if err := w.serve(); err != nil {
			t.Error(err)
		}
	}()
	rest, err := io.ReadAll(again.Stream(t.Context(), int64(len(first))))
	if err != nil {
		t.Fatal(err)
	}
	var want strings.Builder
	for i := range n {
		fmt.Fprintf(&want, "line %d\n", i+1)
	}
	if got := string(first) + string(rest); got != want.String() {
		t.Errorf("%d of %d bytes of output", len(got), want.Len())
	}
	r, err := again.Wait(t.Context())
	if err != nil || r.State != atoll.CommandFailed || r.ExitCode == nil || *r.ExitCode != 7 {
		t.Errorf("%+v %v", r, err)
	}
	if took := time.Since(started); took < long {
		t.Errorf("took %v", took)
	}
}

// TestCancel is check 3: a canceled command takes its children with it, and
// so does one that times out.
func TestCancel(t *testing.T) {
	s := create(t, "alice", "shell")
	const line = "sleep 4321 & (sleep 4321 | cat) & sh -c 'sleep 4321; true'"
	c, err := s.Start(t.Context(), atoll.Run{Command: line})
	if err != nil {
		t.Fatal(err)
	}
	count := func() string {
		out, _ := sh(t, s, "ps -o args | grep -c '^sleep 4321'")
		return strings.TrimSpace(out)
	}
	if err := await("the children start", 10*time.Second, func() error {
		if n := count(); n != "3" {
			return errors.New(n)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := c.Cancel(t.Context()); err != nil {
		t.Fatal(err)
	}
	if r, err := c.Wait(t.Context()); err != nil || r.State != atoll.CommandCanceled {
		t.Errorf("%+v %v", r, err)
	}
	if n := count(); n != "0" {
		t.Errorf("%s children survive cancel", n)
	}
	if c, err = s.Start(t.Context(), atoll.Run{Command: line, Timeout: 2 * time.Second}); err != nil {
		t.Fatal(err)
	}
	if r, err := c.Wait(t.Context()); err != nil || r.State != atoll.CommandTimedOut {
		t.Errorf("%+v %v", r, err)
	}
	if n := count(); n != "0" {
		t.Errorf("%s children survive the timeout", n)
	}
}

// TestVersions is check 4: a new version of a template serves new sandboxes
// alone, and a rollback brings the old one back.
func TestVersions(t *testing.T) {
	if err := w.publish("versioned", 1, ""); err != nil {
		t.Fatal(err)
	}
	version := func(s *atoll.Sandbox) (int, int) {
		i, err := s.Info(t.Context())
		if err != nil || i.State != atoll.Running {
			t.Fatal(i, err)
		}
		return i.Version, i.CPU
	}
	first := create(t, "alice", "versioned")
	if err := w.publish("versioned", 2, ""); err != nil {
		t.Fatal(err)
	}
	second := create(t, "alice", "versioned")
	if v, cpu := version(first); v != 1 || cpu != 1 {
		t.Errorf("the first runs version %d, %d CPUs", v, cpu)
	}
	if v, cpu := version(second); v != 2 || cpu != 2 {
		t.Errorf("the second runs version %d, %d CPUs", v, cpu)
	}
	stop(t, first)
	if _, err := w.command("template", "rollback", "versioned", "1"); err != nil {
		t.Fatal(err)
	}
	third := create(t, "alice", "versioned")
	if v, _ := version(third); v != 1 {
		t.Errorf("after the rollback, version %d", v)
	}
	if v, _ := version(second); v != 2 {
		t.Errorf("the rollback changed a running sandbox to version %d", v)
	}
	// A version that is revoked takes its sandboxes with it.
	if _, err := w.command("template", "revoke", "versioned", "2"); err != nil {
		t.Fatal(err)
	}
	if i, err := second.Info(t.Context()); err != nil || i.State != atoll.Stopping && i.State != atoll.Ended || i.EndReason != "revoked" {
		t.Errorf("%+v %v", i, err)
	}
	if _, err := w.command("template", "disable", "versioned"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.people["alice"].client.Create(t.Context(), atoll.Order{Template: "versioned"}); !errors.Is(err, atoll.ErrDenied) {
		t.Errorf("a disabled template: %v", err)
	}
}

// TestTenantsApart is check 5: whoever else calls, from the same
// organization, another one or another app, a sandbox looks as if it did not
// exist. The unit tests do the same for each endpoint; here the tokens and
// the lookups are Ward's.
func TestTenantsApart(t *testing.T) {
	s := create(t, "alice", "shell")
	if err := s.Upload(t.Context(), "/work/secret", strings.NewReader("alice's")); err != nil {
		t.Fatal(err)
	}
	c, err := s.Start(t.Context(), atoll.Run{Command: "echo hers; sleep 600", Key: "known"})
	if err != nil {
		t.Fatal(err)
	}
	for _, who := range []string{"bob", "carol", "dave", "erin", "frank"} {
		client := w.people[who].client
		attempts := func(id, command string) map[string]error {
			s := client.Sandbox(id)
			c := s.Command(command)
			errs := map[string]error{}
			_, errs["info"] = s.Info(t.Context())
			_, errs["extend"] = s.Extend(t.Context(), time.Minute)
			errs["stop"] = s.Stop(t.Context())
			_, errs["start"] = s.Start(t.Context(), atoll.Run{Command: "touch /work/theirs"})
			_, errs["start again"] = s.Start(t.Context(), atoll.Run{Command: "echo hers; sleep 600", Key: "known"})
			_, errs["commands"] = s.Commands(t.Context())
			_, errs["result"] = c.Result(t.Context())
			_, errs["output"] = c.Output(t.Context(), 0, 0)
			errs["cancel"] = c.Cancel(t.Context())
			_, errs["files"] = s.Files(t.Context(), "/work")
			_, errs["download"] = s.Download(t.Context(), "/work/secret")
			errs["upload"] = s.Upload(t.Context(), "/work/secret", strings.NewReader("theirs"))
			errs["remove"] = s.Remove(t.Context(), "/work/secret")
			return errs
		}
		none := attempts(uuid.NewV7().String(), uuid.NewV7().String())
		for name, err := range attempts(s.ID(), c.ID()) {
			if !errors.Is(err, atoll.ErrDenied) || err.Error() != none[name].Error() {
				t.Errorf("%s, %s: %v; for no sandbox %v", who, name, err, none[name])
			}
		}
		if l, err := client.Sandboxes(t.Context()); err != nil || strings.Contains(fmt.Sprint(l), s.ID()) {
			t.Errorf("%s lists %v, %v", who, l, err)
		}
	}
	// Frank has no role that lets them create a sandbox.
	if _, err := w.people["frank"].client.Create(t.Context(), atoll.Order{Template: "shell"}); !errors.Is(err, atoll.ErrDenied) {
		t.Errorf("without the role: %v", err)
	}
	// A machine that is disabled creates and extends nothing from then on.
	mine := create(t, "bob", "shell")
	if _, err := w.wardDB.Exec("UPDATE machines SET disabled=true WHERE id=$1", w.people["bob"].id); err != nil {
		t.Fatal(err)
	}
	if _, err := w.people["bob"].client.Create(t.Context(), atoll.Order{Template: "shell"}); err == nil {
		t.Error("a disabled machine creates a sandbox")
	}
	if _, err := mine.Extend(t.Context(), 20*time.Minute); err == nil {
		t.Error("a disabled machine extends a sandbox")
	}
	if _, err := w.wardDB.Exec("UPDATE machines SET disabled=false WHERE id=$1", w.people["bob"].id); err != nil {
		t.Fatal(err)
	}
	out, err := c.Output(t.Context(), 0, 0)
	if r, e := c.Result(t.Context()); err != nil || e != nil || r.State != atoll.CommandRunning || string(out.Data) != "hers\n" {
		t.Errorf("alice's command: %+v %v %q %v", r, e, out.Data, err)
	}
	if got, _ := sh(t, s, "cat /work/secret; ls /work"); got != "alice'ssecret\n" {
		t.Errorf("alice's files: %q", got)
	}
}

// TestNetwork is check 6. What atoll verify tries, among it whether sandboxes
// reach the machine and each other, it tried already; here a sandbox of each
// kind of template does.
func TestNetwork(t *testing.T) {
	out, err := verify()
	if err != nil {
		t.Fatal(err, out)
	}
	t.Log("atoll verify:", regexp.MustCompile(`"(network|peers|resources|disk)": (true|false)`).FindAllString(out, -1))
	if err := w.publish("named", 1, `domains = ["example.com"]`); err != nil {
		t.Fatal(err)
	}
	if err := w.publish("web", 1, "public = true"); err != nil {
		t.Fatal(err)
	}
	// Something that listens on this machine, on all its addresses.
	l, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	reached := make(chan struct{}, 100)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			c.Close()
			reached <- struct{}{}
		}
	}()
	if c, err := net.Dial("tcp", l.Addr().String()); err != nil {
		t.Fatal(err)
	} else {
		c.Close()
		<-reached
	}
	_, port, _ := net.SplitHostPort(l.Addr().String())

	neighbor := create(t, "bob", "shell")
	// Nobody outside this machine may reach the sandbox's agent. Whether
	// that holds takes another machine to try; this looks at where Docker
	// publishes the port.
	var external string
	if err := w.atollDB.QueryRow("SELECT external_id FROM leases WHERE id=$1", neighbor.ID()).Scan(&external); err != nil {
		t.Fatal(err)
	}
	ports, err := exec.Command("docker", "ps", "--filter", "name="+external, "--format", "{{.Ports}}").Output()
	if err != nil || !strings.Contains(string(ports), "127.0.0.1:") || strings.Contains(string(ports), "0.0.0.0:") || strings.Contains(string(ports), "[::]:") {
		t.Errorf("published ports: %q, %v", ports, err)
	}
	address, _ := sh(t, neighbor, `ip -4 -o addr show scope global | awk '{sub("/.*","",$4); print $4; exit}'`)
	address = strings.TrimSpace(address)
	for template, open := range map[string][2]bool{ // example.com and another site
		"shell": {false, false}, "named": {true, false}, "web": {true, true},
	} {
		s := create(t, "alice", template)
		reach := func(host, port string) bool {
			for range 2 { // the network outside may hiccup
				if _, r := sh(t, s, fmt.Sprintf("nc -z -w 4 %s %s", host, port)); r.State == atoll.CommandSucceeded {
					return true
				}
			}
			return false
		}
		for i, site := range []string{"example.com", "www.iana.org"} {
			if got := reach(site, "443"); got != open[i] {
				t.Errorf("%s reaches %s: %v", template, site, got)
			}
		}
		never := map[string]string{
			"the metadata service": "169.254.169.254 80", "a neighbor's agent": address + " 44772",
			"this machine": w.host + " " + port, "this machine by Docker's name": "host.docker.internal " + port, "its gateway": "$(ip -4 route | awk '/^default/{print $3; exit}') " + port,
			"Tailscale's network": "100.100.100.100 80", "IPv4 in IPv6": "::ffff:" + w.host + " " + port,
		}
		if !open[1] {
			never["a public address"] = "1.1.1.1 443"
		}
		for name, target := range never {
			host, port, _ := strings.Cut(target, " ")
			if strings.HasPrefix(target, "$(") {
				host, port = target[:strings.LastIndex(target, " ")], target[strings.LastIndex(target, " ")+1:]
			}
			if _, r := sh(t, s, fmt.Sprintf("nc -z -w 3 %s %s", host, port)); r.State == atoll.CommandSucceeded {
				t.Errorf("%s reaches %s", template, name)
			}
		}
		stop(t, s)
	}
	select {
	case <-reached:
		t.Error("a sandbox reached this machine")
	default:
	}
}

// TestLimits is check 7: who uses up a limit hurts nobody else. No check of
// the disk is here: OpenSandbox does not hold sandboxes to a disk limit on
// every machine, and atoll verify tells whether it does on this one.
func TestLimits(t *testing.T) {
	s, other := create(t, "alice", "shell"), create(t, "bob", "shell")
	fine := func(after string) {
		t.Helper()
		if out, r := sh(t, other, "echo fine"); out != "fine\n" || r.State != atoll.CommandSucceeded {
			t.Errorf("after %s, the other sandbox: %q %+v", after, out, r)
		}
	}

	// The server allows 256 processes. The agent in the sandbox is one of
	// them, and now and then dies of having no room for another thread. The
	// sandbox then ends as failed, and nothing else does.
	bomb, err := s.Start(t.Context(), atoll.Run{Command: "i=0; while [ $i -lt 400 ]; do sleep 5 & i=$((i+1)); done 2>&1; ps | grep -c '[s]leep 5'", Timeout: 2 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(bomb.Stream(t.Context(), 0))
	out := strings.TrimSpace(string(b))
	var n int
	if _, err := fmt.Sscan(out[strings.LastIndex(out, "\n")+1:], &n); err == nil && n > 256 {
		t.Errorf("%d processes", n)
	}
	t.Logf("starting 400 processes ended with %q, %v", out[max(0, len(out)-80):], err)
	if err != nil {
		if i, infoErr := s.Info(t.Context()); !errors.Is(err, atoll.ErrStale) || infoErr != nil || i.State != atoll.Ended || i.EndReason != "failed" {
			t.Fatalf("the sandbox of a fork bomb: %+v %v", i, infoErr)
		}
		s = create(t, "alice", "shell")
	}
	fine("a fork bomb")
	time.Sleep(6 * time.Second)

	// The template allows 128 MiB of memory. The kernel ends the hog, or the
	// shell that waits for it, but not the sandbox.
	if _, r := sh(t, s, "head -c 300m /dev/zero | tail -n 1 >/dev/null"); r.State != atoll.CommandFailed || r.ExitCode == nil || *r.ExitCode != 137 && *r.ExitCode != -1 {
		t.Errorf("300 MiB of memory: %+v", r)
	}
	if i, err := s.Info(t.Context()); err != nil || i.State != atoll.Running {
		t.Errorf("after too much memory, the sandbox itself: %+v %v", i, err)
	}
	fine("too much memory")

	// A command prints 1 MiB at most.
	c, err := s.Start(t.Context(), atoll.Run{Command: "yes; echo ended"})
	if err != nil {
		t.Fatal(err)
	}
	if r, err := c.Wait(t.Context()); err != nil || r.State != atoll.CommandFailed || r.Reason != "output_limit" {
		t.Errorf("endless output: %+v %v", r, err)
	}
	fine("endless output")

	// Two commands at once.
	for i := range 3 {
		_, err := s.Start(t.Context(), atoll.Run{Command: "sleep 60"})
		if (err == nil) != (i < 2) || err != nil && !errors.Is(err, atoll.ErrLimit) {
			t.Errorf("command %d: %v", i+1, err)
		}
	}
	// A file of 1 MiB.
	if err := other.Upload(t.Context(), "/work/large", strings.NewReader(strings.Repeat("x", 1<<20+1))); !errors.Is(err, atoll.ErrInvalid) {
		t.Errorf("a file over the limit: %v", err)
	}
	// Three sandboxes for alice's and bob's organization; carol's has its own.
	create(t, "alice", "shell")
	if _, err := w.people["bob"].client.Create(t.Context(), atoll.Order{Template: "shell"}); !errors.Is(err, atoll.ErrLimit) {
		t.Errorf("a fourth sandbox: %v", err)
	}
	// Carol's organization gets one, and eight requests for it at once.
	if _, err := w.command("quota", "set", w.apps[0]+"/org/"+w.orgs[1], "1", "8", "4096"); err != nil {
		t.Fatal(err)
	}
	var got, refused atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			s, err := w.people["carol"].client.Create(t.Context(), atoll.Order{Template: "shell"})
			switch {
			case err == nil:
				got.Add(1)
				stop(t, s)
			case errors.Is(err, atoll.ErrLimit):
				refused.Add(1)
			default:
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if got.Load() != 1 || refused.Load() != 7 {
		t.Errorf("of eight requests for one place, %d got it and %d were refused", got.Load(), refused.Load())
	}
	fine("everything")
}

// TestOperatorStops is for whoever lost access: their token may still be good,
// and what they started runs on, until an operator ends it.
func TestOperatorStops(t *testing.T) {
	s, other := create(t, "alice", "shell"), create(t, "bob", "shell")
	c, err := s.Start(t.Context(), atoll.Run{Command: "sleep 600", Timeout: 10 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	out, err := w.command("lease", "list", "--tenant", w.apps[0]+"/org/"+w.orgs[0])
	if err != nil {
		t.Fatal(err)
	}
	var leases []struct {
		ID, Actor string
		Commands  int `json:"running_commands"`
	}
	if err := json.Unmarshal([]byte(out), &leases); err != nil {
		t.Fatal(err, out)
	}
	actor := ""
	for _, l := range leases {
		if l.ID == s.ID() && l.Commands == 1 {
			actor = l.Actor
		}
	}
	if len(leases) != 2 || !strings.Contains(actor, w.people["alice"].id) {
		t.Fatalf("listed %s", out)
	}
	if out, err := w.command("lease", "stop", "--actor=x"+actor); err == nil || !strings.Contains(out+err.Error(), "no active lease matches") {
		t.Errorf("stopping nobody's: %v %s", err, out)
	}
	if out, err := w.command("lease", "stop", "--actor="+actor); err != nil || !strings.Contains(out, `"leases_ended": 1`) {
		t.Fatal(out, err)
	}
	if err := await("the sandbox to end", 30*time.Second, func() error {
		i, err := s.Info(t.Context())
		if err == nil && (i.State != atoll.Ended || i.EndReason != "operator") {
			err = fmt.Errorf("%+v", i)
		}
		return err
	}); err != nil {
		t.Error(err)
	}
	if r, err := c.Result(t.Context()); err != nil || !r.Done() {
		t.Errorf("its command: %+v, %v", r, err)
	}
	if i, err := other.Info(t.Context()); err != nil || i.State != atoll.Running {
		t.Errorf("somebody else's: %+v, %v", i, err)
	}
}

// TestCrashes is check 8: atoll is killed at any moment of a creation, and of
// the start of a command. Whoever repeats the call gets one sandbox, the
// command ran once at most, and every place is free in the end.
func TestCrashes(t *testing.T) {
	create(t, "alice", "shell") // verified, and its image is there
	alice := w.people["alice"].client
	crash := func(within time.Duration) {
		time.Sleep(rand.N(within))
		w.kill()
		if err := w.launch(); err != nil {
			t.Error(err)
		}
	}
	before, err := w.alive()
	if err != nil {
		t.Fatal(err)
	}
	states, lost := map[atoll.CommandState]int{}, 0
	for i := range 5 {
		key := fmt.Sprint("crash-", time.Now().UnixNano())
		done := make(chan struct{})
		go func() { defer close(done); crash(1500 * time.Millisecond) }()
		ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
		s, err := alice.Create(ctx, atoll.Order{Template: "shell", Key: key})
		<-done
		if errors.Is(err, context.DeadlineExceeded) {
			// atoll died between noting the creation and sending it. It must
			// not try again, for it cannot know; the place becomes free 10
			// minutes after the sandbox would have expired.
			cancel()
			lost++
			abandoned(t, before)
			continue
		}
		if err != nil && strings.HasSuffix(err.Error(), "did not start: failed") {
			// It died in the middle of the creation. What there was goes.
			cancel()
			lost++
			if err := await("the remains to go", 30*time.Second, func() error {
				n, err := w.alive()
				if err == nil && n != before {
					err = fmt.Errorf("%d sandboxes instead of %d", n, before)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err != nil {
			cancel()
			t.Fatalf("round %d: %v", i, err)
		}
		again, err := alice.Create(ctx, atoll.Order{Template: "shell", Key: key})
		cancel()
		if err != nil || again.ID() != s.ID() {
			t.Fatalf("round %d: another sandbox, %v", i, err)
		}
		if n, err := w.alive(); err != nil || n != before+1 {
			t.Errorf("round %d: %d sandboxes instead of %d, %v", i, n, before+1, err)
		}

		for j := range 3 {
			run := atoll.Run{Command: fmt.Sprintf("echo x >>/ran-%d; sleep 0.2", j), Key: fmt.Sprint("c", j), Timeout: 20 * time.Second}
			done := make(chan struct{})
			go func() { defer close(done); crash(120 * time.Millisecond) }()
			c, err := s.Start(t.Context(), run)
			<-done
			if err != nil {
				t.Fatalf("round %d, command %d: %v", i, j, err)
			}
			if c2, err := s.Start(t.Context(), run); err != nil || c2.ID() != c.ID() {
				t.Errorf("round %d, command %d: another command, %v", i, j, err)
			}
			r, err := c.Result(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			for deadline := time.Now().Add(5 * time.Second); !r.Done() && time.Now().Before(deadline); {
				time.Sleep(200 * time.Millisecond)
				if r, err = c.Result(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			states[r.State]++
			// Read by another command, which may find both places taken by
			// starts whose outcome atoll does not know yet.
			list, err := s.Files(t.Context(), "/")
			if err != nil {
				t.Fatal(err)
			}
			ran := int64(0)
			for _, f := range list {
				if f.Path == fmt.Sprintf("/ran-%d", j) {
					ran = f.Size / 2
				}
			}
			if ran > 1 || r.State == atoll.CommandSucceeded && ran != 1 {
				t.Errorf("round %d, command %d is %s and ran %d times", i, j, r.State, ran)
			}
			if r.State == atoll.CommandStarting {
				break // it holds one of the two places for a while
			}
		}
		stop(t, s)
	}
	t.Logf("commands ended up %v, %d of 5 creations were lost", states, lost)
	if lost == 5 {
		t.Error("no sandbox came up")
	}
	if n, err := w.alive(); err != nil || n != before {
		t.Errorf("%d sandboxes instead of %d, %v", n, before, err)
	}
}

// abandoned checks that the one lease of a lost creation has no sandbox and
// counts until atoll gives it up by itself, for which it is made older.
func abandoned(t *testing.T, before int) {
	t.Helper()
	var id, reason string
	if err := w.atollDB.QueryRow("SELECT id FROM leases WHERE actual='uncertain' AND failure='not_visible' AND checks>=3").Scan(&id); err != nil {
		t.Fatal("no lost creation: ", err)
	}
	if n, err := w.alive(); err != nil || n != before {
		t.Fatalf("%d sandboxes instead of %d, %v", n, before, err)
	}
	if _, err := w.atollDB.Exec("UPDATE leases SET expires=now()-interval '11 minutes',retry_at=NULL WHERE id=$1", id); err != nil {
		t.Fatal(err)
	}
	if err := await("the lease to be released", 30*time.Second, func() error {
		return w.atollDB.QueryRow("SELECT end_reason FROM leases WHERE id=$1 AND actual='gone'", id).Scan(&reason)
	}); err != nil || reason != "absent" {
		t.Fatal(reason, err)
	}
}
