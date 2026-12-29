#!/bin/sh
# go-build-release.sh OUTPUT PACKAGE [BUILD_TAGS]
#
# The one release build of a ZeroAggro binary, shared by the release
# workflow and the Dockerfiles so they can't drift. Run it from the Go module
# directory (public/ or cloud/). The environment gives:
#   VERSION  release version (default "dev"), COMMIT  git commit (default
#   "unknown"); both go into pkg/buildinfo and the --version line;
#   BUILT_AT  build time, RFC 3339 UTC (YYYY-MM-DDTHH:MM:SSZ), into
#   pkg/buildinfo only (not the --version line); unset, it is derived from
#   SOURCE_DATE_EPOCH (the commit time in CI, so builds stay
#   reproducible), and with neither the binary has no build time;
#   GOOS, GOARCH  target platform (default: the host's).
# Builds are static (CGO_ENABLED=0), path-independent (-trimpath) and
# stripped (-s -w). GOWORK=off: the module's own go.mod/go.sum decide every
# dependency version, never the repo-root go.work (which also pulls in cloud/
# and e2e/), so the release binaries match the images and the public module.
set -eu

if [ "$#" -lt 2 ] || [ "$#" -gt 3 ]; then
	echo "usage: $0 OUTPUT PACKAGE [BUILD_TAGS]" >&2
	exit 2
fi
out=$1
pkg=$2
tags=${3:-}
bi=github.com/zeroaggro/zeroaggro/pkg/buildinfo

built_at=${BUILT_AT:-}
if [ -z "$built_at" ] && [ -n "${SOURCE_DATE_EPOCH:-}" ]; then
	case $SOURCE_DATE_EPOCH in
	*[!0-9]*)
		echo "$0: SOURCE_DATE_EPOCH must be a non-negative integer" >&2
		exit 2
		;;
	esac
	# GNU coreutils and BusyBox take -d @N, BSD date takes -r N.
	built_at=$(date -u -d "@$SOURCE_DATE_EPOCH" +%Y-%m-%dT%H:%M:%SZ 2>/dev/null ||
		date -u -r "$SOURCE_DATE_EPOCH" +%Y-%m-%dT%H:%M:%SZ)
fi
# Only the one shape: anything else (a space above all) would change the
# -ldflags below. The pattern does not check the calendar: an impossible
# date (2026-02-31) builds, and pkg/buildinfo then reports no build time,
# as for a local build. SOURCE_DATE_EPOCH, which CI sets, is always valid.
case $built_at in
"" | [0-9][0-9][0-9][0-9]-[0-1][0-9]-[0-3][0-9]T[0-2][0-9]:[0-5][0-9]:[0-6][0-9]Z) ;;
*)
	echo "$0: BUILT_AT must be YYYY-MM-DDTHH:MM:SSZ (UTC)" >&2
	exit 2
	;;
esac

CGO_ENABLED=0 GOWORK=off exec go build -trimpath -buildvcs=false ${tags:+-tags "$tags"} \
	-ldflags "-s -w -X $bi.Version=${VERSION:-dev} -X $bi.Commit=${COMMIT:-unknown}${built_at:+ -X $bi.BuiltAt=$built_at}" \
	-o "$out" "$pkg"
