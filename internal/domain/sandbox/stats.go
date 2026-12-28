package sandbox

import "time"

// Stats is a snapshot of a sandbox workload, excluding networking sidecars.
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
