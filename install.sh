#!/bin/sh
# Installs borgy from its release on GitHub, on Linux (amd64 or arm64), or upgrades it:
#
#   curl -fsSL https://raw.githubusercontent.com/lachaloupe/borgy/main/install.sh | sh
#
# BORGY_VERSION    a release's tag, such as v1.2.3: the latest release by default
# BORGY_DIR        where borgy goes: ~/.local/bin by default, or /usr/local/bin for root
# BORGY_DOWNLOAD   where the release's files are: at GitHub by default
#
# It is for the first machine: the others get borgy from it, with borgy machine add.
# It checks borgy against the release's SHA256SUMS, which comes from the same place.
set -eu

fail() {
	echo "borgy install: $*" >&2
	exit 1
}

# fetch FILE TO downloads the release's FILE.
fetch() {
	if command -v curl >/dev/null; then
		curl -fsSL --proto "$protocols" -o "$2" "$url/$1" || fail "can't download $url/$1"
	else
		wget -q -O "$2" "$url/$1" || fail "can't download $url/$1"
	fi
}

# A script that is cut short does nothing: the last line runs it.
main() {
	if [ "$(id -u)" = 0 ]; then
		dir=${BORGY_DIR:-/usr/local/bin}
	else
		dir=${BORGY_DIR:-$HOME/.local/bin}
	fi
	case $dir in /*) ;; *) dir=$PWD/$dir ;; esac
	url=https://github.com/lachaloupe/borgy/releases/latest/download
	[ -z "${BORGY_VERSION-}" ] || url=https://github.com/lachaloupe/borgy/releases/download/$BORGY_VERSION
	url=${BORGY_DOWNLOAD:-$url}
	protocols='=https'
	[ -z "${BORGY_DOWNLOAD-}" ] || protocols='=http,https'

	[ "$(uname -s)" = Linux ] || fail "no release for $(uname -s) yet"
	case $(uname -m) in
	x86_64 | amd64) file=borgy-linux-amd64 ;;
	aarch64 | arm64) file=borgy-linux-arm64 ;;
	*) fail "no release for $(uname -m)" ;;
	esac
	command -v curl >/dev/null || command -v wget >/dev/null || fail 'it needs curl or wget'

	mkdir -p "$dir"
	tmp=$(mktemp -d "$dir/.borgy.XXXXXX")
	trap 'rm -rf "$tmp"' EXIT
	fetch SHA256SUMS "$tmp/sums"
	fetch "$file" "$tmp/borgy"
	want=$(awk -v name="$file" '$2 == name { print $1 }' "$tmp/sums")
	got=$(sha256sum "$tmp/borgy" | cut -d ' ' -f 1)
	[ -n "$want" ] && [ "$got" = "$want" ] || fail "$file isn't as SHA256SUMS says"
	chmod 755 "$tmp/borgy"
	version=$("$tmp/borgy" version) || fail "it doesn't run here"
	mv "$tmp/borgy" "$dir/borgy"
	echo "borgy install: $dir/borgy $version"
	case ":$PATH:" in
	*":$dir:"*) ;;
	*) echo "borgy install: add $dir to PATH to run borgy by its name" ;;
	esac

	# One that runs is to be this one, which then upgrades the machines that work for it.
	status=$("$dir/borgy" daemon status 2>/dev/null </dev/null) || true
	case $status in
	*'runs: process'*) "$dir/borgy" daemon restart </dev/null ;;
	esac
	case $status in
	*'starts: with the machine'*) ;;
	*) echo "borgy install: for this machine to start borgy: $dir/borgy daemon install" ;;
	esac
}

main
