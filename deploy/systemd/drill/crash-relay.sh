#!/bin/sh
# Drill stand-in for a new relay version that passes the smoke test but dies
# on every start before its own Preflight (relay-drill.sh, "crash").
case "$1" in
-version)
	echo "zeroaggro-relay v1.2.0 (drill build that crashes before Preflight)"
	exit 0
	;;
-update-selftest) exit 0 ;;
esac
echo "drill v1.2.0: crashing before Preflight" >&2
exit 1
