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
