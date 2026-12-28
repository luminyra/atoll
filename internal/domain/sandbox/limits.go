package sandbox

import (
	"fmt"
	"regexp"
	"time"
)

// Limits bound what tenants use. Fill replaces zero fields with defaults.
type Limits struct {
	// Leases, CPU and MemoryMiB bound the active leases of one tenant, an
	// organization or a person without one: 5, 8 and 16384. A row in quotas
	// replaces them for its tenant.
	Leases, CPU, MemoryMiB int
	// TotalLeases, TotalCPU and TotalMemoryMiB bound those of all tenants
	// together, to protect the machine: 20, 16 and 32768.
	TotalLeases, TotalCPU, TotalMemoryMiB int
	// Commands bounds the commands that run at once in a sandbox: 4.
	Commands int
	// FileBytes bounds one file up or down: 512 MiB.
	FileBytes int64
	// OutputBytes bounds the output of one command: 64 MiB. A command found
	// over it is canceled.
	OutputBytes int64
}

// Fill sets zero fields to their documented defaults.
func (l *Limits) Fill() {
	for _, f := range []struct {
		v *int
		d int
	}{
		{&l.Leases, 5}, {&l.CPU, 8}, {&l.MemoryMiB, 16384},
		{&l.TotalLeases, 20}, {&l.TotalCPU, 16}, {&l.TotalMemoryMiB, 32768},
		{&l.Commands, 4},
	} {
		if *f.v == 0 {
			*f.v = f.d
		}
	}
	if l.FileBytes == 0 {
		l.FileBytes = 512 << 20
	}
	if l.OutputBytes == 0 {
		l.OutputBytes = 64 << 20
	}
}

// TooLargeError returns the refusal error for a file exceeding FileBytes.
func (l Limits) TooLargeError() error {
	return Refuse(ErrInvalid, fmt.Sprintf("a file may have at most %d bytes", l.FileBytes))
}

// Disk closes admission while the disk under the sandboxes is nearly full.
type Disk struct {
	Interval   time.Duration
	MinFreeMiB int64
	// Separate confirms that the backend keeps all that sandboxes write on a
	// partition of its own, so that a sandbox which fills it does not take
	// the machine down. Leases are admitted with it, or when Verify found
	// that every place a sandbox can write to is limited.
	Separate bool
}

// Quota bounds the active leases of one tenant.
type Quota struct{ Leases, CPU, MemoryMiB int }

var tenantName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}/(org|user)/[A-Za-z0-9_-]{1,128}$`)

// ValidateQuota checks a tenant identifier and optional quota limits.
func ValidateQuota(tenant string, q *Quota) error {
	if !tenantName.MatchString(tenant) {
		return Refuse(ErrInvalid, "a tenant is APP/org/ORGANIZATION or APP/user/USER")
	}
	if q != nil && (q.Leases < 0 || q.CPU < 0 || q.MemoryMiB < 0) {
		return Refuse(ErrInvalid, "limits must not be negative")
	}
	return nil
}

// Usage is what the active leases of a tenant, or of all tenants, take.
type Usage struct {
	Leases, CPU, Memory int
}

// Over reports which limit would be exceeded by adding one sandbox of cpu and
// memoryMiB, or empty string if it fits.
func (u Usage) Over(limit Usage, cpu, memoryMiB int) string {
	switch {
	case u.Leases+1 > limit.Leases:
		return fmt.Sprintf("%d at once", limit.Leases)
	case u.CPU+cpu > limit.CPU:
		return fmt.Sprintf("%d CPUs", limit.CPU)
	case u.Memory+memoryMiB > limit.Memory:
		return fmt.Sprintf("%d MiB of memory", limit.Memory)
	}
	return ""
}
