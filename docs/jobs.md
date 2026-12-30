# Jobs

A job is a command, on the machine itself or in a container image:

```sh
borgy job run make test                        # shows its output, and ends with its exit code
borgy job run --image python:3 python3 -V      # in Docker
borgy job submit --cpu 4 --mem 8G ./train.sh   # prints its ID, and doesn't wait
borgy job list                                 # those that run or wait; --all for the others too
borgy job logs --follow ID                     # the start of an ID is enough
borgy job stop ID
```

Nothing needs to be set up: the first command starts a leader in the background, which the others talk to.

## What a job gets

- `--cpu`, 1 by default, and `--mem`: the job waits until the others leave enough.
  A smaller job may start before a larger one that waits.
  Docker holds a job with an image to them, but nothing holds a command to them.
- `--gpu`: as many GPUs, for itself: a container only sees those, and a command finds them in `CUDA_VISIBLE_DEVICES`, which CUDA programs follow.
  borgy finds NVIDIA's GPUs with their driver's `nvidia-smi`, and Docker needs [NVIDIA's toolkit](https://docs.nvidia.com/datacenter/cloud-native/container-toolkit/latest/install-guide.html) to give them to a container.
  Two jobs never share one, so a job that keeps a GPU keeps it all.
  A command without `--gpu` finds that variable empty, for CUDA to use none.
- `--volume`: [directories of the machine](#volumes).
- `--dir`: a command runs in the current directory by default, and an image in its own.
- `--env NAME=VALUE`, or `--env NAME` for the value it has here.
  Otherwise a command only gets the usual variables, such as `HOME` and `PATH`, from the leader, and an image its own.
- `--label NAME=VALUE`, once or more: what the job is for, such as the agent and the session that submit it.
  `borgy job list --label agent=claude` finds the jobs that have it.
  They mean nothing to borgy, and whoever submits a job writes what they like: for a label to be proof, what checks the requests must require it.
- `BORGY_JOB_ID`, its ID.
- Nothing on its stdin.

A command runs as you do, with all of your rights.

## Volumes

What a container writes goes away with it, but not what it writes to a directory of the machine:

```sh
borgy job run --image golang --volume .:/src --dir /src go test ./...
```

A volume is a name for such a directory, so that jobs don't need to know where it is:

```sh
borgy volume add models /srv/models      # or without a directory, for one that borgy makes
borgy job run --image alpine:3 --volume models:/models:ro ls /models
borgy job run --volume models sh -c 'ls $BORGY_VOLUME_MODELS'
```

`:ro` has it be read-only.
A command isn't in a container, and gets the volume's directory in a variable instead: `BORGY_VOLUME_` and its name in capitals, with `_` for `-` and `.`.

borgy copies nothing, and never removes a volume's files, even with `borgy volume remove`.

## In a file

`--dry-run` writes the job in JSON instead of running it, and `--file` takes it back:

```sh
borgy job run --image alpine:3 --cpu 0.5 --mem 1G --dry-run sh -c 'echo hello' >hello.json
borgy job run --file hello.json
```

The file is what the [API](#over-http) takes, and has all of the job: no other flag goes with it.
`cpu` is in thousandths of a CPU, 1000 by default, and `mem` in bytes.
borgy refuses a name that it doesn't know, or that comes twice, so that a mistake doesn't go unseen.
A path is from the root, as the file may be read from anywhere.

## Inside a job that runs

```sh
borgy job exec ID                   # a shell
borgy job exec ID ls -l             # a command, which gets this one's input, and ends with its exit code
borgy job port-forward ID 8080:80   # 127.0.0.1:8080 here leads to the job's port 80, until Ctrl-C
```

They work the same for a job on another machine, and from [another](contexts.md): the connections that borgy has already carry them, and no port opens.

With an image, the command runs in the container, and else in the job's directory; it has the job's variables, and a terminal if yours is one.
It ends with the job, or if the connection is cut, such as when borgy restarts: unlike a job, it doesn't outlive that.
In a container, a command without a terminal that is cut off may stay until the job ends.

`borgy job port-forward ID 80` takes the same port here, and `:80` any that is free.
The job must listen on all of its container's addresses, not only on `127.0.0.1` there.
Without an image, the port is any of the machine's, on its `localhost`: nothing tells whose it is.
With Docker Desktop, as on macOS, the ports of containers can't be reached yet.

## How it ends

`borgy job run` that is interrupted leaves the job running, and says how to see it or stop it.
`borgy job stop` asks the job to end with `SIGTERM`, and kills it 10 seconds later.
When a command ends, borgy kills what it left running in its process group.
What left the group, such as with `setsid`, goes on, but can't write to the job's output anymore: have it write elsewhere, or run it as a [service](services.md).
A command whose output doesn't all fit on the disk fails, even if it ends well.

A job ends as `succeeded`, `failed`, `stopped`, or `lost`, if nobody saw its end, such as when the machine restarted.
borgy never starts a job twice: a [service](services.md) gets a new job each time.

## Over HTTP

The commands talk to the leader in HTTP, on `borgy.sock` in the directory below, and so can anything else:

```sh
curl --unix-socket ~/.local/share/borgy/borgy.sock http://borgy/v1/jobs
curl --unix-socket ~/.local/share/borgy/borgy.sock http://borgy/v1/jobs -d '{"image":"alpine:3","command":["echo","hello"],"cpu":1000}'
```

[internal/api](../internal/api/api.go) lists the requests, and [internal/job](../internal/job/job.go) what a job has.
Who can write to the socket can run anything as you do: share it only through something that checks the requests, such as brig's `--socket` with [these rules](../examples/brig.yaml).

## The leader

Jobs don't need it to go on: `borgy daemon stop` stops it, such as to upgrade borgy, and the next command starts another, which finds the jobs again.
`borgy job run` and `borgy job logs --follow` go on too, and show the output once.
After the machine restarts, it takes a command to start the leader, and with it the jobs that waited, unless it is a [service](daemon.md).

All it keeps is in `~/.local/share/borgy`, or `--home` or `BORGY_HOME`, which only you can read: the jobs, with their variables, their output and the leader's log.
Nothing there is ever removed yet, but the old jobs of [services](services.md).
