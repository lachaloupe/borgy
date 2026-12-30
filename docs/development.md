# Development

Only Docker and make are needed: Go and the checks run in containers.

```sh
make build         # borgy, in bin/
make -j4 lint      # commit messages, shell scripts, generated files, Go code, known vulnerabilities
make test          # unit tests, with the race detector
make -j4 e2e       # end-to-end checks: e2e/*.sh
make cover         # the coverage of the two together, against the floors in ci/coverage.sh
make dist          # the files of a release, in dist/
make generate      # after changing a command's arguments
```

The CLI is built with [lachaloupe/cli](https://github.com/lachaloupe/cli): each command's flags come from its handler's argument struct, and `cligen` writes `cmd/borgy/main.cli.go` from it.

`make e2e` needs the host's Docker socket for `e2e/docker.sh`, which runs jobs in the host's Docker.
`e2e/service.sh` runs in a container with a systemd of its own, which `ci/service.sh` restarts halfway, and `e2e/machines.sh` makes a cluster of several containers.

## Layout

- `cmd/borgy`: the CLI, which starts a leader if there is none, or goes to that of a context.
- `internal/job`: what a job is.
- `internal/api`: how the CLI and the leader talk.
- `internal/leader`: decides when and where jobs run, and follows them.
- `internal/stream`: connections to what runs in a job.
- `internal/worker`: runs jobs for a leader on another machine.
- `internal/identity`: a machine's key.
- `internal/release`: the borgy of other systems, from its release.
- `internal/runner`: runs jobs, in a way that they outlive the leader.
- `internal/service`: has systemd or launchd run borgy.
- `internal/store`: keeps the state in SQLite.
- `e2e/`: end-to-end checks, run by `make e2e`.

## Releases

A tag `v*` on GitHub makes a release, by [a workflow](../.github/workflows/release.yml): it runs the tests on each processor, then `make dist` with the tag as `VERSION`, and publishes `dist/`: `borgy-OS-ARCH` for each system, and `SHA256SUMS`.
A leader downloads those of its own version, and checks them against `SHA256SUMS`, which finds a file that is cut short, but not one that GitHub or a mirror would change.

A borgy that isn't from a release has the version `devel`, and downloads nothing.
To have it take machines of other systems, copy the files of `make dist` into `dist/devel` in its directory.
