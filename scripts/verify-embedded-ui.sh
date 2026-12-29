#!/bin/sh
# verify-embedded-ui.sh DIST BINARY...
#
# Fails unless DIST is a production build of the dashboard (public/ui,
# `npm run build`) and every BINARY embeds exactly that build. Release and CI
# run it after `go build -tags embedui`, so a release never ships the
# placeholder page, an empty dist or a stale one.
#
# The dist checks: index.html exists, loads a module script from assets/
# (Vite writes ./assets/... with base './'), never loads src/ (an unbuilt
# index.html), and every assets/ file it references exists. The binary check: //go:embed keeps each file's
# path (ui/dist/...) in the binary, so every file of DIST must appear there.
# A binary built without -tags embedui, or from another build, has none or
# other hashed names.
set -eu

if [ "$#" -lt 2 ]; then
	echo "usage: $0 DIST BINARY..." >&2
	exit 2
fi
dist=$1
shift

fail() {
	echo "verify-embedded-ui: $*" >&2
	exit 1
}

index="$dist/index.html"
[ -s "$index" ] || fail "$index is missing or empty; build public/ui first"
if grep -Eq 'src="(\.?/)?src/' "$index"; then
	fail "$index loads src/: an unbuilt index.html, not a production build"
fi
# "./assets/x.js" and "/assets/x.js" both become assets/x.js.
# "./assets/x.js" and "/assets/x.js" both become assets/x.js.
refs=$(grep -Eo '"(\.?/)?assets/[^"]*"' "$index" | tr -d '"' | sed -E 's|^\.?/||' | sort -u)
printf '%s\n' "$refs" | grep -q '^assets/.*\.js$' || fail "$index loads no assets/*.js module"
printf '%s\n' "$refs" | while IFS= read -r ref; do
	[ -f "$dist/$ref" ] || fail "$index references $ref, which is not in $dist"
done

files=$(cd "$dist" && find . -type f | sed 's|^\./||' | sort)
count=$(printf '%s\n' "$files" | wc -l | tr -d ' ')
for bin in "$@"; do
	[ -f "$bin" ] || fail "$bin does not exist"
	printf '%s\n' "$files" | while IFS= read -r f; do
		grep -aqF "ui/dist/$f" "$bin" || fail "$bin does not embed ui/dist/$f (built without -tags embedui, or from another build?)"
	done
	echo "verify-embedded-ui: $bin embeds all $count files of $dist"
done
