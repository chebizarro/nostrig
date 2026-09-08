#!/usr/bin/env bash
# Load-test the race window that third_party/fiatjaf.com/nostr exists to close.
#
#   ./scripts/race-load-test.sh [COUNT]        # default 50; expects zero races
#   ./scripts/race-load-test.sh --prove-necessary
#
# The second mode is the one to run *before deleting the fork*. It temporarily
# drops the replace directive and re-runs the deterministic canary against stock
# upstream. If that still races, the fork is still load-bearing. If it comes back
# clean, upstream has fixed it and the fork can be retired -- see the retirement
# criteria in docs/designs/gonostr-subscription-race.md.
set -euo pipefail

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$REPO"

RACEFLAGS=(-race -gcflags=all=-d=checkptr=0)
CANARY='TestFetchKeepsThePartialDeliveryOfAStreamThatDied'

if [ "${1:-}" = "--prove-necessary" ]; then
  grep -q 'replace fiatjaf.com/nostr' go.mod \
    || { echo "no replace directive in go.mod -- fork already absent"; exit 1; }

  backup="$(mktemp)"; cp go.mod "$backup"
  restore() { cp "$backup" go.mod; rm -f "$backup"; echo "-- replace directive restored"; }
  trap restore EXIT

  echo "== dropping the fork and re-running the canary against stock upstream =="
  go mod edit -dropreplace fiatjaf.com/nostr
  if go test -mod=mod "${RACEFLAGS[@]}" -run "$CANARY" -count=5 ./internal/nostr/ >/tmp/pn.$$ 2>&1; then
    echo "CLEAN against stock upstream -- the fork may no longer be necessary."
    echo "Confirm against the retirement criteria before removing it."
    rm -f /tmp/pn.$$; exit 0
  fi
  if grep -q 'WARNING: DATA RACE' /tmp/pn.$$; then
    echo "STILL RACES against stock upstream -- the fork is still load-bearing. Keep it."
    grep -A4 'WARNING: DATA RACE' /tmp/pn.$$ | head -8
    rm -f /tmp/pn.$$; exit 0
  fi
  echo "canary failed for a reason other than a data race:"; cat /tmp/pn.$$; rm -f /tmp/pn.$$; exit 1
fi

COUNT="${1:-50}"
echo "== load test at -count=$COUNT with the fork in place; expecting zero races =="

fail=0
run() {
  local label="$1" pkg="$2" test="$3" n="$4"
  echo "-- $label (-count=$n)"
  if go test -mod=readonly "${RACEFLAGS[@]}" -timeout 120m -run "$test" -count="$n" "$pkg" 2>&1 | tee /tmp/rl.$$ | grep -E '^(ok|FAIL|---)' ; then :; fi
  if grep -q 'WARNING: DATA RACE' /tmp/rl.$$; then echo "   !! DATA RACE in $label"; fail=1; fi
  grep -q '^FAIL' /tmp/rl.$$ && { echo "   !! FAILED: $label"; fail=1; }
  rm -f /tmp/rl.$$
}

run "canary (deterministic)" ./internal/nostr/ "$CANARY" "$COUNT"
run "convergence" ./test/acceptance/replacement/convergence/... \
    'TestABrowserAndACLIQueueOfflineAndConvergeOnTheSameProjection' "$COUNT"
run "team subscription gaps" ./test/acceptance/team/... \
    'TestClientsRecoverSubscriptionGapsBeforeClaimingFreshness' "$COUNT"

[ "$fail" -eq 0 ] && echo "PASS: no races at -count=$COUNT" || { echo "FAIL"; exit 1; }
