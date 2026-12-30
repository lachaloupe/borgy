# Design

borgy is a thin layer that runs jobs on a virtual cluster: a laptop, a home lab, cloud instances, or a cluster that someone else manages.
This is what it aims for, not what it does yet.

## Rules

1. **Complexity is incremental.** What a startup needs never adds a step, a setting or a concept to a home lab.
2. **A developer can start alone**, without an admin, with only the access they already have.
3. **Jobs outlive borgy.** They keep running, and keep their output, while borgy restarts, upgrades or sleeps with a laptop.
4. **borgy adapts.** It uses what a place has, and the way to reach it that is natural there, rather than ask for its own.

## Two independent choices

- **Who can use it**: just me, then my approved machines, then people on my Tailscale network, then rules on who may do what.
- **Where jobs run**: this machine, then machines I add, then a backend I can already use, such as Slurm, Kubernetes, AWS or Nomad.

Any combination works, and everything past the first of each is optional.

## Concepts

- **Job**: an image or a command to run, with the CPU, memory, GPUs, capabilities and volumes it needs, and a restart policy.
  It comes from flags or a JSON file, and `--dry-run` turns the flags into the file.
- **Label**: what someone says a job is for, such as the agent and the session that submit it; it means nothing to borgy.
- **Service**: a stable name in front of a job that borgy keeps running.
- **Worker**: a machine that runs jobs.
- **Backend**: a plugin that runs jobs on a system that has its own scheduler, or gets workers from it.
- **Capability**: what a worker or a backend can do or has, such as `gpu`, `arm64`, `docker` or `tv`.
- **Volume**: a named directory that exists on some machines; borgy doesn't copy data.
- **Leader**: keeps a cluster's state and decides where its jobs run.
- **Context**: a cluster that the CLI knows, and how to reach it.
  A developer has their own cluster and uses the one that admins run, with its restrictions, by switching between them.
- **Account**: what jobs, services and volumes belong to, such as a person, a project or a team, and may be under another.
  It organizes: `borgy job list` shows the current account's jobs.
  Each user has a default one, so nobody needs to know of accounts before they make a second.

A cluster's state is easy to move to another machine, but nothing relies on it.

## Placement

A job goes to the first place that has its capabilities, its volumes and enough free resources, or waits.
borgy refuses a job that no place could ever run, and says what is missing.

A job may also name its machine, and then waits for that one, or ask for every machine, such as to upgrade them all: it is then a job for each, and a machine that is offline runs its own once it is back.

When a worker goes offline, its services wait for it, unless they say that they can move.
A worker that is cut off can't be told to stop, so a service that can move may run twice for a while.

borgy finds most capabilities by itself, and people add others, such as `tv`.
How a place runs jobs is a capability too: an image needs one of Docker, Podman or Slurm's Pyxis, and a command may need a Python environment or a Slurm module.

## Who knows what runs

What runs a job is the authority on it: Docker on a worker, or Slurm's controller.
Each job carries its borgy ID there, so that a leader that comes back asks what happened meanwhile, and neither loses a job nor starts it twice.

## Links

Who connects to whom depends on the place:

- A worker at home connects to its leader, as nothing can connect to it.
- A leader on a laptop connects to Slurm's login node over SSH, as its user does, and asks the controller.
- A leader calls the API of Kubernetes or AWS.

borgy's own messages are HTTP with JSON, the same for the CLI, workers and plugins.
They go over anything that carries bytes both ways: a Unix socket, TLS, SSH, or a process's stdin and stdout.
The paths start with the version, such as `/v1/jobs`.
Go's standard library is enough for it: no gRPC, nor code generated from schemas.

A command in a job, or one of its ports, is a request that becomes a connection, and what runs in the job is in the request itself, for a proxy to check.

It is also what other tools understand: a proxy such as [brig](https://github.com/lachaloupe/brig) can let an agent submit some jobs and not others, without borgy knowing of it.
For that, a request says all of what it does in one way only: borgy refuses fields that it doesn't know, or that come twice.

## Trust

Each machine makes its own key, and its private key never leaves it.
The leader lets an unknown key only ask to join, until someone compares its fingerprint and approves it, or it shows the token of an invitation, which works once.
Machines get borgy itself from their leader too, which keeps a copy of its release for each system: only the leader needs the internet, or someone who copies the files.
A machine that submits jobs is let in apart from those that run them, in the same way.
The command to join has the leader's fingerprint, so that a worker takes jobs from that leader only.
A name that a machine gives itself is never proof of anything.

Without rules, who can submit a job controls the machines it may run on, and accounts protect nothing.
With Tailscale, the leader learns who a user is from it.

A worker's jobs run as the user that borgy runs as there, which whoever installs it chooses: only a machine whose borgy runs as root lets its jobs change it.

## Rules on who may do what

borgy has no policy language of its own.
A cluster that needs such rules keeps its state in PostgreSQL, whose row-level security decides; the others keep it in SQLite, and have none.
Every action is thus a read or a write of rows that the database may refuse: to stop a job is to update it, and to open a shell in it is to add a session.
Going from one database to the other is one command.

## Backends

A backend is a separate process that borgy runs, and talks to on its stdin and stdout.
It uses the user's own credentials, and the quotas and rules of its system still apply.
On a system that others share, each user's jobs run with that user's login, never with someone else's.

Slurm's controller may forget a job minutes after it ends, so the job itself also writes its exit code next to its output.

## Later

Rules on who may do what, limits and fair sharing by account, and versions of data.
Each needs a default that nobody has to know about.
