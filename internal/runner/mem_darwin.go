package runner

import "golang.org/x/sys/unix"

func memory() (int64, error) {
	n, err := unix.SysctlUint64("hw.memsize")
	return int64(n), err
}
