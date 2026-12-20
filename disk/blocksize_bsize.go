//go:build darwin || freebsd || aix

package disk

import "syscall"

// blockSize is the unit Bavail and Blocks count in. These platforms have no
// Frsize; their Bsize is the fundamental block size.
func blockSize(st *syscall.Statfs_t) uint64 {
	return uint64(st.Bsize)
}
