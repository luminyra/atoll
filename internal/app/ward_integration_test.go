//go:build integration

package app

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/luminyra/cask"
	"github.com/luminyra/cask/casktest"
	"github.com/luminyra/dove"
	dovenats "github.com/luminyra/dove/nats"
	"github.com/luminyra/hail"
	"github.com/luminyra/ward/event"
	"github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

func body(t *testing.T, typ event.Type, app, id string) []byte {
	t.Helper()
	var data any = event.UserData{AppID: app, UserID: id, User: event.User{UserID: id}}
	if event.IsMachine(id) {
		data = event.MachineData{AppID: app, UserID: id, Machine: event.Machine{MachineID: id}}
	}
	b, err := json.Marshal(event.Message[any]{Type: typ, Timestamp: time.Now().UTC(), Data: data})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestWardDeletions runs atoll, and has Ward tell of deletions over NATS,
// whose stream comes later than atoll, and by webhook.
func TestWardDeletions(t *testing.T) {
	ctx := t.Context()
	broker, err := server.NewServer(&server.Options{Host: "127.0.0.1", Port: -1, JetStream: true, StoreDir: t.TempDir(), NoLog: true, NoSigs: true})
	if err != nil {
		t.Fatal(err)
	}
	go broker.Start()
	t.Cleanup(func() { broker.Shutdown(); broker.WaitForShutdown() })
	if !broker.ReadyForConnections(10 * time.Second) {
		t.Fatal("NATS did not start")
	}
	// An OpenSandbox and a Ward that are away: neither is needed here.
	away := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(away.Close)
	url := casktest.URL(t, "ATOLL_TEST_DATABASE_URL")
	secret, err := hail.ParseSecret(whsecTest)
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(ctx)
	bound, ended := make(chan map[string]net.Addr, 1), make(chan error, 1)
	go func() {
		ended <- Run(ctx, nil, Options{Log: io.Discard, Started: func(a map[string]net.Addr) { bound <- a }, Lookup: env(map[string]string{
			"ATOLL_DATABASE_URL": url, "ATOLL_PROVIDER": "opensandbox", "ATOLL_ORIGIN": away.URL, "ATOLL_BACKEND_ID": "eu", "ATOLL_PROVIDER_KEY": "k",
			"ATOLL_ADDR": "127.0.0.1:0", "ATOLL_INTERNAL_ADDR": "127.0.0.1:0", "ATOLL_WARD_ORIGIN": away.URL, "ATOLL_USERS": "internal", "ATOLL_NETWORK_HOSTS": "11.0.0.7",
			"ATOLL_AUTH_ISSUER": "https://ward.example", "ATOLL_AUTH_APPS": "app",
			"ATOLL_WARD_EVENTS_ENABLED": "true", "ATOLL_WARD_EVENTS_NATS_URL": broker.ClientURL(), "ATOLL_WARD_WEBHOOK_SECRETS": whsecTest,
		})})
	}()
	var internal string
	select {
	case a := <-bound:
		internal = "http://" + a["internal"].String()
	case err := <-ended:
		t.Fatal(err)
	}
	defer func() {
		stop()
		if err := <-ended; err != nil {
			t.Error(err)
		}
	}()
	db, err := cask.Open("pgx", cask.PoolConfig{URL: url}, cask.Config{Dialect: cask.Postgres})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })

	nc, err := natsgo.Connect(broker.ClientURL())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	js, err := jetstream.New(nc)
	if err != nil {
		t.Fatal(err)
	}
	pub := dovenats.NewStreamPublisher(js, jetstream.StreamConfig{Name: "WARD_EVENTS", Subjects: []string{"ward.events.>"}, Duplicates: time.Minute})
	publish := func(id string, typ event.Type, app, who string) {
		t.Helper()
		if err := pub.Publish(t.Context(), dove.Message{ID: id, Topic: event.Subject("", app, typ), Key: who, Payload: body(t, typ, app, who)}); err != nil {
			t.Fatal(err)
		}
	}
	post := func(id string, b []byte, s hail.Secret, want int) {
		t.Helper()
		r, err := http.NewRequestWithContext(t.Context(), http.MethodPost, internal+"/hooks/ward", strings.NewReader(string(b)))
		if err != nil {
			t.Fatal(err)
		}
		hail.SetHeaders(r.Header, id, time.Now(), b, s)
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("webhook %s: %d, want %d", id, resp.StatusCode, want)
		}
	}
	publish("e1", event.UserUpdated, "app", "user_updated")
	publish("e2", event.UserDeleted, "app", "user_1")
	publish("e3", event.MachineDeleted, "app", "machine_1")
	gone := body(t, event.UserDeleted, "app", "user_2")
	other, err := hail.ParseSecret("whsec_" + base64.StdEncoding.EncodeToString([]byte("another secret of 24 b..")))
	if err != nil {
		t.Fatal(err)
	}
	post("e4", gone, other, http.StatusUnauthorized)
	post("e4", gone, secret, http.StatusNoContent)
	post("e4", gone, secret, http.StatusNoContent)
	publish("e4", event.UserDeleted, "app", "user_2")
	post("e5", body(t, event.MachineUpdated, "app", "machine_2"), secret, http.StatusNoContent)
	post("e6", body(t, event.MachineDeleted, "app", "machine_3"), secret, http.StatusNoContent)

	want := "machine_1 machine_3 user_1 user_2"
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		got, err := db.Get[string](t.Context(), "SELECT coalesce(string_agg(id,' ' ORDER BY id),'') FROM deleted_callers WHERE app_id='app'")
		if err != nil {
			t.Fatal(err)
		}
		if got == want {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("deleted %q, want %q", got, want)
		}
	}
}

// A webhook that arrives while atoll migrates is refused, for Ward to send
// again.
func TestDeletionBeforeTheController(t *testing.T) {
	if err := deletions(new(deleter), nil, slog.Default()).Handle(t.Context(), "e1", body(t, event.UserDeleted, "app", "user_1")); err == nil {
		t.Fatal("taken before there is a controller")
	}
}
