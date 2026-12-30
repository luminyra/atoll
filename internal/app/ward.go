package app

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/luminyra/atoll"
	"github.com/luminyra/dove"
	dovenats "github.com/luminyra/dove/nats"
	"github.com/luminyra/ward/event"
	ward "github.com/luminyra/ward/sdk/go"
	"github.com/luminyra/ward/sdk/go/apps"
	"github.com/nats-io/nats.go/jetstream"
)

// deleter passes deletions on to the controller, once there is one: the
// internal listener takes webhooks while atoll still migrates. Until then it
// fails, and Ward sends the event again.
type deleter struct{ atomic.Pointer[atoll.Service] }

func (d *deleter) callerDeleted(ctx context.Context, app, id string, at time.Time) error {
	s := d.Load()
	if s == nil {
		return errors.New("atoll is starting")
	}
	return s.CallerDeleted(ctx, app, id, at)
}

// deletions act on the users, machines and apps that Ward deleted. One that is
// gone never comes back, so neither a repeated event nor the order matters. Ward
// sends one of a user for each app. An app goes once Ward, asked at directory, says
// itself that it is gone.
func deletions(d *deleter, directory *apps.Directory, logger *slog.Logger) ward.Events {
	return ward.Events{
		App: func(ctx context.Context, m event.Message[event.AppData]) error {
			return directory.WhenDeleted(func(ctx context.Context, app string) error {
				s := d.Load()
				if s == nil {
					return errors.New("atoll is starting")
				}
				return s.AppDeleted(ctx, app, m.Timestamp)
			}, logger)(ctx, m)
		},
		User: func(ctx context.Context, m event.Message[event.UserData]) error {
			if m.Type != event.UserDeleted {
				return nil
			}
			return d.callerDeleted(ctx, m.Data.AppID, m.Data.UserID, m.Timestamp)
		},
		Machine: func(ctx context.Context, m event.Message[event.MachineData]) error {
			if m.Type != event.MachineDeleted {
				return nil
			}
			return d.callerDeleted(ctx, m.Data.AppID, m.Data.UserID, m.Timestamp)
		},
	}
}

// wardConsumer consumes Ward's events of deletions through one durable that
// all replicas share. NATS, or Ward's stream, may come later: atoll serves on
// without them, and subscribes once they are there. An event is never given
// up while the database is away.
func wardConsumer(cfg WardEvents, d *deleter, directory *apps.Directory, logger *slog.Logger) (*dove.Consumer, func(context.Context) error, error) {
	nc, err := dovenats.Connect(cfg.NATS, dovenats.ConnectOptions{Name: "atoll", Logger: logger, Retry: true})
	if err != nil {
		return nil, nil, err
	}
	js, err := jetstream.New(nc)
	if err == nil {
		var consumer *dove.Consumer
		consumer, err = dovenats.NewConsumer(dovenats.Config{JS: js, Stream: cfg.Stream},
			dovenats.Subscription{Topic: event.Filter(cfg.SubjectPrefix, "", "*.deleted"), Group: cfg.Group},
			deletions(d, directory, logger).Dove(), dove.ConsumerConfig{Concurrency: 2, Logger: logger.With(slog.String("source", "ward events"))})
		if err == nil {
			return consumer, func(context.Context) error { nc.Close(); return nil }, nil
		}
	}
	nc.Close()
	return nil, nil, err
}
