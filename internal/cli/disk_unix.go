//go:build linux || darwin

package cli

import "syscall"

// freeDiskBytes returns the space that an unprivileged process can use.
func freeDiskBytes(path string) (free uint64, known bool, err error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(path, &stat); err != nil {
		return 0, false, err
	}
	return stat.Bavail * uint64(stat.Bsize), true, nil //nolint:gosec // G115: a block size is never negative.
}
