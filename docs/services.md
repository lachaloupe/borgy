# Services

A service is a job that borgy keeps running, under a name:

```sh
borgy service run web --image nginx:alpine --publish 8080:80
borgy service list
borgy service logs --follow web
```

It takes what a [job](jobs.md) does: an image or a command, `--cpu`, `--mem`, `--gpu`, `--volume`, `--env`, `--on`, `--need`.
The same command with other values changes the service: borgy replaces its job only if it would be another.

When its job ends, for whatever reason, another starts after a second, then two, and so on up to a minute if they keep ending.
It has the same CPU, memory and GPUs meanwhile: no job that waits takes them, and services go before the jobs that wait.
borgy keeps the last five that ended, with their output: `borgy job list --all` shows them.

As a service may write for ever, borgy keeps the last 32 MB or more of its stdout, and of its stderr; a job's output is never cut.
That needs a disk that can free the beginning of a file, as ext4, XFS, Btrfs, ZFS and APFS do: on others, all of it stays.

```sh
borgy service stop web        # until borgy service start web
borgy service restart web     # with another job, such as after a new version of its image was pulled
borgy service remove web      # its volumes stay
borgy service exec web        # a shell in it
borgy service port-forward web 8080:80
```

borgy only downloads an image that the machine lacks: `borgy job run --on NAME docker pull IMAGE` gets a new version of the same.

A service starts again with the leader, so have borgy [start with the machine](daemon.md).

`--dry-run` and `--file` work as for [jobs](jobs.md#in-a-file), such as to keep a service in Git:

```sh
borgy service run web --image nginx:alpine --publish 8080:80 --dry-run >web.json
borgy service run --file web.json
```

## Where others find it

`--publish 8080:80` has the port 8080 of the leader's machine lead to the service's port 80, on whichever machine it runs: the address stays the same if it moves.
`--publish 80` takes the same port on both sides.

Whoever reaches the leader's machine reaches the service, with no other check than its own: `--publish 127.0.0.1:8080:80` is for this machine only.
A command on the leader's machine needs two ports, such as `--publish 8080:8081`: borgy listens on the first.
The connections go through the leader, so they end when it restarts, though the service goes on.
The service must listen on all of its container's addresses, and it sees them all come from its own machine.
Only TCP works.

Without `--publish`, only `borgy service port-forward` leads to it.

## When its machine is offline

A service stays on the machine that it first ran on, where its files may be.
If the machine is offline, it goes on there if it can, and otherwise waits for the machine to be back.

`borgy service run` again, with `--on` and another machine, sends it there at once.
`--move` lets it go to another machine that has what it needs, after two minutes.
A machine that is cut off can't be told to stop it, so that it may run twice until the machine is back: a service that writes to a volume that machines share may damage it then.

`borgy machine remove --force` gives up on a machine, and lets its services go elsewhere, unless they name it with `--on`.

## Example: LocalAI

[LocalAI](https://localai.io) with a GPU, on the first machine that has one free, or that `--on` names:

```sh
borgy volume add localai-models /srv/localai/models --on gpubox      # those of a LocalAI that is there already
for name in backends configuration data; do borgy volume add localai-$name --on gpubox; done
borgy service run localai \
	--image localai/localai:latest-gpu-nvidia-cuda-12 --gpu 1 --mem 16G --cpu 4 \
	--volume localai-models:/models --volume localai-backends:/backends \
	--volume localai-configuration:/configuration --volume localai-data:/data \
	--publish 8080
curl http://LEADER:8080/v1/models
```

It goes to `gpubox`, which has the volumes; without a directory, borgy makes one.
Stop the LocalAI that runs there already, if any, before this one: two of them can't share the GPU's memory.
Without a GPU, the image is `localai/localai:latest`, and there is no `--gpu`.

## Not yet

- Nothing checks that a service answers, only that its job runs.
