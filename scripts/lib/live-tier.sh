#!/usr/bin/env bash
#
# Shared runner for the disposable-relay live tiers (bd compatibility and team
# acceptance). It is sourced, not executed.
#
# Both tiers fail rather than skip: a live tier that skipped when Docker or the
# relays were missing would report success for a run that certified nothing,
# which is the one outcome it exists to prevent. That is why assert_no_skip
# lives here and is called by both callers — the check was written once for the
# team tier and the compat tier silently lacked it.
#
# The sourcing script sets these before calling the helpers:
#   TIER                     diagnostic prefix, e.g. "compat-live"
#   LIVE_TIER_REPO_ROOT      repository root
#   LIVE_TIER_PROJECT        per-PID compose project name
#   LIVE_TIER_COMPOSE_FILE   compose file to drive
#   LIVE_TIER_ARTIFACT_ROOT  retained-evidence directory (already created)
# shellcheck shell=bash
# shellcheck disable=SC2154

# The three disposable relays the compose file publishes on the loopback
# interface. They are never remote: a live run must not depend on, or write to,
# infrastructure it does not own.
LIVE_TIER_RELAYS="ws://127.0.0.1:17001,ws://127.0.0.1:17002,ws://127.0.0.1:17003"
LIVE_TIER_RELAY_PORTS=(17001 17002 17003)

fail() {
	printf '%s: %s\n' "$TIER" "$1" >&2
	exit 1
}

require_docker() {
	command -v docker >/dev/null 2>&1 || fail "docker is required; the live tier fails rather than skipping"
	docker compose version >/dev/null 2>&1 || fail "docker compose v2 is required"
	docker info >/dev/null 2>&1 || fail "the docker daemon is not reachable"
}

compose() {
	docker compose -p "$LIVE_TIER_PROJECT" -f "$LIVE_TIER_COMPOSE_FILE" "$@"
}

# The compose file also defines a signer service the live tiers do not use. Its
# required variables are given disposable placeholder values so compose can
# parse the file; no signer container is ever started. The bunker nsec differs
# per tier and is passed in.
export_signer_placeholders() {
	export SIGNET_DB_KEY="${SIGNET_DB_KEY:-$(printf '%064d' 0)}"
	export SIGNET_BUNKER_NSEC="${SIGNET_BUNKER_NSEC:-$1}"
	export SIGNET_SOURCE_CONTEXT="${SIGNET_SOURCE_CONTEXT:-$LIVE_TIER_REPO_ROOT/test/acceptance}"
}

teardown() {
	local status=$?
	# Compose logs are captured before the containers are removed, and only
	# from the relays this run started.
	compose logs --no-color relay-1 relay-2 relay-3 \
		>"$LIVE_TIER_ARTIFACT_ROOT/compose-logs.txt" 2>&1 || true
	compose down -v --remove-orphans >/dev/null 2>&1 || true
	exit "$status"
}

start_relays() {
	printf '%s: starting three disposable relays\n' "$TIER"
	compose up -d relay-1 relay-2 relay-3 >/dev/null
}

# Readiness is proved inside the Go harness by a signed publication the relay
# accepts. This loop only waits for the ports to accept a connection, so a
# container that never starts fails here rather than inside a scenario.
wait_relays() {
	local port deadline
	for port in "${LIVE_TIER_RELAY_PORTS[@]}"; do
		deadline=$((SECONDS + 60))
		until nc -z 127.0.0.1 "$port" >/dev/null 2>&1; do
			[ "$SECONDS" -lt "$deadline" ] || fail "relay on port $port never accepted a connection"
			sleep 1
		done
	done
}

# A skip is not a pass. Where a tier's Go test skips without relays and the
# caller has just supplied them, a skip means the harness did not see them.
# For the compat corpus this is defence in depth rather than the primary guard:
# test/compat/beads/compat_live_test.go:36 states it never calls t.Skip and
# fails instead, so this catches subtest skips beneath it.
assert_no_skip() {
	if grep -q -- '--- SKIP' "$1"; then
		fail "the live tier skipped despite configured relays; it certified nothing"
	fi
}

# A run that executed nothing is not a pass. A mis-typed -run filter or a wrong
# build tag makes `go test` exit 0 having selected no tests: it emits no
# "--- SKIP" line for assert_no_skip to catch, prints "no tests to run", and
# still reports PASS — the same false confidence assert_no_skip exists to
# prevent, one level up. Both tiers run `go test -v`, so every executed test
# emits a "--- PASS:" line; requiring at least one proves a test actually ran.
assert_tests_ran() {
	local ran
	ran=$(grep -c -- '--- PASS:' "$1" || true)
	if [ "$ran" -eq 0 ]; then
		fail "the live tier executed no tests (mis-typed -run or wrong build tag); it certified nothing"
	fi
}
