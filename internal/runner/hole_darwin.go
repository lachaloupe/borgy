package runner

import "golang.org/x/sys/unix"

// punchHole gives the first bytes of a file back to the disk: the others keep their place.
func punchHole(fd uintptr, to int64) error {
	// Only whole blocks may go. Fstore_t begins as fpunchhole_t, which the package lacks.
	const block = 4096
	whole := to / block * block
	if whole > 0 {
		if err := unix.FcntlFstore(fd, unix.F_PUNCHHOLE, &unix.Fstore_t{Length: whole}); err != nil {
			return err
		}
	}
	_, err := unix.Pwrite(int(fd), make([]byte, to-whole), whole)
	return err
}
