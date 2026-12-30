#!/bin/sh
# Checks a cluster of several machines, each a container: it runs on this machine, from the repository.
#
#   leader  has borgy, and nothing else does
#   first   runs systemd, and curl, with a cluster of its own
#   server  runs systemd, and curl
#   pi      has curl, and passes for a machine of another processor
#   mirror  has a release of borgy, as GitHub would
. e2e/lib.sh
image=borgy-e2e-systemd
net=borgy-e2e-$$
docker build --quiet --tag $image e2e/systemd >/dev/null || exit 1
docker network create "$net" >/dev/null || exit 1
trap 'docker rm --force "$net-leader" "$net-first" "$net-server" "$net-pi" "$net-mirror" >/dev/null 2>&1; docker network rm "$net" >/dev/null
	docker run --rm -v "$PWD/cov/e2e:/cov" $image find /cov -name "cov*" -exec chown --reference=/cov {} +' EXIT

# machine NAME ARG... starts one.
machine() {
	name=$1
	shift
	docker run --detach --init=false --name "$net-$name" --hostname "$name" --network "$net" --network-alias "$name" \
		--security-opt writable-cgroups=true --cgroupns private --tmpfs /run --tmpfs /run/lock --tmpfs /tmp \
		-v "$PWD/cov/e2e:/cov" -e GOCOVERDIR=/cov "$@" >/dev/null || exit 1
}
# The other processor's borgy is this one's, for pi to run it.
case $(docker run --rm $image uname -m) in
x86_64) other=arm64 otherwise=aarch64 ;;
*) other=amd64 otherwise=x86_64 ;;
esac
machine mirror --init=true -v "$PWD/bin/cover/release/borgy:/borgy:ro" -v "$PWD/bin/cover/next/borgy:/next:ro" $image sh -ec '
	mkdir -p /www/v1.2.4
	cd /www/v1.2.4
	for p in linux-amd64 linux-arm64; do cp /next borgy-$p; done
	sha256sum borgy-* >SHA256SUMS
	mkdir -p /www/v1.2.3
	cd /www/v1.2.3
	for p in linux-amd64 linux-arm64; do cp /borgy borgy-$p; done
	sha256sum borgy-* >SHA256SUMS
	mkdir /www/bad
	cp SHA256SUMS /www/bad
	for p in linux-amd64 linux-arm64; do echo cut short >/www/bad/borgy-$p; done
	exec busybox httpd -f -p 80 -h /www'
machine leader --init=true -v "$PWD/bin/cover/release/borgy:/usr/local/bin/borgy:ro" -v "$PWD/bin/cover/next/borgy:/next/borgy:ro" -e BORGY_RELEASES=http://mirror $image sleep infinity
machine server $image
machine first -v "$PWD/install.sh:/install.sh:ro" $image
machine pi --init=true $image sleep infinity

leader="docker exec $net-leader"
first="docker exec $net-first"
server="docker exec $net-server"
pi="docker exec $net-pi"
# listed GREP... looks for a line in borgy machine list.
# shellcheck disable=SC2329 # ok and until_ok call it
listed() { $leader borgy machine list | tr -s ' ' | grep "$@"; }
# shellcheck disable=SC2086 # the commands are several words
main() {
	until_ok sh -c "$server systemctl is-system-running | grep -E 'running|degraded'"

	# The first machine gets borgy from its release, and the same line again upgrades it.
	until_ok sh -c "$first systemctl is-system-running | grep -E 'running|degraded'"
	until_ok $first curl -sSf http://mirror/v1.2.4/SHA256SUMS
	refused "isn't as SHA256SUMS says" 'install a download cut short' $first env BORGY_DOWNLOAD=http://mirror/bad sh /install.sh
	refused "can't download" 'a release that is not there' $first env BORGY_DOWNLOAD=http://mirror/none sh /install.sh
	refused '' 'nothing is installed then' $first which borgy
	has '/usr/local/bin/borgy v1.2.3 borgy install: for this machine to start borgy' 'install a release' $first env BORGY_DOWNLOAD=http://mirror/v1.2.3 sh /install.sh
	$first env DOCKER_HOST=unix:///mine borgy daemon install >/dev/null
	pid=$($first systemctl show --property MainPID borgy)
	id=$($first borgy job submit sleep 1000)
	has 'v1.2.4 borgy runs again' 'upgrade it' $first env BORGY_DOWNLOAD=http://mirror/v1.2.4 sh /install.sh
	has 'v1.2.4' 'it runs that one' $first borgy machine list
	ok 'in the same process' [ "$($first systemctl show --property MainPID borgy)" = "$pid" ]
	refused 'the borgy that runs is /usr/local/bin/borgy, and not /opt/borgy' 'install it elsewhere' $first env BORGY_DIR=/opt BORGY_DOWNLOAD=http://mirror/v1.2.4 sh /install.sh
	ok 'as a service that is as it was' $first grep -q DOCKER_HOST=unix:///mine /etc/systemd/system/borgy.service
	has "$id running" 'its job goes on' sh -c "$first borgy job list | tr -s ' '"
	ok 'nothing else is left' [ "$($first ls -A /usr/local/bin)" = borgy ]

	# One machine has no port open, until it invites another.
	has hello 'a job on the leader' $leader borgy job run echo hello
	refused 'Could not connect' 'no port is open' $server curl -sSk https://leader:2017/install
	refused 'there is no machine' 'a job for a machine that is not there' $leader borgy job run --on server hostname

	# One line installs borgy from the leader, as a service, and has the machine join.
	invite=$($leader borgy machine add --address leader 2>/dev/null)
	wrong=$(echo "$invite" | sed "s|sha256//....|sha256//AAAA|")
	refused 'does not match' 'another key than the leader has' $server sh -c "set -o pipefail; $wrong"
	refused '' 'nothing is installed then' $server which borgy
	has 'works for leader:2017, as server' 'the one line' $server sh -c "$invite"
	has active 'it is a service' $server systemctl is-active borgy
	until_ok listed '^server online'
	has 'as: server' 'its status' $server borgy daemon status
	refused 'this machine works for leader:2017' 'its own commands' $server borgy job list
	ok 'the same borgy' [ "$($leader sha256sum </dev/null /usr/local/bin/borgy)" = "$($server sha256sum </dev/null /usr/local/bin/borgy)" ]

	# The leader got borgy for others from its release meanwhile, and doesn't need the release anymore.
	builds=/root/.local/share/borgy/dist/v1.2.3
	until_ok $leader test -e $builds/borgy-linux-$other
	docker rm --force "$net-mirror" >/dev/null
	$pi sh -c "printf '#!/bin/sh\necho %s\n' $otherwise >/usr/local/bin/arch; printf '#!/bin/sh\n[ \"\$1\" = -m ] && exec arch\nexec /usr/bin/uname \"\$@\"\n' >/usr/local/bin/uname; chmod 755 /usr/local/bin/arch /usr/local/bin/uname"
	refused 'put borgy-darwin-arm64 in dist/v1.2.3' 'a system without a release' $server curl -sSk --fail-with-body https://leader:2017/borgy/darwin-arm64
	$leader mv $builds/borgy-linux-$other $builds/kept
	refused "put borgy-linux-$other in dist/v1.2.3" 'the one line says what is missing' $pi sh -c "$invite"
	refused '' 'nothing is installed then' $pi which borgy
	$leader mv $builds/kept $builds/borgy-linux-$other

	# The invitation works once: then someone approves the machine.
	has 'borgy machine approve SHA256:' 'the same line again' $pi sh -c "$invite"
	has "won't start with the machine" 'a machine without systemd' $pi borgy join leader --key "$($pi grep -o 'SHA256:[^\"]*' /root/.local/share/borgy/worker.json)"
	ok 'it waits' listed '^pi pending'
	has 'pi joins' 'approve it' $leader borgy machine approve pi
	until_ok listed '^pi online'

	# The line again is how to upgrade a machine.
	id=$($leader borgy job submit --on server sh -c 'sleep 4; echo survived')
	until_ok sh -c "$leader borgy job list | grep '$id *running'"
	has 'works for leader:2017, as server' 'the line again, on a machine that joined' $server sh -c "$invite"
	has survived 'its jobs go on' $leader borgy job logs --follow "$id"

	# Where jobs run.
	has leader 'a command runs on the leader' $leader borgy job run hostname
	has server 'or where it says' $leader borgy job run --on server hostname
	has /root 'in the home directory there' $leader borgy job run --on server pwd
	has 'pi tv' 'capabilities' sh -c "$leader borgy machine capabilities pi --add tv | sed 's/^/pi /; s/pi .*tv/pi tv/'"
	has pi 'a command for a capability' $leader borgy job run --need tv --need linux hostname
	refused 'it needs nonsense' 'a capability that nobody has' $leader borgy job run --need nonsense hostname
	refused 'from the root' 'a relative directory elsewhere' $leader borgy job run --on pi --dir x pwd
	has 'data is /root/.local/share/borgy/volumes/data on server' 'a volume on another machine' $leader borgy volume add data --on server
	refused 'it needs the volume data' 'only that one has it' $leader borgy job run -v data hostname
	has server 'a job that uses it' $leader borgy job run --need linux -v data sh -c 'cd $BORGY_VOLUME_DATA && hostname'
	$leader borgy job run --on server sh -c 'echo out; echo err >&2; exit 7' >/tmp/borgy-e2e-out 2>/tmp/borgy-e2e-err
	ok 'its exit code' [ $? -eq 7 ]
	ok 'its output' [ "$(cat /tmp/borgy-e2e-out /tmp/borgy-e2e-err)" = "$(printf 'out\nerr')" ]
	rm -f /tmp/borgy-e2e-out /tmp/borgy-e2e-err
	ok 'as many bytes as it writes' [ "$($leader borgy job run --on server head -c 20000000 /dev/zero | wc -c)" -eq 20000000 ]
	refused 'not found' 'a command that is not there' $leader borgy job run --on pi nonsense
	ok 'nothing is left there' [ -z "$($server ls /root/.local/share/borgy/jobs)" ]
	jobs=$($leader borgy job submit --everywhere hostname)
	ok 'everywhere' [ "$(echo "$jobs" | cut -d' ' -f2 | tr '\n' ' ')" = 'leader server pi ' ]
	echo "$jobs" | while read -r id name; do has "$name" "  on $name" $leader borgy job logs --follow "$id"; done

	# A machine that only leads.
	has 'leader takes no more jobs' 'pause a machine' $leader borgy machine pause leader
	refused 'takes no jobs until borgy machine resume leader' 'a command that does not say where' $leader borgy job run hostname
	has server 'one that does' $leader borgy job run --on server hostname
	ok 'it shows' listed '^leader online,paused'
	has 'leader takes jobs' 'resume it' $leader borgy machine resume leader

	# It may listen on one address, on the same port, and its machines stay.
	ip=$($leader hostname -i)
	has "https://$ip:2017/install" 'listen on one address' $leader borgy machine add --listen "$ip"
	refused 'Could not connect' 'not on others' $leader curl -sSk https://127.0.0.1:2017/install
	has server 'the machines are still there' $leader borgy job run --on server hostname
	has 'https://leader:2017/install' 'on all of them again' $leader borgy machine add --listen :: --address leader

	# A job goes on while its machine is cut off, while borgy restarts there, and while its leader does.
	id=$($leader borgy job submit --on server sh -c 'i=0; while [ $i -lt 120 ]; do echo $i; i=$((i + 1)); sleep 0.1; done; exit 3')
	until_ok sh -c "$leader borgy job logs $id | grep '^5$'"
	$server systemctl kill --signal KILL --kill-whom main borgy
	until_ok sh -c "$leader borgy job logs $id | grep '^20$'"
	$leader borgy daemon stop
	until_ok sh -c "$leader borgy job logs $id | grep '^40$'"
	until_ok listed '^server online'
	docker network disconnect "$net" "$net-server"
	stops=$($leader borgy job submit --on pi sleep 1000)
	until_ok sh -c "$leader borgy job list | grep '$stops *running'"
	has "$stops stopped" 'stop a job on another machine' $leader borgy job stop "$stops"
	# Nothing says that the connection is dead, but the lack of an answer.
	until_ok listed '^server offline'
	docker network connect --alias server "$net" "$net-server"
	ok 'all of its output, once' [ "$($leader timeout 60 borgy job logs --follow "$id")" = "$(seq 0 119)" ]
	has "$id failed 3" 'and its exit code' sh -c "$leader borgy job list --all | tr -s ' '"

	# A service on another machine, that the leader's port leads to.
	has 'web ' 'a service' $leader borgy service run web --on server --publish 8090:8123 -- sh -c 'exec busybox nc -ll -p 8123 -e hostname'
	# shellcheck disable=SC2329 # until_ok calls it
	reach() { $pi sh -c 'busybox nc -w 5 leader 8090 </dev/null | grep server'; }
	until_ok reach
	has '8090:8123' 'where it is' $leader borgy service list
	$leader borgy daemon stop
	until_ok listed '^server online'
	until_ok reach
	ok 'its job went on' [ "$($leader borgy job list --all | grep -c ' web ')" -eq 1 ]
	refused 'the service web runs there' 'remove its machine' $leader borgy machine remove server
	ok 'remove it' $leader borgy service remove web

	# A job waits for a machine that is offline.
	$pi borgy daemon stop
	until_ok listed '^pi offline'
	id=$($leader borgy job submit --on pi echo back)
	has "$id queued" 'a job waits for its machine' sh -c "$leader borgy job list | tr -s ' '"
	refused 'this machine works for' 'a command there starts borgy again' $pi borgy job list
	has back 'then it runs' $leader timeout 30 borgy job logs --follow "$id"

	# A laptop, which pi is now, uses the cluster without running its jobs: approval as a worker isn't enough.
	leaderkey=$($pi grep -o 'SHA256:[^\"]*' /root/.local/share/borgy/worker.json)
	has 'has yet to approve this machine' 'a machine that nobody approved as a client' $pi borgy context add --key "$leaderkey" home leader
	refused 'may not use this cluster' 'it can do nothing' $pi borgy job list
	approve=$($pi borgy context add --key "$leaderkey" home leader | grep 'borgy client approve')
	# shellcheck disable=SC2086 # the command is several words
	ok 'approve it' $leader $approve
	has server 'its commands go to the cluster' $pi borgy job run --on server hostname
	has '/root leader' 'by default, on the leader, in the home directory' $pi borgy job run -- sh -c 'echo $(pwd) $(hostname)'
	refused 'from the root' 'a relative directory' $pi borgy job run --dir x pwd
	refused 'this machine works for' 'and with --context local, stay there' $pi borgy --context local job list
	has '* home leader:2017' 'the contexts' sh -c "$pi borgy context list | tr -s ' '"
	id=$($pi borgy job submit --on server sh -c 'i=0; while [ $i -lt 60 ]; do echo $i; i=$((i + 1)); sleep 0.1; done')
	(sleep 2; $leader borgy daemon stop; sleep 1; $leader borgy job list) >/dev/null 2>&1 &
	ok 'it goes on while the leader restarts' [ "$($pi timeout 60 borgy job logs --follow "$id")" = "$(seq 0 59)" ]
	wait
	until_ok listed '^server online'
	has 'long over' 'output for longer than a request may take' $pi borgy job run sh -c 'sleep 12; echo long over'
	# Into a job on another machine.
	id=$($pi borgy job submit --on server sh -c 'busybox nc -ll -p 8123 -e cat & busybox nc -l -p 8124 -e sleep 1000')
	until_ok sh -c "$leader borgy job list | grep '$id *running'"
	has server 'a command in it' $pi borgy job exec "$id" hostname
	ok 'as many bytes both ways' $pi sh -c "head -c 5000000 /dev/urandom >/tmp/in; [ \"\$(borgy job exec $id cat </tmp/in | cksum)\" = \"\$(cksum </tmp/in)\" ]"
	has '/dev/pts/' 'a terminal' $pi script -qec "stty rows 33 cols 44; borgy job exec $id sh -c 'tty; stty size'" /dev/null
	has '33 44' 'its size' $pi script -qec "stty rows 33 cols 44; borgy job exec $id stty size" /dev/null
	has '55 66' 'and its new size' $pi script -qec "stty rows 33 cols 44; (sleep 1; stty rows 55 cols 66 </dev/tty) & borgy job exec $id sh -c 'sleep 2; stty size'" /dev/null
	has 'hello 5' 'a shell in it' $pi sh -c "(sleep 1; echo 'echo hello \$((2 + 3))'; sleep 1; echo exit) | script -qec 'borgy job exec $id' /dev/null"
	docker exec --detach "$net-pi" borgy job port-forward "$id" 8123 8124
	has hello 'a port of it' sh -c "$pi sh -c 'for i in 1 2 3 4 5 6 7 8 9; do echo hello | busybox nc -w 5 127.0.0.1 8123 && break; sleep 0.2; done'"
	docker exec --detach "$net-pi" sh -c 'busybox nc 127.0.0.1 8124 </dev/zero'
	sleep 1
	has server 'one that reads nothing leaves room for others' $pi timeout 10 borgy job exec "$id" hostname
	$leader borgy job stop "$id" >/dev/null
	forever=$($pi borgy job submit sleep 1000)
	$pi timeout 60 borgy job logs --follow "$forever" >/dev/null 2>/tmp/borgy-e2e-cut &
	cut=$!
	sleep 1
	ok 'remove it' $leader borgy client remove pi
	wait $cut
	ok 'what it had open ends' [ $? -eq 1 ]
	has 'may not use this cluster' 'as it says' cat /tmp/borgy-e2e-cut
	rm -f /tmp/borgy-e2e-cut
	has stopped 'its jobs stay' $leader borgy job stop "$forever"
	has 'commands go to leader' 'one line does all of it' $pi sh -c "$($leader borgy client add --address leader 2>/dev/null)"
	has '^pi ' 'the client' sh -c "$leader borgy client list | sed 's/^/^/'"
	ok 'forget them' $pi sh -c 'borgy context remove leader && borgy context remove home'

	# Once the leader is upgraded, it upgrades its machines, and jobs go on.
	until_ok listed '^pi online'
	until_ok listed '^server online v1.2.3'
	id=$($leader borgy job submit --on server sh -c 'i=0; while [ $i -lt 200 ]; do echo $i; i=$((i + 1)); sleep 0.1; done; umask')
	has 'automatic upgrades are off' 'not by itself' $leader borgy machine upgrade --automatic off
	$leader borgy daemon stop
	has 'v1.2.4' 'the next version' $leader /next/borgy machine list
	until_ok listed '^server online v1.2.3'
	until_ok listed '^pi online v1.2.3'
	pid=$($server systemctl show --property MainPID borgy)
	has 'to v1.2.4, one at a time: server' 'upgrade one' $leader borgy machine upgrade server
	until_ok listed '^server online v1.2.4 [0-9]'
	ok 'its borgy is another' $server sh -c '[ "$(borgy version)" = v1.2.4 ]'
	ok 'in the same process' [ "$($server systemctl show --property MainPID borgy)" = "$pid" ]
	ok 'nothing is left of the other' $server sh -c '[ ! -e /usr/local/bin/borgy.old ] && [ ! -e /root/.local/share/borgy/upgrade.json ]'
	ok 'its job goes on, with all of its output' [ "$($leader timeout 60 borgy job logs --follow "$id")" = "$(seq 0 199; echo 0022)" ]
	has 0022 'a job as before' $leader borgy job run --on server sh -c umask
	ok 'not the other' listed '^pi online v1.2.3 '
	has 'automatic upgrades are on' 'by itself' $leader borgy machine upgrade --automatic on
	until_ok listed '^pi online v1.2.4 [0-9]'
	has 'nothing to upgrade' 'all are' $leader borgy machine upgrade

	# Machines leave.
	has 'works for itself' 'leave' $pi borgy leave
	has pi 'it has jobs of its own again' $pi borgy job run hostname
	id=$($leader borgy job submit --on server sleep 1000)
	until_ok sh -c "$leader borgy job list | grep '$id *running'"
	refused --force 'remove a machine that runs a job' $leader borgy machine remove server
	ok 'by force' $leader borgy machine remove --force server
	until_ok sh -c "$leader borgy job list --all | grep '$id *lost'"
	ok 'remove the other' $leader borgy machine remove pi
	until_ok listed '^server pending'
}
main
[ "$fails" -eq 0 ] || $leader tail -30 /root/.local/share/borgy/daemon.log
finish
