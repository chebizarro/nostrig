#!/usr/bin/env bash
#
# Run the Phase 2 team acceptance walk against disposable Docker relays.
#
# Like the bd compatibility live tier this script fails rather than skips. A
# live tier that skipped when Docker or the relays were missing would report
# success for a run that certified nothing, which is the one outcome it exists
# to prevent. The Go test itself skips when no relay set is configured, because
# a developer running `go test -tags=manifest_acceptance ./...` should not have
# a failure they did not ask for; this script is what CI and a release ceremony
# invoke, and it configures the relays before it runs anything.
#
# Everything it creates is disposable and removed on exit.

set -euo pipefail

# A live run holds ephemeral signing keys. Nothing it writes is world-readable.
umask 077

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$repo_root"

compose_file="${MANIFEST_TEAM_ACCEPTANCE_COMPOSE_FILE:-$repo_root/test/acceptance/compose.yaml}"
artifact_root="${MANIFEST_TEAM_ACCEPTANCE_ARTIFACT_ROOT:-$repo_root/build/team-acceptance-live}"
project="team-acceptance-live-$$"
test_timeout="${MANIFEST_TEAM_ACCEPTANCE_TIMEOUT:-15m}"

# The three disposable relays the compose file publishes on the loopback
# interface. They are never remote: a live run must not depend on, or write to,
# infrastructure it does not own.
relays="ws://127.0.0.1:17001,ws://127.0.0.1:17002,ws://127.0.0.1:17003"

fail() {
	printf 'team-acceptance-live: %s\n' "$1" >&2
	exit 1
}

command -v docker >/dev/null 2>&1 || fail "docker is required; the live tier fails rather than skipping"
docker compose version >/dev/null 2>&1 || fail "docker compose v2 is required"
docker info >/dev/null 2>&1 || fail "the docker daemon is not reachable"
[ -f "$compose_file" ] || fail "compose file $compose_file is missing"

rm -rf "$artifact_root"
mkdir -p "$artifact_root"

# The compose file also defines a signer service this tier does not use. Its
# required variables are given disposable placeholder values so compose can
# parse the file; no signer container is ever started.
export SIGNET_DB_KEY="${SIGNET_DB_KEY:-$(printf '0%.0s' $(seq 1 64))}"
export SIGNET_BUNKER_NSEC="${SIGNET_BUNKER_NSEC:-nsec1teamacceptance}"
export SIGNET_SOURCE_CONTEXT="${SIGNET_SOURCE_CONTEXT:-$repo_root/test/acceptance}"

compose() {
	docker compose -p "$project" -f "$compose_file" "$@"
}

teardown() {
	status=$?
	compose logs --no-color relay-1 relay-2 relay-3 \
		>"$artifact_root/compose-logs.txt" 2>&1 || true
	compose down -v --remove-orphans >/dev/null 2>&1 || true
	exit "$status"
}
trap teardown EXIT

printf 'team-acceptance-live: starting three disposable relays\n'
compose up -d relay-1 relay-2 relay-3 >/dev/null

# Readiness is proved inside the Go harness by a publication the relay accepts
# and later re-serves. This loop only waits for the ports to accept a
# connection, so a container that never starts fails here rather than inside a
# scenario.
for port in 17001 17002 17003; do
	deadline=$((SECONDS + 60))
	until nc -z 127.0.0.1 "$port" >/dev/null 2>&1; do
		[ "$SECONDS" -lt "$deadline" ] || fail "relay on port $port never accepted a connection"
		sleep 1
	done
done

printf 'team-acceptance-live: running the team acceptance walk\n'
set +e
MANIFEST_ACCEPTANCE_RELAYS="$relays" \
	go test -mod=readonly -count=1 -tags=manifest_acceptance \
	-timeout="$test_timeout" -run='^TestLiveTeamConfigurationSurvivesRealRelays$' -v \
	./test/acceptance/team 2>&1 | tee "$artifact_root/test.log"
status="${PIPESTATUS[0]}"
set -e

if [ "$status" -ne 0 ]; then
	fail "the team acceptance walk failed; evidence is retained under $artifact_root"
fi

# A skip is not a pass. The Go test skips without relays, and this script has
# just supplied them, so a skip here means the harness did not see them.
if grep -q -- '--- SKIP' "$artifact_root/test.log"; then
	fail "the live walk skipped despite configured relays; it certified nothing"
fi

printf 'team-acceptance-live: passed; evidence retained under %s\n' "$artifact_root"
