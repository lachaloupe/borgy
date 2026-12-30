# Development

Only Docker and make are needed: Go and the checks run in containers.

```sh
make build         # borgy, in bin/
make -j4 lint      # commit messages, shell scripts, generated files, Go code, known vulnerabilities
make test          # unit tests, with the race detector
make -j4 e2e       # end-to-end checks: e2e/*.sh
make cover         # the coverage of the two together, against the floors in ci/coverage.sh
make generate      # after changing a command's arguments
```

The CLI is built with [lachaloupe/cli](https://github.com/lachaloupe/cli): each command's flags come from its handler's argument struct, and `cligen` writes `cmd/borgy/main.cli.go` from it.

`make e2e` needs the host's Docker socket for `e2e/docker.sh`, which runs jobs in the host's Docker.
`e2e/service.sh` runs in a container with a systemd of its own, which `ci/service.sh` restarts halfway.

## Layout

- `cmd/borgy`: the CLI, which starts a leader if there is none.
- `internal/job`: what a job is.
- `internal/api`: how the CLI and the leader talk.
- `internal/leader`: decides when jobs run, and follows them.
- `internal/runner`: runs jobs, in a way that they outlive the leader.
- `internal/service`: has systemd or launchd run borgy.
- `internal/store`: keeps the state in SQLite.
- `e2e/`: end-to-end checks, run by `make e2e`.
