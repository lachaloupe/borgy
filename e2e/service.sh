#!/bin/sh
# Checks borgy as a service, on a machine that systemd runs, before it restarts and after: see ci/service.sh.
. /e2e/lib.sh
until_ok sh -c 'systemctl is-system-running | grep -E "running|degraded"'
# shellcheck disable=SC2016 # it is $c as it is
home='/home/tester/a "b" $c 100%'

if [ "$1" = before ]; then
	useradd --create-home --shell /bin/sh --uid "$(stat -c %u /cov)" tester
	# as_user COMMAND... runs a command as an ordinary user who logs in.
	cat >/usr/local/bin/as_user <<-END
		#!/bin/sh
		exec su - tester -c "export GOCOVERDIR=/cov BORGY_HOME='$(echo "$home" | sed 's/[$"]/\\&/g')'; \$*"
	END
	chmod +x /usr/local/bin/as_user

	# As root: the machine's service.
	refused "isn't installed" 'uninstall no service' borgy daemon uninstall
	refused "doesn't run" 'the status of no daemon' borgy daemon status
	id=$(borgy job submit sleep 1000)
	has 'the machine starts it' 'install, though a command started borgy' borgy daemon install
	log=/root/.local/share/borgy/daemon.log
	has 'with the machine, or when a command needs it runs: process' 'status' borgy daemon status
	has "$id running" 'the job goes on' sh -c "borgy job list | tr -s ' '"
	has "$(systemctl show --property MainPID --value borgy)" 'it is the service' borgy daemon status
	has root 'jobs run as root' borgy job run id -un
	has "$PATH" 'their PATH' borgy job run sh -c 'echo $PATH'
	id=$(borgy job submit sh -c 'sleep 3; echo survived')
	has 'the machine starts it' 'install again' borgy daemon install
	kill -9 "$(systemctl show --property MainPID --value borgy)"
	has survived 'a job of the service goes on when borgy is upgraded, or crashes' borgy job logs --follow "$id"
	ok 'stop' borgy daemon stop
	refused inactive 'it stays stopped' systemctl is-active borgy
	has "$id succeeded" 'a command starts it again' sh -c "borgy job list --all | tr -s ' '"
	ok 'as the service' systemctl is-active borgy
	has listening 'its log' borgy daemon logs
	refused 'another directory' 'install for another directory' borgy --home /tmp/other daemon install

	# As a user: their own service.
	has 'loginctl enable-linger tester' 'install as a user' as_user borgy daemon install
	loginctl enable-linger tester
	has 'with the machine, or when a command needs it runs: process' 'their status' as_user borgy daemon status
	has tester 'jobs run as them' as_user borgy job run id -un
	as_user borgy job submit --cpu "$(nproc)" sleep 1000 >/dev/null
	as_user borgy job submit echo waited >/dev/null
	finish
fi

# Nobody has run a command, nor logged in, since the machine started.
log="$home/daemon.log"
until_ok test -S /root/.local/share/borgy/borgy.sock
ok 'it starts with the machine' systemctl is-active borgy
until_ok pgrep -u tester -f 'daemon run'
until_ok grep -rq waited "$home/jobs"
ok "the user's starts too, and runs the job that waited" true
has lost 'the job that ran is lost' as_user borgy job list --all
id=$(borgy job submit sleep 1001)
ok 'uninstall' borgy daemon uninstall
refused "doesn't run" 'it runs no more' borgy daemon status
ok 'its job goes on' pgrep -f '^sleep 1001'
has "$id running" 'and is found again' sh -c "borgy job list | tr -s ' '"
ok "uninstall the user's" as_user borgy daemon uninstall
refused 'when a command needs it' "it runs no more" as_user borgy daemon status
finish
