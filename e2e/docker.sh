#!/bin/sh
# Checks jobs that run images, in the host's Docker.
. /e2e/lib.sh
export BORGY_HOME=/tmp/cluster
log=$BORGY_HOME/daemon.log
image=alpine:3
crash() { kill -9 "$(pgrep -f 'daemon run')"; }
trap 'borgy job list 2>/dev/null | sed 1d | cut -d" " -f1 | xargs -r borgy job stop >/dev/null' EXIT

has 'ID=alpine' 'an image' borgy job run --image $image grep ^ID= /etc/os-release
borgy job run -i $image sh -c 'echo out; echo err >&2; exit 7' >/tmp/out 2>/tmp/err
ok 'the exit code' [ $? -eq 7 ]
ok 'stdout' [ "$(cat /tmp/out)" = out ]
ok 'stderr' [ "$(cat /tmp/err)" = err ]
has 'a=1 "2"' 'variables' borgy job run -i $image -e 'a=1 "2"' sh -c 'echo "a=$a"'
has /usr 'the directory' borgy job run -i $image -w /usr pwd
has '50000 100000' 'no more CPU than it needs' borgy job run -i $image --cpu 0.5 cat /sys/fs/cgroup/cpu.max
has 67108864 'no more memory than it needs' borgy job run -i $image --mem 64M cat /sys/fs/cgroup/memory.max
refused nonsense 'a command that is not there' borgy job run -i $image nonsense
refused 'localhost:1/' 'an image that is not there' borgy job run -i localhost:1/nonsense true

borgy job run -i $image sh -c 'i=0; while [ $i -lt 40 ]; do echo $i; i=$((i + 1)); sleep 0.1; done; exit 3' >/tmp/out 2>/tmp/err &
run=$!
until_ok grep -q '^5$' /tmp/out
crash
wait $run
ok 'its exit code, through a leader that crashes' [ $? -eq 3 ]
ok 'all of its output, once' [ "$(cat /tmp/out)" = "$(seq 0 39)" ]

id=$(borgy job submit -i $image sh -c 'echo begin; sleep 60')
until_ok sh -c "borgy job logs $id | grep begin"
crash
has "$id stopped" 'stop' borgy job stop "$id"
until_ok sh -c "! docker container inspect borgy-$id"

id=$(borgy job submit -i $image sleep 60)
until_ok sh -c "borgy job list | grep running"
docker container rm --force "borgy-$id" >/dev/null
until_ok sh -c "borgy job list --all | grep '$id *\(lost\|failed\)'"

# The leader ends as soon as a job does: it leaves no container of this cluster's.
id=$(borgy job submit -i $image sleep 60)
until_ok sh -c "borgy job list | grep '$id *running'"
cluster=$(docker container inspect --format '{{index .Config.Labels "borgy.cluster"}}' "borgy-$id")
borgy job stop "$id" >/dev/null
ok 'stop the leader' borgy daemon stop
ok 'no container is left' [ -z "$(docker container ls --all --quiet --filter label=borgy.cluster="$cluster")" ]
finish
