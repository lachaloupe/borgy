# borgy as a service

Nothing needs it on a machine that you use yourself, as the first command starts borgy.
A machine that is to work by itself runs it as a service:

```sh
borgy daemon install     # starts with the machine, and again if it fails
borgy daemon status      # fails if it doesn't run
borgy daemon logs        # --follow for what comes too
borgy daemon stop        # until the next command, or the machine restarts
borgy daemon restart     # in the same process
borgy daemon uninstall   # its directory stays
```

Jobs go on through all of these.
`borgy daemon restart` has it be the new version after an upgrade, which the [installer](../README.md) does by itself, and a leader then [upgrades its machines](machines.md#upgrades).

## Who it runs as

borgy runs as whoever installs it, and so do its jobs:

- `borgy daemon install` runs it as you: jobs can do what you can.
- `sudo borgy daemon install` runs it as root, with a cluster of its own, which `sudo borgy job run` uses: jobs can install packages, and do anything else to the machine.

That is the only choice borgy has on the matter, and each machine has its own.
As you is best for what is already yours, such as your files and your Docker; as root is for jobs that look after the machine.
To let someone, or an agent, do only some things as root, put something that checks requests in front of its [socket](jobs.md#over-http).

## With systemd

It is `borgy.service`, the user's or the system's, and gets `PATH`, `HOME` and `DOCKER_HOST` as they are when you install it: `borgy daemon install` again changes them.
A user's services end when they log out, and so do their jobs, unless the user lingers: `install` asks for it, and says what to run if it is refused.
`uninstall` leaves that as it is.

## On macOS

It is `com.lachaloupe.borgy` for launchd, and as a user, it starts when they log in rather than with the machine.
It was never tried yet.
