# borgy

borgy runs jobs on a virtual cluster of any machines, and knows what runs where.

```sh
curl -fsSL https://raw.githubusercontent.com/lachaloupe/borgy/main/install.sh | sh
```

It installs borgy in `~/.local/bin`, on Linux, `amd64` or `arm64`: nothing else is needed, nor `sudo`.

```sh
borgy job run echo hello
borgy job submit --image alpine:3 --cpu 2 --mem 1G sh -c 'sleep 60; echo done'
borgy job list
```

It is only starting: so far it runs [jobs](docs/jobs.md) as commands or in Docker, and keeps [services](docs/services.md) running, on one machine or [several](docs/machines.md), can [start with the machine](docs/daemon.md), and can be used [from another machine](docs/contexts.md).
Until 1.0, any release may change its commands, its files and its HTTP API.
See the [design](docs/design.md) for where it goes, and [development](docs/development.md) to work on it.
