package runner

import "golang.org/x/sys/unix"

// punchHole gives the first bytes of a file back to the disk: the others keep their place.
func punchHole(fd uintptr, to int64) error {
	return unix.Fallocate(int(fd), unix.FALLOC_FL_PUNCH_HOLE|unix.FALLOC_FL_KEEP_SIZE, 0, to)
}
