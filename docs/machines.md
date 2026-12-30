# Several machines

borgy runs jobs on other machines once you add them.
On the machine that has borgy, which is then their leader:

```sh
borgy machine add
```

It prints one line to run on the other machine, which only needs `curl`:

```sh
curl -fsSk --pinnedpubkey 'sha256//…' https://192.168.1.5:2017/install | sh -s TOKEN
```

It installs borgy from the leader, not from the internet, as a [service](daemon.md), and has the machine join.
With `sudo sh` instead of `sh`, borgy and its jobs run as root there.

```sh
borgy machine list
borgy job run --on pi hostname
borgy job submit --need arm64 --image alpine:3 uname -m
borgy job submit --everywhere sh -c 'apt-get update && apt-get --yes upgrade'   # where borgy runs as root
```

## Where a job runs

- `--on NAME`: on that machine, once it is online and has enough left.
- `--need NAME`, once or more: on the first machine that has all of these capabilities.
  borgy finds the system, `linux` or `darwin`, the processor, `amd64` or `arm64`, `docker`, and `gpu`.
  `borgy machine capabilities pi --add tv` adds others.
- `--everywhere`, with `borgy job submit`: one job for each machine that could run it.
  A machine that is offline, or that has yet to be [upgraded](#upgrades), runs its own later.
- Otherwise, an image runs on the first machine that has Docker, its volumes and enough left, and a command on the leader's machine, in the current directory.
  An image with a directory of the machine, such as `--volume .:/src`, is on the leader's too.
  A command that may go elsewhere runs in the home directory there, or `--dir`.

`borgy volume add models /srv/models --on pi` names a directory of another machine as a [volume](jobs.md#volumes).
Several may have a volume of the same name, if they have the same files, such as from a file server: a job then runs on any of them.

`borgy machine pause pi` has a machine get no more jobs, even those that name it, until `borgy machine resume pi`.
Those that it has go on, and services stay: if the job of one ends, the next waits, unless it can move.
It is for a machine to be left alone, or repaired, or a leader that only leads: a command must then say where it runs, such as with `--on`.

borgy copies no files, and an image must exist for the machine's processor: say `--need amd64` if it is only for that one.

## When something is cut off

Jobs go on while their machine is offline, or their leader is, and their output comes once both are back.
The leader finds a machine offline about 20 seconds after it stops answering.
A job never moves to another machine, but a [service](services.md#when-its-machine-is-offline) may, and `borgy job stop` waits for its machine to be back.
`borgy machine remove --force NAME` gives up on a machine that won't be: its jobs are lost, and its services go elsewhere if they may.

## Who may join

The machine connects to the leader, on port 2017, or `--port`: nothing listens before the first `borgy machine add`.
`--address` is for when machines find the leader by another name or address than borgy guesses.
The leader listens on all of its addresses, or only on the one that `--listen` says, such as `--listen 100.64.0.5` for a VPN's: it waits for that one if it comes after borgy starts.

Each machine makes its own key, and shows it when it connects.
The line has the leader's, so `curl` and borgy talk to no other machine, whatever the network between them.
Its token approves one machine, within an hour, and until the leader restarts.
After that, the same line still installs borgy, but the machine waits for you to compare its key and approve it:

```sh
borgy machine list
borgy machine approve SHA256:…
```

Whoever reaches the port may get borgy itself, and ask to join, but nothing else, unless it is a [client](contexts.md).
A leader can run anything on its machines, as the user that borgy runs as there; they can't ask anything of it.

`borgy leave` has a machine work for itself again, and `borgy machine remove` has the leader forget it.

## Other systems than the leader's

A leader gives its own borgy to machines of the same system, and keeps the others of its release for the rest: Linux on `amd64` and `arm64`.
It downloads them from GitHub, about 20 MB, at the first `borgy machine add`, and then again after an upgrade.
The machines themselves only ever need the leader.

A leader without the internet still takes machines of its own system.
For others, or for macOS, which has no release yet, copy the files of its release, such as `borgy-linux-arm64`, into `dist/VERSION` in its directory, such as `~/.local/share/borgy/dist/v1.2.3`.
`BORGY_RELEASES` is the URL of a mirror, in the environment of `borgy daemon install` or of the command that starts borgy.

## Upgrades

Upgrade the leader, with the line that [installed it](../README.md), and it upgrades its machines, those that are offline once they are back.
Jobs go on, but a command in one, or a port that leads to one, is cut off.

- It goes one machine at a time, and waits for each to be back.
- A machine only takes a borgy that runs there and says the right version.
  If the new one can't reach the leader within two minutes, or fails three times, the machine goes back to the one before.
- If a machine goes back, or isn't back after five minutes, the leader leaves the others as they are.
  `borgy machine list` says why, and `borgy machine upgrade` tries again.

`borgy machine upgrade --automatic off` has it wait for you: `borgy machine upgrade pi` then upgrades one, and `borgy machine upgrade` all.
Until a machine is upgraded, new jobs may be refused there, with the reason.

The machines follow the leader's version, so they go back with it too.
A leader that isn't from a release upgrades none: run the line of `borgy machine add` there again, and the machine keeps its name and its jobs.
[Clients](contexts.md) aren't upgraded either: run the line of `borgy client add` there again.

## Back to an older version

An upgrade that changes the leader's database first copies it, next to it, such as `borgy.db.v1`.
For an older borgy to have it back, stop borgy, put the copy in the place of `borgy.db`, and start the older one: it doesn't know of the jobs since.
