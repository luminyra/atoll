package sandboxes

import (
	"context"
	"errors"
	"github.com/luminyra/atoll/internal/domain/sandbox"
	"testing"
)

type vmTemplateProvider struct{ Provider }

func (vmTemplateProvider) ValidateTemplate(image string, cpu, memory int) error {
	if image != "pinned" || cpu != 1 || memory != 256 {
		return errors.New("unmapped image or size")
	}
	return nil
}
func TestVMTemplateCompatibility(t *testing.T) {
	c := sandbox.Capabilities{Isolation: "microvm", Network: "none"}
	valid := sandbox.Version{Image: "pinned", CPU: 1, MemoryMiB: 256}
	if err := templateCompatibility(vmTemplateProvider{}, c, valid); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*sandbox.Version){func(v *sandbox.Version) { v.Image = "old" }, func(v *sandbox.Version) { v.CPU = 2 }, func(v *sandbox.Version) { v.Warm = 1 }, func(v *sandbox.Version) { v.Previews = true }, func(v *sandbox.Version) { v.DiskMiB = 32 }, func(v *sandbox.Version) { v.Domains = []string{"example.com"} }} {
		v := valid
		change(&v)
		if err := templateCompatibility(vmTemplateProvider{}, c, v); !errors.Is(err, sandbox.ErrInvalid) {
			t.Fatal(v, err)
		}
	}
}

type storageRecord struct {
	Store
	recorded    bool
	total, free int64
}

func (s *storageRecord) RecordDiskReading(_ context.Context, _ string, free, total int64) error {
	s.recorded = true
	s.total = total
	s.free = free
	return nil
}
func TestVMStorageReadingUsesHost(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		total, free            int64
		readErr, errorExpected bool
	}{{"real backing volume", 123, 20, false, false}, {"nearly full", 123, 0, false, false}, {"read failed", 0, 0, true, true}, {"invalid capacity", 123, 124, false, true}} {
		t.Run(tc.name, func(t *testing.T) {
			db := new(storageRecord)
			s := &Service{c: Config{Store: db, ReadStorage: func(context.Context) (int64, int64, error) {
				if tc.readErr {
					return 0, 0, errors.New("mount unavailable")
				}
				return tc.total, tc.free, nil
			}}}
			_, err := (diskReader{s}).Handle(t.Context(), readDisk{})
			if (err != nil) != tc.errorExpected || db.recorded == tc.errorExpected || db.recorded && (db.total != tc.total || db.free != tc.free) {
				t.Fatalf("error %v, reading %+v", err, db)
			}
		})
	}
}
