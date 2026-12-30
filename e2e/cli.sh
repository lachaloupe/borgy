#!/bin/sh
# Checks borgy's command line.
. /e2e/lib.sh

has devel 'version' borgy version
has 'virtual cluster' 'help' borgy --help
refused nonsense 'an unknown command' borgy nonsense
refused 'this machine has none' 'a service without systemd' borgy daemon install
finish
