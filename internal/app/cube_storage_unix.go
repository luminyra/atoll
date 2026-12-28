//go:build darwin || linux

package app

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"syscall"
)

// The worker data volume must be a distinct filesystem visible to Atoll.
// Reject an unmounted directory (or a bind mount of the parent's filesystem).
func cubeMountSpace(path string) (int64, int64, error) {
	actual, err := filepath.EvalSymlinks(path)
	if err != nil {
		return 0, 0, err
	}
	if actual == "/" {
		return 0, 0, errors.New("the host root is not a dedicated worker volume")
	}
	// Open both directories before inspecting them; a later unmount cannot change
	// the filesystem measured through this descriptor.
	f, err := os.Open(actual)
	if err != nil {
		return 0, 0, err
	}
	defer f.Close()
	dir, err := f.Stat()
	if err != nil {
		return 0, 0, err
	}
	if !dir.IsDir() {
		return 0, 0, errors.New("not a directory")
	}
	parent, err := os.Stat(filepath.Dir(actual))
	if err != nil {
		return 0, 0, err
	}
	if dir.Sys().(*syscall.Stat_t).Dev == parent.Sys().(*syscall.Stat_t).Dev {
		return 0, 0, errors.New("not a distinct mounted filesystem")
	}
	var stat syscall.Statfs_t
	if err = syscall.Fstatfs(int(f.Fd()), &stat); err != nil {
		return 0, 0, err
	}
	size := uint64(stat.Bsize)
	blocks, avail := uint64(stat.Blocks), uint64(stat.Bavail)
	if size == 0 || blocks == 0 || avail > blocks || blocks > math.MaxInt64/size {
		return 0, 0, errors.New("invalid filesystem capacity")
	}
	return int64(blocks*size) >> 20, int64(avail*size) >> 20, nil
}
