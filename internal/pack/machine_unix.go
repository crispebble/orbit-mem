//go:build darwin || linux

package pack

import "golang.org/x/sys/unix"

// freeBytes is the space a file in the folder dir can take.
func freeBytes(dir string) (int64, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return 0, err
	}
	return int64(st.Bavail) * int64(st.Bsize), nil
}
