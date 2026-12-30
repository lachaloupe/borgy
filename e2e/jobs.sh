#!/bin/sh
# Checks jobs that run commands, on a machine with nothing installed or configured.
. /e2e/lib.sh
log=$HOME/.local/share/borgy/daemon.log
cd /tmp || exit 1

has hello 'the first job' borgy job run echo hello
ok 'its output, and nothing else' [ "$(borgy job run echo hello 2>&1)" = hello ]
borgy job run sh -c 'echo out; echo err >&2; exit 7' >/tmp/out 2>/tmp/err
ok 'the exit code' [ $? -eq 7 ]
ok 'stdout' [ "$(cat /tmp/out)" = out ]
ok 'stderr' [ "$(cat /tmp/err)" = err ]
has /tmp 'the directory' borgy job run pwd
has /usr 'another directory' borgy job run -w /usr pwd
refused 'not found' 'a command that is not there' borgy job run nonsense
has 'a=1 b= 2' 'variables' env b=' 2' borgy job run -e a=1 -e b sh -c 'echo "a=$a b=$b"'
has 'secret=.' 'only some of the variables from here' env secret=x borgy job run sh -c 'echo "secret=$secret."'
ok 'as many bytes as it writes' [ "$(borgy job run head -c 5000000 /dev/zero | wc -c)" -eq 5000000 ]
refused 'needs a command' 'no command' borgy job run
refused 'could ever run it' 'too many CPUs' borgy job run --cpu 100000 true
refused 'could ever run it' 'too much memory' borgy job run --mem 1000T true
refused "isn't a size" 'a size that is not one' borgy job run --mem lots true
refused 'docker is unavailable' 'an image without Docker' borgy job run --image alpine true

# A command may open its output again, and leave a process behind.
has 'one two three' 'all that goes to /dev/stdout' sh -c 'echo $(borgy job run -- sh -c "echo one; echo two >/dev/stdout; echo three >/dev/stdout")'
has 'done' 'it does not wait for what left it' timeout 20 borgy job run -- sh -c 'setsid sleep 60 & echo done'

id=$(borgy job submit sh -c 'echo begin; sleep 60')
until_ok sh -c "borgy job logs $id | grep begin"
has "$id running" 'a job that runs' sh -c "borgy job list | tr -s ' '"
has "$id stopped" 'stop' borgy job stop "$id"
ok 'none runs' [ "$(borgy job list | wc -l)" -eq 1 ]
has "$id stopped 143" 'the jobs that ended' sh -c "borgy job list --all | tr -s ' '"
has "$id stopped" 'stop it again' borgy job stop "$id"
has begin 'the logs of a job that ended, by the start of its ID' borgy job logs "$(echo "$id" | cut -c1-6)"
refused 'no such job' 'the logs of no job' borgy job logs nonsense

id=$(borgy job submit -l agent=it -l session=7 true)
borgy job submit -l agent=other true >/dev/null
has "agent=it,session=7 - true" 'labels' sh -c "borgy job list --all -l agent=it | tr -s ' '"
ok 'only the jobs that have them' [ "$(borgy job list --all -l agent=it -l session | sed 1d | cut -d' ' -f1)" = "$id" ]
refused 'NAME=VALUE' 'a label that is not one' borgy job run -l agent true

# Jobs that take all of the CPUs run one at a time, and one that waits can be stopped.
all=$(nproc)
first=$(borgy job submit --cpu "$all" sleep 60)
second=$(borgy job submit --cpu "$all" echo second)
third=$(borgy job submit --cpu "$all" echo third)
has "$second queued" 'a job waits' sh -c "borgy job list | tr -s ' '"
has "$second stopped" 'stop a job that waits' borgy job stop "$second"
ok 'it never ran' [ -z "$(borgy job logs "$second")" ]
borgy job stop "$first" >/dev/null
has third 'the next job runs' borgy job logs --follow "$third"

# What a job leaves running ends with it, as well as what ignores a stop.
borgy job run sh -c 'sleep 1234 & exit 0'
refused '' 'a process left behind' pgrep -f '^sleep 1234'
id=$(borgy job submit sh -c 'trap "" TERM; echo ready; while :; do sleep 1; done')
until_ok sh -c "borgy job logs $id | grep ready"
has "$id stopped" 'stop a job that ignores it' borgy job stop "$id"
has "$id stopped 137" 'it is killed' sh -c "borgy job list --all | tr -s ' '"

ok 'only for its user' [ "$(stat -c %a "$HOME/.local/share/borgy")" = 700 ]
ok 'the same umask' [ "$(umask 022; borgy job run sh -c umask)" = 0022 ]
ok 'stop the leader' borgy daemon stop
finish
