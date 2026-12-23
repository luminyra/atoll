package app

import (
	"context"
	"time"

	"github.com/luminyra/atoll"
	"github.com/luminyra/obs/telemetry"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

const scope = "github.com/luminyra/atoll"

// observer records how long leases take to start, and refusals.
func observer(ins *telemetry.Instruments) atoll.Observer {
	meter := ins.MeterProvider().Meter(scope)
	started, _ := meter.Float64Histogram("atoll.lease.start.duration", metric.WithUnit("s"),
		metric.WithDescription("Time from the request of a lease to a sandbox that is ready."),
		metric.WithExplicitBucketBoundaries(0.5, 1, 2, 5, 10, 20, 30, 60, 120, 300))
	refused, _ := meter.Int64Counter("atoll.lease.refusals", metric.WithUnit("{lease}"),
		metric.WithDescription("Leases not admitted, by reason: tenant, capacity, unverified, disk or backend."))
	return atoll.Observer{
		Started: func(d time.Duration) { started.Record(context.Background(), d.Seconds()) },
		Refused: func(reason string) {
			refused.Add(context.Background(), 1, metric.WithAttributes(attribute.String("reason", reason)))
		},
	}
}

// watch reports how many leases are in each state, and the free disk space
// under them, when metrics are read.
func watch(ins *telemetry.Instruments, s *atoll.Service) error {
	_, err := ins.MeterProvider().Meter(scope).Int64ObservableGauge("atoll.disk.free", metric.WithUnit("By"),
		metric.WithDescription("Free space of the disk under the sandboxes when it was last read. Missing when no reading is recent."),
		metric.WithInt64Callback(func(ctx context.Context, o metric.Int64Observer) error {
			free, ok, err := s.FreeDisk(ctx)
			if err == nil && ok {
				o.Observe(free << 20)
			}
			return err
		}))
	if err != nil {
		return err
	}
	_, err = ins.MeterProvider().Meter(scope).Int64ObservableGauge("atoll.leases", metric.WithUnit("{lease}"),
		metric.WithDescription("Active leases by state."),
		metric.WithInt64Callback(func(ctx context.Context, o metric.Int64Observer) error {
			c, err := s.Counts(ctx)
			if err != nil {
				return err
			}
			for state, n := range map[string]int64{"queued": c.Queued, "uncertain": c.Uncertain, "starting": c.Starting, "running": c.Running, "stopping": c.Stopping} {
				o.Observe(n, metric.WithAttributes(attribute.String("state", state)))
			}
			return nil
		}))
	return err
}
