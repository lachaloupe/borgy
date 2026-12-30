#!/bin/sh
# Checks borgy's command line.
. /e2e/lib.sh

has devel 'version' borgy version
has 'virtual cluster' 'help' borgy --help
refused nonsense 'an unknown command' borgy nonsense
refused 'this machine has none' 'a service without systemd' borgy daemon install
refused 'works for no leader' 'leave no leader' borgy leave
refused "isn't a key" 'join a leader without a key' borgy join here --key x
finish
