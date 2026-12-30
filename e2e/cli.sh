#!/bin/sh
# Checks borgy's command line.
. /e2e/lib.sh

has devel 'version' borgy version
has 'virtual cluster' 'help' borgy --help
refused nonsense 'an unknown command' borgy nonsense
finish
