//go:build !linux && !darwin

package cli

// freeDiskBytes reports that the free space is unknown. VACUUM then fails
// without a change to the database when the disk is full.
func freeDiskBytes(string) (free uint64, known bool, err error) { return 0, false, nil }
