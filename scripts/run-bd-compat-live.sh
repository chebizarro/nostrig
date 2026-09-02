#!/usr/bin/env bash
#
# Run the bd compatibility live relay tier against disposable Docker relays.
#
# This script fails rather than skips. A live tier that skipped when Docker,
# the binary, or the relays were missing would report success for a run that
# certified nothing, which is the one outcome it exists to prevent.
#
# Everything it creates is disposable and removed on exit: three relay
# containers, their volumes, and a private working directory. Retained evidence
# is written under build/compat-live/ and is redacted before it is written.

set -euo pipefail

# A live run holds ephemeral signing keys and a command journal naming every
# command the coordinator processed. Nothing it writes is world-readable.
umask 077

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$repo_root"

compose_file="${MANIFEST_COMPAT_LIVE_COMPOSE_FILE:-$repo_root/test/acceptance/compose.yaml}"
artifact_root="${MANIFEST_COMPAT_LIVE_ARTIFACT_ROOT:-$repo_root/build/compat-live}"
binary="${MANIFEST_COMPAT_BD_BINARY:-$repo_root/bin/bd}"
project="bd-compat-live-$$"
test_timeout="${MANIFEST_COMPAT_LIVE_TIMEOUT:-20m}"

# The three disposable relays the compose file publishes on the loopback
# interface. They are never remote: a live run must not depend on, or write to,
# infrastructure it does not own.
relays="ws://127.0.0.1:17001,ws://127.0.0.1:17002,ws://127.0.0.1:17003"

fail() {
	printf 'compat-live: %s\n' "$1" >&2
	exit 1
}

command -v docker >/dev/null 2>&1 || fail "docker is required; the live tier fails rather than skipping"
docker compose version >/dev/null 2>&1 || fail "docker compose v2 is required"
docker info >/dev/null 2>&1 || fail "the docker daemon is not reachable"
[ -x "$binary" ] || fail "$binary is missing or not executable; run make build first"
[ -f "$compose_file" ] || fail "compose file $compose_file is missing"

rm -rf "$artifact_root"
mkdir -p "$artifact_root"

# The compose file also defines a signer service this tier does not use. Its
# required variables are given disposable placeholder values so compose can
# parse the file; no signer container is ever started.
export SIGNET_DB_KEY="${SIGNET_DB_KEY:-$(printf '0%.0s' $(seq 1 64))}"
export SIGNET_BUNKER_NSEC="${SIGNET_BUNKER_NSEC:-nsec1compatlive}"
export SIGNET_SOURCE_CONTEXT="${SIGNET_SOURCE_CONTEXT:-$repo_root/test/acceptance}"

compose() {
	docker compose -p "$project" -f "$compose_file" "$@"
}

teardown() {
	status=$?
	# Compose logs are captured before the containers are removed, and only
	# from the relays this run started.
	compose logs --no-color relay-1 relay-2 relay-3 \
		>"$artifact_root/compose-logs.txt" 2>&1 || true
	compose down -v --remove-orphans >/dev/null 2>&1 || true
	exit "$status"
}
trap teardown EXIT

printf 'compat-live: starting three disposable relays\n'
compose up -d relay-1 relay-2 relay-3 >/dev/null

# Readiness is proved inside the Go harness by an accepted signed publication.
# This loop only waits for the ports to accept a connection, so a container
# that never starts fails here rather than inside a scenario.
for port in 17001 17002 17003; do
	deadline=$((SECONDS + 60))
	until nc -z 127.0.0.1 "$port" >/dev/null 2>&1; do
		[ "$SECONDS" -lt "$deadline" ] || fail "relay on port $port never accepted a connection"
		sleep 1
	done
done

# Authoring live goldens is the same local-only operation as compat-update:
# a run that rewrote the expectations it verifies would certify nothing. The
# in-test guard refuses under CI as well; this one refuses before the relays
# are even used.
update_flag=""
if [ -n "${MANIFEST_COMPAT_LIVE_UPDATE:-}" ]; then
	[ -z "${CI:-}" ] || fail "live golden refresh is local-only: CI must never rewrite the expectations it verifies"
	update_flag="-update-live"
	printf 'compat-live: authoring goldens from this run\n'
fi

printf 'compat-live: running the live corpus\n'
set +e
MANIFEST_COMPAT_BD_BINARY="$binary" \
	MANIFEST_COMPAT_LIVE_RELAYS="$relays" \
	MANIFEST_COMPAT_LIVE_ARTIFACTS="$artifact_root" \
	go test -mod=readonly -count=1 -tags=manifest_compat_live \
	-timeout="$test_timeout" -run='^TestBDCompatibilityLiveCorpus$' -v \
	./test/compat/beads ${update_flag:+$update_flag} 2>&1 | tee "$artifact_root/test.log"
status="${PIPESTATUS[0]}"
set -e

if [ "$status" -ne 0 ]; then
	fail "the live corpus failed; evidence is retained under $artifact_root"
fi
printf 'compat-live: passed; evidence retained under %s\n' "$artifact_root"
