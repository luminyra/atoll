//go:build integration

package integration

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"uuid"

	_ "github.com/jackc/pgx/v5/stdlib"
	ward "github.com/luminyra/ward/sdk/go"

	atoll "github.com/luminyra/atoll/sdk/go"
)

// image is Alpine 3.23.
const image = "alpine@sha256:469c9ea410b9215eaee7976ba6c0639039b444be8e5d638f7abbada189971eb2"

// credential is the password of the credential echo.
const credential = "acceptance-value"

// w is what the tests run against.
var w *world

type world struct {
	dir, issuer, origin, ready, docker string
	previews                           string // the address of the previews
	host                               string // this machine's address
	env                                []string
	wardDB, atollDB                    *sql.DB
	wardProcess                        *exec.Cmd

	mu    sync.Mutex
	atoll *exec.Cmd

	apps   [2]string
	orgs   [2]string
	people map[string]*person
}

// person is a machine of Ward, which is what an agent signs in as.
type person struct {
	id     string
	tokens *ward.MachineTokens
	client *atoll.Client
}

func TestMain(m *testing.M) {
	flag.Parse()
	if os.Getenv("ISLE_DOCKER") == "" {
		fmt.Println("run sh run.sh")
		os.Exit(1)
	}
	os.Exit(run(m))
}

func run(m *testing.M) (code int) {
	dir, err := os.MkdirTemp("", "atoll-acceptance-")
	if err != nil {
		fmt.Println(err)
		return 1
	}
	defer os.RemoveAll(dir)
	w = &world{dir: dir, people: map[string]*person{}, docker: os.Getenv("ISLE_DOCKER")}
	defer w.close()
	if err := w.start(); err != nil {
		fmt.Println(err)
		w.logs()
		return 1
	}
	code = m.Run()
	if err := errors.Join(w.settle(), w.quit()); err != nil {
		fmt.Println(err)
		code = 1
	}
	if code != 0 {
		w.logs()
	}
	return code
}

func (w *world) logs() {
	rows, err := w.atollDB.Query("SELECT concat_ws(' ',id,desired,actual,end_reason,failure,created_at,ended_at) FROM leases ORDER BY created_at")
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var line string
			_ = rows.Scan(&line)
			fmt.Println("lease", line)
		}
	}
	all, _ := os.ReadFile(filepath.Join(w.dir, "atoll.log"))
	for line := range strings.Lines(string(all)) {
		if (strings.Contains(line, `"WARN"`) || strings.Contains(line, `"ERROR"`)) && !strings.Contains(line, "share the kernel") {
			fmt.Print(line)
		}
	}
	for _, name := range []string{"ward.log", "atoll.log"} {
		b, _ := os.ReadFile(filepath.Join(w.dir, name))
		fmt.Printf("--- end of %s\n%s\n", name, b[max(0, len(b)-6000):])
	}
}

func (w *world) close() {
	w.kill()
	if w.wardProcess != nil {
		_ = w.wardProcess.Process.Kill()
		_ = w.wardProcess.Wait()
	}
}

func port() string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	defer l.Close()
	return l.Addr().String()
}

func (w *world) database(name string) (*sql.DB, string, error) {
	base := os.Getenv("ATOLL_TEST_DATABASE_URL")
	admin, err := sql.Open("pgx", base)
	if err != nil {
		return nil, "", err
	}
	defer admin.Close()
	if _, err := admin.Exec("CREATE DATABASE " + name); err != nil {
		return nil, "", err
	}
	u, err := url.Parse(base)
	if err != nil {
		return nil, "", err
	}
	u.Path = "/" + name
	db, err := sql.Open("pgx", u.String())
	return db, u.String(), err
}

// wardSource returns the directory of the workspace's ward, or outside it of
// the ward on main: atoll needs its authz.enabled.
func wardSource() (string, error) {
	const module = "github.com/luminyra/ward"
	if dir, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", module).Output(); err == nil {
		return strings.TrimSpace(string(dir)), nil
	}
	out, err := exec.Command("go", "mod", "download", "-json", module+"@main").Output()
	if err != nil {
		return "", fmt.Errorf("find ward: %w", err)
	}
	var m struct{ Dir string }
	return m.Dir, json.Unmarshal(out, &m)
}

func (w *world) build(dir, command string) (string, error) {
	out := filepath.Join(w.dir, command)
	cmd := exec.Command("go", "build", "-o", out, "./cmd/"+command)
	cmd.Dir = dir
	if b, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("build %s: %w\n%s", command, err, b)
	}
	return out, nil
}

// spawn starts a program whose output goes to a log.
func (w *world) spawn(path string, env []string) (*exec.Cmd, error) {
	log, err := os.OpenFile(path+".log", os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	defer log.Close()
	cmd := exec.Command(path)
	cmd.Env, cmd.Stdout, cmd.Stderr = append(os.Environ(), env...), log, log
	return cmd, cmd.Start()
}

func await(what string, within time.Duration, ok func() error) error {
	for deadline := time.Now().Add(within); ; time.Sleep(50 * time.Millisecond) {
		err := ok()
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s: %w", what, err)
		}
	}
}

func up(url string) func() error {
	return func() error {
		res, err := http.Get(url)
		if err != nil {
			return err
		}
		defer res.Body.Close()
		if res.StatusCode != 200 {
			b, _ := io.ReadAll(res.Body)
			return fmt.Errorf("%s: %s", res.Status, b)
		}
		return nil
	}
}

func (w *world) start() error {
	var wardURL, atollURL string
	var err error
	if w.wardDB, wardURL, err = w.database("ward"); err != nil {
		return err
	}
	if w.atollDB, atollURL, err = w.database("atoll"); err != nil {
		return err
	}
	source, err := wardSource()
	if err != nil {
		return err
	}
	wardBinary, err := w.build(source, "ward")
	if err != nil {
		return err
	}
	if _, err := w.build("..", "atoll"); err != nil {
		return err
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return err
	}
	addr, internal := port(), port()
	w.issuer = "http://" + addr
	if w.wardProcess, err = w.spawn(wardBinary, []string{
		"WARD_ISSUER=" + w.issuer, "WARD_HTTP_ADDR=" + addr, "WARD_GRPC_ADDR=" + port(), "WARD_INTERNAL_ADDR=" + internal,
		"WARD_DATABASE_URL=" + wardURL, "WARD_AUTHZ_ENABLED=true", "WARD_SMTP_ADDR=127.0.0.1:9", "WARD_SMTP_FROM=ward@example.com",
		"WARD_RATE_LIMITS_CLIENT_IP=6000/1m burst=1000",
		"WARD_TOKENS_SIGNING_KEYS=" + string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
	}); err != nil {
		return err
	}
	if err := await("ward", 30*time.Second, up("http://"+internal+"/readyz")); err != nil {
		return err
	}

	// The address by which this machine reaches others; nothing is sent.
	c, err := net.Dial("udp4", "192.0.2.1:9")
	if err != nil {
		return err
	}
	w.host = c.LocalAddr().(*net.UDPAddr).IP.String()
	c.Close()
	addr, internal, w.previews = port(), port(), port()
	w.origin, w.ready = "http://"+addr, "http://"+internal+"/readyz"

	if err := w.populate(); err != nil {
		return fmt.Errorf("populate ward: %w", err)
	}
	if err := os.WriteFile(filepath.Join(w.dir, "credentials.toml"), []byte("echo = \"user:"+credential+"\"\n"), 0o600); err != nil {
		return err
	}
	w.env = []string{
		"ATOLL_USERS=internal", "ATOLL_ADDR=" + addr, "ATOLL_INTERNAL_ADDR=" + internal, "ATOLL_DATABASE_URL=" + atollURL,
		"ATOLL_WARD_ORIGIN=" + w.issuer, "ATOLL_AUTH_ISSUER=" + w.issuer, "ATOLL_AUTH_APPS=" + w.apps[0] + "," + w.apps[1],
		"ATOLL_BACKEND_ID=acceptance", "ATOLL_PROVIDER=docker", "ATOLL_DOCKER_SOCKET=" + w.docker, "ATOLL_DOCKER_PIDS=256",
		"ATOLL_NETWORK_HOSTS=" + w.host, "ATOLL_NETWORK_NO_PUBLIC_ADDRESS=true", "ATOLL_DISK_SEPARATE_PARTITION=true", "ATOLL_PROBE_IMAGE=" + image, "ATOLL_LEASES_LIMIT=3", "ATOLL_LEASES_RECONCILE=500ms",
		"ATOLL_COMMANDS_LIMIT=2", "ATOLL_COMMANDS_OUTPUT_MIB=1", "ATOLL_COMMANDS_WATCH=500ms", "ATOLL_FILES_MAX_MIB=1", "ATOLL_DISK_MIN_FREE_MIB=1024",
		"ATOLL_CREDENTIALS_FILE=" + filepath.Join(w.dir, "credentials.toml"),
		"ATOLL_PREVIEW_URL=http://*.preview.localhost:" + w.previews[strings.LastIndex(w.previews, ":")+1:], "ATOLL_PREVIEW_ADDR=" + w.previews,
	}
	if err := w.serve(); err != nil {
		return err
	}
	// Nothing was verified yet: atoll must not hand out sandboxes.
	if err := w.publish("shell", 1, `public = false`); err != nil {
		return err
	}
	if _, err := w.people["alice"].client.Create(context.Background(), atoll.Order{Template: "shell"}); !errors.Is(err, atoll.ErrUnavailable) {
		return fmt.Errorf("a sandbox before atoll verify: %v", err)
	}
	return nil
}

// verify is TestNetwork's, and what every other test needs.
var verify = sync.OnceValues(func() (string, error) {
	out, err := w.command("verify")
	if err != nil {
		return out, err
	}
	return out, await("the disk reading", time.Minute, func() error {
		s, err := w.people["alice"].client.Create(context.Background(), atoll.Order{Template: "shell"})
		if err == nil {
			err = s.Stop(context.Background())
		}
		return err
	})
})

// populate adds two apps, two organizations and machines to Ward.
func (w *world) populate() error {
	now := time.Now()
	exec := func(statement string, args ...any) error {
		_, err := w.wardDB.Exec(statement, args...)
		return err
	}
	pool := uuid.NewV7().String()
	if err := exec("INSERT INTO pools(id) VALUES($1)", pool); err != nil {
		return err
	}
	for i := range w.apps {
		w.apps[i] = uuid.NewV7().String()
		if err := exec("INSERT INTO apps(id,pool_id,name,created_at) VALUES($1,$2,$3,$4)", w.apps[i], pool, fmt.Sprint("app", i), now); err != nil {
			return err
		}
	}
	w.orgs = [2]string{uuid.NewV7().String(), uuid.NewV7().String()}
	for _, o := range w.orgs {
		if err := exec("INSERT INTO organizations(id,pool_id,name,created_at) VALUES($1,$2,'org',$3)", o, pool, now); err != nil {
			return err
		}
	}
	for _, p := range []struct {
		name, app string
		org       any
		roles     string
	}{
		{"alice", w.apps[0], w.orgs[0], "sandbox_builder"},
		{"bob", w.apps[0], w.orgs[0], "sandbox_builder"},
		{"carol", w.apps[0], w.orgs[1], "sandbox_builder"},
		{"dave", w.apps[0], nil, "sandbox_builder"},
		{"erin", w.apps[1], w.orgs[0], "sandbox_builder"},
		{"frank", w.apps[0], w.orgs[0], ""},
	} {
		id := uuid.NewV7().String()
		key, _, err := ward.GenerateMachineKey()
		if err != nil {
			return err
		}
		kid, err := ward.MachineKeyID(key.Public())
		if err != nil {
			return err
		}
		der, err := x509.MarshalPKIXPublicKey(key.Public())
		if err != nil {
			return err
		}
		if err := errors.Join(
			exec(`INSERT INTO machines(id,app_id,pool_id,kind,display_name,organization_id,roles,organization_roles,created_at,updated_at)
 VALUES($1,$2,$3,'agent',$4,$5,$6,$6,$7,$7)`, id, p.app, pool, p.name, p.org, p.roles, now),
			exec("INSERT INTO machine_keys(machine_id,id,public_key,name,created_at) VALUES($1,$2,$3,'key',$4)", id, kid, der, now),
		); err != nil {
			return err
		}
		tokens, err := ward.NewMachineTokens(ward.MachineConfig{Issuer: w.issuer, MachineID: "machine_" + id, Key: key})
		if err != nil {
			return err
		}
		client, err := atoll.New(atoll.Config{URL: w.origin, Token: tokens.Token})
		if err != nil {
			return err
		}
		w.people[p.name] = &person{id: id, tokens: tokens, client: client}
	}
	return nil
}

// serve starts atoll and waits until it takes requests.
func (w *world) serve() error {
	if err := w.launch(); err != nil {
		return err
	}
	return await("atoll", 30*time.Second, up(w.ready))
}

func (w *world) launch() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	var err error
	w.atoll, err = w.spawn(filepath.Join(w.dir, "atoll"), w.env)
	return err
}

// kill ends atoll as a crash would.
func (w *world) kill() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.atoll != nil {
		_ = w.atoll.Process.Kill()
		_ = w.atoll.Wait()
		w.atoll = nil
	}
}

// quit ends atoll as its operator would, and checks that it leaves nothing
// behind, the sandboxes that it kept in advance included.
func (w *world) quit() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.atoll == nil {
		return nil
	}
	if err := w.atoll.Process.Signal(syscall.SIGTERM); err != nil {
		return err
	}
	err := w.atoll.Wait()
	w.atoll = nil
	out, e := exec.Command("docker", "-H", "unix://"+w.docker, "ps", "-a", "--filter", "label=isle-owner=atoll", "--format", "{{.Names}}").Output()
	if left := strings.Fields(string(out)); len(left) > 0 {
		e = errors.Join(e, fmt.Errorf("left behind: %q", left))
	}
	return errors.Join(err, e)
}

// command runs one of atoll's operators' commands.
func (w *world) command(args ...string) (string, error) {
	cmd := exec.Command(filepath.Join(w.dir, "atoll"), args...)
	var out, log bytes.Buffer
	cmd.Env, cmd.Stdout, cmd.Stderr = append(os.Environ(), w.env...), &out, &log
	if err := cmd.Run(); err != nil {
		return out.String(), fmt.Errorf("atoll %s: %w\n%s", strings.Join(args, " "), err, log.String())
	}
	return out.String(), nil
}

// publish publishes a template of both apps, whose version its cpu tells.
func (w *world) publish(name string, cpu int, more string) error {
	file := filepath.Join(w.dir, name+".toml")
	if err := os.WriteFile(file, fmt.Appendf(nil, "name = %q\nimage = %q\ncpu = %d\nmemory_mib = 128\ndefault_ttl = \"10m\"\nmax_ttl = \"1h\"\nallow = [%q, %q]\n%s\n",
		name, image, cpu, w.apps[0], w.apps[1], more), 0o600); err != nil {
		return err
	}
	_, err := w.command("template", "publish", file)
	return err
}

// alive returns how many sandboxes Docker has, whatever atoll thinks.
func (w *world) alive() (int, error) {
	out, err := exec.Command("docker", "-H", "unix://"+w.docker, "ps", "-aq", "--filter", "label=isle-owner=atoll", "--filter", "label=isle-role=sandbox").Output()
	return len(strings.Fields(string(out))), err
}

// settle stops every sandbox and checks that none stays.
func (w *world) settle() error {
	for _, p := range w.people {
		list, err := p.client.Sandboxes(context.Background())
		if err != nil {
			return err
		}
		for _, i := range list {
			if i.State != atoll.Ended {
				if err := p.client.Sandbox(i.ID).Stop(context.Background()); err != nil {
					return err
				}
			}
		}
	}
	return await("sandboxes end", 2*time.Minute, func() error {
		n, err := w.alive()
		if err == nil && n > 0 {
			err = fmt.Errorf("%d are left", n)
		}
		var active int
		if err == nil {
			err = w.atollDB.QueryRow("SELECT count(*) FROM leases WHERE actual<>'gone'").Scan(&active)
		}
		if err == nil && active > 0 {
			err = fmt.Errorf("%d leases still count", active)
		}
		return err
	})
}

// create returns a sandbox that ends with the test.
func create(t *testing.T, who, template string) *atoll.Sandbox {
	t.Helper()
	if out, err := verify(); err != nil {
		t.Fatal(err, out)
	}
	s, err := w.people[who].client.Create(t.Context(), atoll.Order{Template: template})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stop(t, s) })
	return s
}

func stop(t *testing.T, s *atoll.Sandbox) {
	t.Helper()
	ctx := context.WithoutCancel(t.Context())
	if err := s.Stop(ctx); err != nil {
		t.Error(err)
	}
	if err := await("the sandbox ends", time.Minute, func() error {
		i, err := s.Info(ctx)
		if err == nil && i.State != atoll.Ended {
			err = errors.New(string(i.State))
		}
		return err
	}); err != nil {
		t.Error(err)
	}
}

// sh runs a command to its end.
func sh(t *testing.T, s *atoll.Sandbox, line string) (string, atoll.Result) {
	t.Helper()
	c, err := s.Start(t.Context(), atoll.Run{Command: line, Timeout: 2 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	return finish(t, c)
}

func finish(t *testing.T, c *atoll.Command) (string, atoll.Result) {
	t.Helper()
	b, err := io.ReadAll(c.Stream(t.Context(), 0))
	if err != nil {
		t.Fatal(err)
	}
	r, err := c.Wait(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return string(b), r
}
