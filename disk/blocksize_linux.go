//go:build linux

package disk

import "syscall"

// blockSize is the unit Bavail and Blocks count in: Frsize, as df uses. Bsize
// is the preferred I/O size and differs on some FUSE and network filesystems.
func blockSize(st *syscall.Statfs_t) uint64 {
	if st.Frsize > 0 {
		return uint64(st.Frsize)
	}
	if st.Bsize > 0 {
		return uint64(st.Bsize) // kernels before 2.6 leave Frsize zero
	}
	return 0 // no usable unit: report zero free rather than guess
}
