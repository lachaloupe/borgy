#!/bin/sh
# Checks jobs that run images, in the host's Docker.
. /e2e/lib.sh
# A directory of the host's, by the same path here, for its Docker to find what is there.
export BORGY_HOME="$SHARED/cluster"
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

has 'data is' 'a volume' borgy volume add data
ok 'write to it, as any user' borgy job run -i $image -v data:/data sh -c 'echo kept >/data/a'
has kept 'read from it' borgy job run -i $image -v data:/x:ro cat /x/a
borgy volume add theirs >/dev/null
ok 'a container makes it its own' borgy job run -i $image -v theirs:/x chown 12345 /x
has 12345 'and another finds it so' borgy job run -i $image -v theirs:/x stat -c %u /x
refused 'Read-only' 'write to it read-only' borgy job run -i $image -v data:/x:ro touch /x/b
mkdir -p "$SHARED/a,b"
echo here >"$SHARED/a,b/file"
has here 'a directory' sh -c "cd '$SHARED' && borgy job run -i $image -v ./a,b:/x cat /x/file"
refused 'does not exist' 'a directory that is not there' borgy job run -i $image -v "$SHARED/none:/x" true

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

id=$(borgy job submit -i $image -e x=1 -w /usr nc -lk -p 80 -e cat)
until_ok sh -c "borgy job list | grep '$id *running'"
has '1 /usr ID=alpine' 'exec, in the container' borgy job exec "$id" sh -c 'echo $x $(pwd) $(grep ^ID= /etc/os-release)'
borgy job exec "$id" sh -c 'cat; echo err >&2; exit 7' >/tmp/out 2>/tmp/err </etc/passwd
ok 'its exit code' [ $? -eq 7 ]
ok 'its input and output' [ "$(cat /tmp/out /tmp/err)" = "$(cat /etc/passwd; echo err)" ]
has 'uid=' 'a shell' sh -c "echo id | borgy job exec $id"
has '33 44 vt100' 'a terminal' docker exec --tty --env BORGY_HOME --env TERM=vt100 "$(hostname)" sh -c "stty rows 33 cols 44; borgy job exec $id sh -c 'stty size; echo \$TERM'"
borgy job port-forward "$id" 18080:80 >/tmp/forward 2>&1 &
until_ok grep 'leads to port 80' /tmp/forward
has hello 'a port' sh -c 'echo hello | nc -w 5 127.0.0.1 18080'
borgy job stop "$id" >/dev/null
until_ok sh -c "! docker container inspect borgy-$id"

# The leader ends as soon as a job does: it leaves no container of this cluster's.
id=$(borgy job submit -i $image sleep 60)
until_ok sh -c "borgy job list | grep '$id *running'"
cluster=$(docker container inspect --format '{{index .Config.Labels "borgy.cluster"}}' "borgy-$id")
borgy job stop "$id" >/dev/null
ok 'stop the leader' borgy daemon stop
ok 'no container is left' [ -z "$(docker container ls --all --quiet --filter label=borgy.cluster="$cluster")" ]
finish
