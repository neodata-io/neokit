package disk

import (
	"syscall"
	"testing"
)

// df multiplies block counts by f_frsize; f_bsize is only the preferred I/O
// size, and differs from it on some FUSE and network filesystems.
func TestUsageCountsBlocksInFragmentSizeOnLinux(t *testing.T) {
	st := syscall.Statfs_t{Bsize: 131072, Frsize: 4096}
	if got := blockSize(&st); got != 4096 {
		t.Errorf("blockSize = %d, want Frsize 4096", got)
	}
	// Kernels before 2.6 leave Frsize zero.
	st = syscall.Statfs_t{Bsize: 4096}
	if got := blockSize(&st); got != 4096 {
		t.Errorf("blockSize = %d with no Frsize, want Bsize 4096", got)
	}
}
