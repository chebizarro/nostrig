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

TIER="compat-live"
LIVE_TIER_REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$LIVE_TIER_REPO_ROOT"
# shellcheck source=scripts/lib/live-tier.sh
. "$LIVE_TIER_REPO_ROOT/scripts/lib/live-tier.sh"

LIVE_TIER_COMPOSE_FILE="${MANIFEST_COMPAT_LIVE_COMPOSE_FILE:-$LIVE_TIER_REPO_ROOT/test/acceptance/compose.yaml}"
LIVE_TIER_ARTIFACT_ROOT="${MANIFEST_COMPAT_LIVE_ARTIFACT_ROOT:-$LIVE_TIER_REPO_ROOT/build/compat-live}"
LIVE_TIER_PROJECT="bd-compat-live-$$"
binary="${MANIFEST_COMPAT_BD_BINARY:-$LIVE_TIER_REPO_ROOT/bin/bd}"
test_timeout="${MANIFEST_COMPAT_LIVE_TIMEOUT:-20m}"

require_docker
[ -x "$binary" ] || fail "$binary is missing or not executable; run make build first"
[ -f "$LIVE_TIER_COMPOSE_FILE" ] || fail "compose file $LIVE_TIER_COMPOSE_FILE is missing"

rm -rf "$LIVE_TIER_ARTIFACT_ROOT"
mkdir -p "$LIVE_TIER_ARTIFACT_ROOT"

export_signer_placeholders "nsec1compatlive"

trap teardown EXIT
start_relays
wait_relays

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
# update_flag is intentionally either empty or a single word-splitting-safe flag.
# shellcheck disable=SC2086
MANIFEST_COMPAT_BD_BINARY="$binary" \
	MANIFEST_COMPAT_LIVE_RELAYS="$LIVE_TIER_RELAYS" \
	MANIFEST_COMPAT_LIVE_ARTIFACTS="$LIVE_TIER_ARTIFACT_ROOT" \
	go test -mod=readonly -count=1 -tags=manifest_compat_live \
	-timeout="$test_timeout" -run='^TestBDCompatibilityLiveCorpus$' -v \
	./test/compat/beads ${update_flag:+$update_flag} 2>&1 | tee "$LIVE_TIER_ARTIFACT_ROOT/test.log"
status="${PIPESTATUS[0]}"
set -e

if [ "$status" -ne 0 ]; then
	fail "the live corpus failed; evidence is retained under $LIVE_TIER_ARTIFACT_ROOT"
fi

# A skip is not a pass, and neither is a run that executed nothing. The compat
# corpus skips without relays, and this script has just supplied them, so a skip
# here means the harness did not see them; zero executed tests means the -run
# filter or build tag selected nothing.
assert_tests_ran "$LIVE_TIER_ARTIFACT_ROOT/test.log"
assert_no_skip "$LIVE_TIER_ARTIFACT_ROOT/test.log"

printf 'compat-live: passed; evidence retained under %s\n' "$LIVE_TIER_ARTIFACT_ROOT"
