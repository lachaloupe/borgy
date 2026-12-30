#!/bin/sh
# Installs borgy from a leader, and has this machine work for it, or its commands go there.
#
#   sh -s [TOKEN]    the token approves the machine; without one, someone does on the leader
#
# BORGY_DIR is where borgy goes: /usr/local/bin for root, and ~/.local/bin for others.
set -eu

fail() {
	echo "borgy install: $*" >&2
	exit 1
}

# A script that is cut short does nothing: the last line runs it.
main() {
	leader='%[1]s'
	case $(uname -s) in
	Linux) os=linux ;;
	Darwin) os=darwin ;;
	*) fail "no borgy for $(uname -s)" ;;
	esac
	case $(uname -m) in
	x86_64 | amd64) arch=amd64 ;;
	aarch64 | arm64) arch=arm64 ;;
	*) fail "no borgy for $(uname -m)" ;;
	esac
	if [ "$(id -u)" = 0 ]; then
		dir=${BORGY_DIR:-/usr/local/bin}
	else
		dir=${BORGY_DIR:-$HOME/.local/bin}
	fi
	mkdir -p "$dir"
	tmp=$(mktemp "$dir/.borgy.XXXXXX")
	trap 'rm -f "$tmp"' EXIT
	# The leader proves that it has the key: nobody else can answer.
	# It may download the borgy of another system first.
	status=$(curl -sSk --pinnedpubkey '%[3]s' -o "$tmp" -w '%%{http_code}' "https://$leader/borgy/$os-$arch") ||
		fail "can't get borgy from $leader"
	[ "$status" = 200 ] || fail "$(cat "$tmp")"
	chmod 755 "$tmp"
	mv "$tmp" "$dir/borgy"
	echo "borgy install: $dir/borgy"
	case ":$PATH:" in
	*":$dir:"*) ;;
	*) echo "borgy install: add $dir to PATH to run borgy by its name" ;;
	esac
	"$dir/borgy" %[4]s "$leader" --key '%[2]s' ${1:+--token "$1"} </dev/null
}

main "$@"
