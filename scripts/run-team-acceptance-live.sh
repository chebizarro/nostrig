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

TIER="team-acceptance-live"
LIVE_TIER_REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$LIVE_TIER_REPO_ROOT"
# shellcheck source=scripts/lib/live-tier.sh
. "$LIVE_TIER_REPO_ROOT/scripts/lib/live-tier.sh"

LIVE_TIER_COMPOSE_FILE="${MANIFEST_TEAM_ACCEPTANCE_COMPOSE_FILE:-$LIVE_TIER_REPO_ROOT/test/acceptance/compose.yaml}"
LIVE_TIER_ARTIFACT_ROOT="${MANIFEST_TEAM_ACCEPTANCE_ARTIFACT_ROOT:-$LIVE_TIER_REPO_ROOT/build/team-acceptance-live}"
LIVE_TIER_PROJECT="team-acceptance-live-$$"
test_timeout="${MANIFEST_TEAM_ACCEPTANCE_TIMEOUT:-15m}"

require_docker
[ -f "$LIVE_TIER_COMPOSE_FILE" ] || fail "compose file $LIVE_TIER_COMPOSE_FILE is missing"

rm -rf "$LIVE_TIER_ARTIFACT_ROOT"
mkdir -p "$LIVE_TIER_ARTIFACT_ROOT"

export_signer_placeholders "nsec1teamacceptance"

trap teardown EXIT
start_relays
wait_relays

printf 'team-acceptance-live: running the team acceptance walk\n'
set +e
MANIFEST_ACCEPTANCE_RELAYS="$LIVE_TIER_RELAYS" \
	go test -mod=readonly -count=1 -tags=manifest_acceptance \
	-timeout="$test_timeout" -run='^TestLiveTeamConfigurationSurvivesRealRelays$' -v \
	./test/acceptance/team 2>&1 | tee "$LIVE_TIER_ARTIFACT_ROOT/test.log"
status="${PIPESTATUS[0]}"
set -e

if [ "$status" -ne 0 ]; then
	fail "the team acceptance walk failed; evidence is retained under $LIVE_TIER_ARTIFACT_ROOT"
fi

# A skip is not a pass, and neither is a run that executed nothing. The Go test
# skips without relays, and this script has just supplied them, so a skip here
# means the harness did not see them; zero executed tests means the -run filter
# or build tag selected nothing.
assert_tests_ran "$LIVE_TIER_ARTIFACT_ROOT/test.log"
assert_no_skip "$LIVE_TIER_ARTIFACT_ROOT/test.log"

printf 'team-acceptance-live: passed; evidence retained under %s\n' "$LIVE_TIER_ARTIFACT_ROOT"
