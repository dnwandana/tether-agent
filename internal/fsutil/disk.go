package fsutil

import "syscall"

// DiskSpace returns the free bytes for a normal user and the total bytes of the file system of dir.
func DiskSpace(dir string) (free, total uint64, err error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, 0, err
	}
	// The types of the fields differ between Linux and macOS.
	size := uint64(st.Bsize)
	return uint64(st.Bavail) * size, uint64(st.Blocks) * size, nil
}
