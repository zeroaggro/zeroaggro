#!/usr/bin/env bash
# Rehearsal of the relay's self-update under a real systemd (issue #187).
#
# Usage: public/deploy/systemd/drill/relay-drill.sh   (Linux, or Git Bash on Windows)
# Needs: docker, network for the Go module and Debian package downloads.
# Env:   DRILL_LOG_DIR=<dir>  copy each scenario's journal and feed log there
#
# It builds a Debian image with systemd as PID 1 (Dockerfile) and drill
# builds of the relay, and runs these scenarios at the same time, each in
# its own container with the real unit (../zeroaggro-relay.service), the
# documented layout, v1.0.0 installed and its own signed feed:
#   update  v1.1.0 is installed (exit 42), its /readyz proves it and it
#           commits; a database backup from before the update exists;
#   crash   v1.2.0 crashes before its Preflight: the guard of v1.0.0 rolls
#           back, v1.2.0 is remembered as failed, v1.0.0 serves the database;
#   floor   v1.3.0 has a rollback_floor above v1.0.0: only reported, nothing
#           is replaced. Before that, the relay with /.dockerenv in place
#           (a container) has no updater at all.
# Otherwise /.dockerenv is removed, so that the container counts as a host.
# The feed key and CA are generated for this run only (build tag
# zeroaggro_drill, public/pkg/update/keys_drill.go) and deleted with the
# work directory. A scenario waits for the relay's random 1-5 minute first
# check, so the run takes up to about 8 minutes after the builds. Only the
# containers and files it created are removed at the end.
set -euo pipefail
export MSYS_NO_PATHCONV=1

here=$(cd "$(dirname "$0")" && pwd)
public=$(cd "$here/../../.." && pwd)
image=zeroaggro-relay-drill:local
prefix=zeroaggro-relay-drill-$$
scenarios="update crash floor"
work=$(mktemp -d)

# hostpath gives docker a path it understands (Git Bash: C:/...).
hostpath() { if command -v cygpath >/dev/null 2>&1; then cygpath -m "$1"; else printf '%s' "$1"; fi; }
log() { printf '%s %s\n' "$(date +%H:%M:%S)" "$*"; }

cleanup() {
	for s in $scenarios; do
		if [ -n "${DRILL_LOG_DIR:-}" ] && docker inspect "$prefix-$s" >/dev/null 2>&1; then
			mkdir -p "$DRILL_LOG_DIR"
			docker exec "$prefix-$s" journalctl -u zeroaggro-relay --no-pager -o short-precise >"$DRILL_LOG_DIR/$s-journal.txt" 2>&1 || true
			docker exec "$prefix-$s" cat /drill/feed.log >"$DRILL_LOG_DIR/$s-feed.log" 2>&1 || true
		fi
		docker rm -f "$prefix-$s" >/dev/null 2>&1 || true
	done
	rm -rf "$work"
}
trap cleanup EXIT

log "building the systemd image ($image) and the drill binaries (golang:1.27)"
docker build -q -t "$image" "$(hostpath "$here")" >/dev/null &
image_build=$!
mkdir -p "$work/out"
docker run --rm -v "$(hostpath "$public")":/src:ro -v "$(hostpath "$work/out")":/out -w /src \
	-e CGO_ENABLED=0 -e GOWORK=off -e GOFLAGS="-buildvcs=false -p=4" golang:1.27 bash -euc '
		go build -tags zeroaggro_drill -o /out/drill-feed ./cmd/zeroaggro-drill-feed
		/out/drill-feed init -dir /out/feed >/dev/null
		bi=github.com/zeroaggro/zeroaggro/pkg/buildinfo
		for v in v1.0.0 v1.1.0; do
			go build -trimpath -tags zeroaggro_drill \
				-ldflags "-s -w -X $bi.Version=$v -X $bi.Commit=drill $(cat /out/feed/ldflags)" \
				-o /out/relay-$v ./cmd/relay
		done
		cp /out/relay-v1.1.0 /out/relay-v1.3.0 # never run, only offered
		go env GOARCH >/out/arch'
wait "$image_build"
cp "$here/crash-relay.sh" "$work/out/relay-v1.2.0"
cp "$here/../zeroaggro-relay.service" "$work/out/"
cat >"$work/out/relay.json" <<'JSON'
{
  "listen_addr": "127.0.0.1:8080",
  "db_path": "/var/lib/zeroaggro-relay/relay.db",
  "project_id": "drill",
  "admin_token": "drill-admin-token-0123456789",
  "update_feed": { "disabled": true },
  "update": {
    "mode": "auto",
    "check_interval_sec": 300,
    "rollback_timeout_sec": 120,
    "feed_url": "https://127.0.0.1:8443/feed"
  }
}
JSON
arch=$(tr -d '\r\n' <"$work/out/arch")

# scenario NAME VERSION [PUBLISH-FLAGS...] runs in its own process. Its
# output is only PASS and FAIL lines; it fails unless everything passed.
scenario() {
	local s=$1 version=$2 box="$prefix-$1" ok=0
	shift 2
	in_box() { docker exec "$box" sh -c "$1"; }
	check() { # WHAT SECONDS SHELL-CONDITION
		local end=$((SECONDS + $2))
		until in_box "$3" >/dev/null 2>&1; do
			if [ "$SECONDS" -ge "$end" ]; then
				printf 'FAIL %s: %s (not within %ss: %s)\n' "$s" "$1" "$2" "$3"
				ok=1
				return 0
			fi
			sleep 2
		done
		printf 'PASS %s: %s\n' "$s" "$1"
	}
	local bin=/opt/zeroaggro-relay/zeroaggro-relay data=/var/lib/zeroaggro-relay
	local journal='journalctl -u zeroaggro-relay --no-pager'
	local ready='curl -fsS http://127.0.0.1:8080/readyz'

	docker run -d --name "$box" --privileged --cgroupns=private --tmpfs /run --tmpfs /run/lock "$image" >/dev/null
	for _ in $(seq 60); do
		case "$(in_box 'systemctl is-system-running 2>/dev/null' || true)" in running | degraded) break ;; esac
		sleep 1
	done
	docker cp -q "$(hostpath "$work/out")" "$box:/drill"
	# The documented install (docs/relay-operations.md, "Self-update").
	in_box "
		set -e
		chmod 0755 /drill/relay-v* /drill/drill-feed
		/drill/drill-feed publish -dir /drill/feed -component relay -version $version -file /drill/relay-$version -os linux -arch $arch $* >/dev/null
		nohup /drill/drill-feed serve -dir /drill/feed -receiver 127.0.0.1:18080 >/drill/feed.log 2>&1 &
		useradd --system --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin zeroaggro-relay
		install -d -o zeroaggro-relay -g zeroaggro-relay -m 0755 /opt/zeroaggro-relay
		install -o zeroaggro-relay -g zeroaggro-relay -m 0755 /drill/relay-v1.0.0 $bin
		install -d -o root -g zeroaggro-relay -m 0750 /etc/zeroaggro-relay
		install -o root -g zeroaggro-relay -m 0640 /drill/relay.json /etc/zeroaggro-relay/relay.json
		install -m 0644 /drill/zeroaggro-relay.service /etc/systemd/system/zeroaggro-relay.service
		systemctl daemon-reload
	"
	if [ "$s" = floor ]; then
		in_box 'test -e /.dockerenv && systemctl enable --now -q zeroaggro-relay'
		check "a relay in a container has no updater" 60 "$ready && $journal | grep -q 'self-update is off: this relay runs in a container' && test ! -e $data/update"
	fi
	in_box 'rm -f /.dockerenv; systemctl enable -q zeroaggro-relay; systemctl restart zeroaggro-relay'
	check "v1.0.0 runs under the hardened unit" 60 "$ready && $bin -version | grep -q '^zeroaggro-relay v1.0.0 '"

	case "$s" in
	update)
		check "v1.1.0 is installed and commits" 480 "$bin -version | grep -q '^zeroaggro-relay v1.1.0 ' && $journal | grep -q 'update committed'"
		check "exit code 42, nothing pending, ready" 30 "$journal | grep -q 'status=42' && test ! -e $data/update/pending.json && $ready"
		check "a backup from before the update" 5 "ls $data/update/backups/relay-*.db"
		;;
	crash)
		check "the guard restores v1.0.0" 480 "$journal | grep -q 'update guard: restored the previous version'"
		check "v1.2.0 is remembered as failed" 30 "grep -q '\"v1.2.0\"' $data/update/state.json && test ! -e $data/update/pending.json"
		check "v1.0.0 serves the same database" 60 "$bin -version | grep -q '^zeroaggro-relay v1.0.0 ' && $ready && systemctl is-active -q zeroaggro-relay"
		;;
	floor)
		check "v1.3.0 is only reported" 480 "$journal | grep -q 'not installing the release by itself'"
		check "nothing was replaced" 5 "$bin -version | grep -q '^zeroaggro-relay v1.0.0 ' && test ! -e $bin.prev && test ! -e $data/update/pending.json && $ready"
		;;
	esac
	return "$ok"
}

log "running the scenarios: $scenarios"
scenario update v1.1.0 &
update_pid=$!
scenario crash v1.2.0 &
crash_pid=$!
scenario floor v1.3.0 -rollback-floor v1.3.0 &
floor_pid=$!
failed=0
for pid in $update_pid $crash_pid $floor_pid; do wait "$pid" || failed=1; done
if [ "$failed" = 0 ]; then log "all scenarios passed"; else log "FAILED"; fi
exit "$failed"
