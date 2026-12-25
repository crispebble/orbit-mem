package pack

import "golang.org/x/sys/unix"

// memoryBytes is the memory of this computer, without what the kernel keeps for itself.
func memoryBytes() (int64, error) {
	var st unix.Sysinfo_t
	if err := unix.Sysinfo(&st); err != nil {
		return 0, err
	}
	return int64(st.Totalram) * int64(st.Unit), nil
}
