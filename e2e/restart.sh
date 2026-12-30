#!/bin/sh
# Checks that jobs outlive the leader.
. /e2e/lib.sh
export BORGY_HOME=/tmp/cluster
log=$BORGY_HOME/daemon.log
leader() { pgrep -f 'daemon run'; }
# crash returns once the leader is gone, and with it what could still connect to it.
crash() {
	pid=$(leader)
	kill -9 "$pid"
	while kill -0 "$pid" 2>/dev/null; do sleep 0.01; done
}

# job run goes on through a leader that crashes and one that stops, without losing or repeating any output.
borgy job run sh -c 'i=0; while [ $i -lt 40 ]; do echo $i; echo e$i >&2; i=$((i + 1)); sleep 0.1; done; exit 3' >/tmp/out 2>/tmp/err &
run=$!
until_ok grep -q '^5$' /tmp/out
crash
until_ok grep -q '^15$' /tmp/out
ok 'stop the leader' borgy daemon stop
wait $run
code=$?
ok "its exit code" [ "$code" -eq 3 ]
ok 'all of its output' [ "$(cat /tmp/out)" = "$(seq 0 39)" ]
ok 'all of its errors' [ "$(cat /tmp/err)" = "$(seq 0 39 | sed s/^/e/)" ]

# A job ends, and another waits, while there is no leader.
all=$(nproc)
id=$(borgy job submit --cpu "$all" sh -c 'echo ran >>/tmp/ran; sleep 1; echo end; exit 4')
next=$(borgy job submit --cpu "$all" echo next)
until_ok test -s /tmp/ran
crash
sleep 2
ok 'no leader' [ -z "$(leader)" ]
has "$id failed 4 1s" 'how a job ended meanwhile' sh -c "borgy job list --all | tr -s ' '"
has end 'its output' borgy job logs "$id"
ok 'it ran once' [ "$(wc -l </tmp/ran)" -eq 1 ]
has next 'the job that waited' borgy job logs --follow "$next"

# A job can be stopped by another leader than the one that started it.
id=$(borgy job submit sleep 60)
until_ok sh -c "borgy job list | grep running"
crash
has "$id stopped" 'stop a job of another leader' borgy job stop "$id"

# The end of a job that is killed with its shim is lost, and it doesn't start again.
id=$(borgy job submit sleep 61)
until_ok pgrep -f '^sleep 61'
crash
pkill -9 -f _shim
pkill -9 -f '^sleep 61'
until_ok sh -c "borgy job list --all | grep '$id *lost'"
ok 'it is lost, and not started again' [ -z "$(pgrep -f '^sleep 61')" ]

# An interrupted job run leaves its job.
borgy job run sleep 62 2>/tmp/err &
until_ok pgrep -f '^sleep 62'
kill -TERM "$(pgrep -f 'borgy job run sleep 62')"
wait $!
ok 'interrupt job run' [ $? -eq 130 ]
has 'goes on' 'it says that the job goes on' cat /tmp/err
ok 'the job goes on' pgrep -f '^sleep 62'

# A command that comes while a leader ends, and has its lock but no socket, waits for it to start another.
pid=$(leader)
kill -STOP "$pid"
mv $BORGY_HOME/borgy.sock $BORGY_HOME/hidden
borgy job list >/tmp/out 2>&1 &
list=$!
until_ok grep -q 'already runs' "$log"
kill -9 "$pid"
wait $list
ok 'a command while a leader ends' [ $? -eq 0 ]

# A leader that can't start says why.
mkdir -p /tmp/broken/borgy.db
refused 'which ends with' 'a leader that cannot start' borgy --home /tmp/broken job list

# Several commands at once start one leader.
borgy daemon stop
for _ in 1 2 3 4 5; do borgy job submit true >/dev/null & done
wait
ok 'one leader' [ "$(leader | wc -l)" -eq 1 ]
refused 'already runs' 'a second leader' borgy daemon run
borgy daemon stop
refused "doesn't run here" 'stop no leader' borgy daemon stop
finish
