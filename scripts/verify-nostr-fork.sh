#!/usr/bin/env bash
# Verify that third_party/fiatjaf.com/nostr is byte-for-byte the pinned upstream
# release plus exactly the one patch we carry (docs/designs/gonostr-subscription-race.patch).
#
# This is the integrity gate for the vendored fork. It answers, mechanically:
# "does this fork contain anything beyond the change we think it does?"
#
# See docs/designs/gonostr-subscription-race.md for why the fork exists and the
# criteria for retiring it.
set -euo pipefail

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
FORK="$REPO/third_party/fiatjaf.com/nostr"
PATCH="$REPO/docs/designs/gonostr-subscription-race.patch"

[ -d "$FORK" ]  || { echo "FAIL: fork missing at $FORK"; exit 1; }
[ -f "$PATCH" ] || { echo "FAIL: patch missing at $PATCH"; exit 1; }

# The version we forked from is the one still named in the require block.
VERSION="$(awk '$1=="fiatjaf.com/nostr" {print $2; exit}' "$REPO/go.mod")"
[ -n "$VERSION" ] || { echo "FAIL: no fiatjaf.com/nostr require line in go.mod"; exit 1; }
echo "fork base version: $VERSION"

# Get a pristine copy of that exact version, downloading only if the module
# cache does not already have it (the replace means builds never fetch it).
PRISTINE="$(go env GOMODCACHE)/fiatjaf.com/nostr@${VERSION}"
if [ ! -d "$PRISTINE" ]; then
  echo "fetching pristine $VERSION into the module cache..."
  scratch="$(mktemp -d)"
  trap 'rm -rf "$scratch"' EXIT
  ( cd "$scratch" && go mod init forkverify >/dev/null 2>&1 && \
    GOFLAGS=-mod=mod go get "fiatjaf.com/nostr@${VERSION}" >/dev/null 2>&1 )
fi
[ -d "$PRISTINE" ] || { echo "FAIL: could not obtain pristine $VERSION"; exit 1; }

# Reconstruct what the fork is supposed to be: pristine + our patch.
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/expected"
cp -R "$PRISTINE"/ "$work/expected"/
chmod -R u+w "$work/expected"
( cd "$work/expected" && patch -p1 --silent --no-backup-if-mismatch < "$PATCH" ) \
  || { echo "FAIL: patch does not apply to pristine $VERSION"; exit 1; }

if diff -r "$work/expected" "$FORK" > "$work/delta" 2>&1; then
  echo "PASS: fork == upstream $VERSION + gonostr-subscription-race.patch (nothing else)"
  exit 0
fi

echo "FAIL: fork differs from upstream + our patch:"
cat "$work/delta"
exit 1
