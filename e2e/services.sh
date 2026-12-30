#!/bin/sh
# Checks services, as commands on one machine.
. /e2e/lib.sh
log=$HOME/.local/share/borgy/daemon.log
cd /tmp || exit 1
# job is the ID of the service's job.
job() { borgy service list | grep '^web ' | tr -s ' ' | cut -d' ' -f4; }
# shellcheck disable=SC2329 # until_ok calls it
running() { borgy service list | grep '^web .* running$'; }
# shellcheck disable=SC2329 # until_ok calls it
reach() { nc -w 5 127.0.0.1 8080 </dev/null | grep "$1"; }

has 'web ' 'a service' borgy service run web -e word=one --publish 8080:8081 -- sh -c 'echo "began $word"; exec nc -lk -p 8081 -e echo "$word" 2>/dev/null'
until_ok running
until_ok reach one
first=$(job)
has 'SERVICE' 'its job' borgy job list
has 'began one' 'its output' borgy service logs web
has one 'a command in it' borgy service exec web -- sh -c 'echo $word'
borgy service port-forward web 18081:8081 >/tmp/forward 2>&1 &
until_ok grep 'leads to port 8081' /tmp/forward
has one 'a port of it' sh -c 'nc -w 5 127.0.0.1 18081 </dev/null'

# It goes on while there is no leader, and starts again whatever ends it.
kill -9 "$(pgrep -f 'daemon run')"
ok 'its job goes on without a leader' [ "$(job)" = "$first" ]
until_ok reach one
pkill -f '^nc -lk -p 8081'
until_ok sh -c "borgy job list --all | grep '^$first *failed'"
until_ok running
until_ok reach one
second=$(job)
ok 'another job' [ "$second" != "$first" ]
has web 'the same again' borgy service run web -e word=one --publish 8080:8081 -- sh -c 'echo "began $word"; exec nc -lk -p 8081 -e echo "$word" 2>/dev/null'
ok 'changes nothing' [ "$(job)" = "$second" ]

# Its output goes from one job to the next.
borgy service logs --follow web >/tmp/logs 2>&1 &
logs=$!
until_ok grep 'began one' /tmp/logs
has web 'a change' borgy service run web -e word=two --publish 8080:8081 -- sh -c 'echo "began $word"; exec nc -lk -p 8081 -e echo "$word" 2>/dev/null'
until_ok reach two
until_ok grep 'began two' /tmp/logs
has '^began one began two $' 'the output of both' sh -c 'echo "^$(cat /tmp/logs) $"'
has 'web stopped' 'stop it' borgy service stop web
wait $logs
ok 'its output ends' [ $? -eq 0 ]
refused '' 'nothing listens' nc -w 5 127.0.0.1 8080
borgy daemon stop
has 'stopped' 'it stays so' borgy service list
refused 'web is stopped' 'restart it' borgy service restart web
has 'web ' 'start it' borgy service start web
until_ok reach two
third=$(job)
has 'web ' 'restart it' borgy service restart web
ok 'another job took its place' [ "$(job)" != "$third" ]
refused 'in use' 'a port that is taken' borgy service run other --publish 8080:9 true
refused 'no service other' 'it was not made' borgy service logs other
refused 'services of its own' 'join a cluster' sh -c 'borgy service stop web && borgy service run idle -- sleep 1000 && borgy service stop idle && borgy join localhost --key SHA256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa'

# Only the end of its output stays, and all that is new comes.
# shellcheck disable=SC2016 # the service's shell expands it
writes='i=0; while [ $i -lt 6 ]; do yes "line $i 0123456789 0123456789 0123456789 0123456789" | head -c 15000000; echo; i=$((i + 1)); sleep 1; done; echo the end; exec sleep 1000'
has 'talk ' 'one that writes a lot' borgy service run talk -- sh -c "$writes"
until_ok sh -c "borgy service logs talk 2>/dev/null | tail -1 | grep 'the end'"
sleep 5
borgy service logs talk >/tmp/out 2>/tmp/err
has 'of older output is gone' 'it says so' cat /tmp/err
ok 'from the beginning of a line' sh -c 'head -1 /tmp/out | grep "^line . 0123456789 0123456789 0123456789 0123456789$"'
ok 'enough of it' [ "$(wc -c </tmp/out)" -ge 33000000 ]
dir=$HOME/.local/share/borgy/jobs/$(borgy service list | grep '^talk ' | tr -s ' ' | cut -d' ' -f4)
ok 'it takes no more room' [ "$(du -k "$dir/stdout" | cut -f1)" -lt 45000 ]
borgy service remove talk

borgy service run web --publish 8080:8081 --dry-run -- sh -c 'exec nc -lk -p 8081 -e echo file 2>/dev/null' >web.json
has 'web ' 'one in a file' borgy service run --file web.json
until_ok reach file
refused 'needs a name' 'one without a name' borgy service run --image alpine:3

has 'web ' 'one that takes time to end' borgy service run web -- sh -c 'trap "sleep 3; echo last words; exit" TERM; echo ready; while :; do sleep 0.1; done'
borgy service logs --follow web >/tmp/logs 2>&1 &
logs=$!
until_ok grep ready /tmp/logs
ok 'remove it' borgy service remove web
wait $logs
ok 'who follows it ends well' [ $? -eq 0 ]
has 'last words' 'with all of its output' cat /tmp/logs
has 'web ' 'another' borgy service run web -- sleep 1000

has 'crash ' 'one that keeps ending' borgy service run crash -- sh -c 'exit 7'
until_ok sh -c "borgy service list | grep 'restarting (it failed, exit 7)'"
for name in web idle crash; do ok "remove $name" borgy service remove $name; done
ok 'none is left' [ "$(borgy service list | wc -l)" -eq 1 ]
ok 'nor any job' [ "$(borgy job list | wc -l)" -eq 1 ]
borgy daemon stop
finish
