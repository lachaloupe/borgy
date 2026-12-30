# Another machine's cluster

borgy's commands go to this machine's own cluster, until you add another: a context.
A laptop can thus use the cluster at home without running its jobs.
On the cluster's leader:

```sh
borgy client add
```

It prints one line to run on the laptop, which only needs `curl`:

```sh
curl -fsSk --pinnedpubkey 'sha256//…' https://192.168.1.5:2017/client | sh -s TOKEN
```

It installs borgy from the leader, and has its commands go there from then on.
If the laptop has borgy already, `borgy client add` also says which `borgy context add` to run instead.

```sh
borgy context list
borgy context switch local            # this machine's own cluster
borgy --context home job list         # for one command
BORGY_CONTEXT=home borgy job list     # for one shell, if it is exported
```

`borgy job`, `borgy machine` and `borgy client` go to the context; `borgy daemon`, `borgy join` and `borgy leave` are always about this machine.

## What differs

A command runs on the leader's machine unless you say otherwise, in the home directory there, or `--dir`: the current directory is the laptop's.
borgy copies no files, but `borgy job port-forward` brings a job's port to the laptop.
If the leader restarts, or the laptop sleeps, a command that shows a job's output waits for the leader for a minute, then goes on where it was.

## Who may use a cluster

A client can do all that you can on the leader: run anything on its machines, and add or remove machines and clients.
A machine that joined to run jobs can't, unless it is a client too.

The line's token lets one machine in, within an hour, and until the leader restarts.
Without one, `borgy context add` shows the machine's key, and the command to run on the leader:

```sh
borgy client approve laptop SHA256:…
borgy client list
borgy client remove laptop
```

`borgy client remove` also cuts the commands that the client has open, but its jobs go on.
