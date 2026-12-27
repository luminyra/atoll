package atoll

import (
	"context"
	"net/http"
	"time"
)

// Stats describes the sandbox workload, excluding its network sidecar.
// CPU is a percentage of one core, or nil without two comparable readings.
// Memory is working-set bytes. Block I/O counters start at container creation.
type Stats struct {
	At          time.Time `json:"at"`
	CPU         *float64  `json:"cpu"`
	CPULimit    float64   `json:"cpuLimit"`
	Memory      int64     `json:"memory"`
	MemoryLimit int64     `json:"memoryLimit"`
	PIDs        int64     `json:"pids"`
	ReadBytes   int64     `json:"readBytes"`
	WriteBytes  int64     `json:"writeBytes"`
}

// Stats takes a fresh reading of the running sandbox. Reading Docker's
// current and previous CPU counters can take several seconds.
func (s *Sandbox) Stats(ctx context.Context) (Stats, error) {
	var out Stats
	err := s.c.call(ctx, http.MethodGet, s.path("/stats"), "", nil, &out, 0)
	return out, err
}
