#!/usr/bin/env bash
# Verify that third_party/fiatjaf.com/nostr is byte-for-byte the pinned upstream
# release plus exactly the patches registered below.
#
# This is the integrity gate for the vendored fork. It answers, mechanically:
# "does this fork contain anything beyond the change we think it does?"
#
# See third_party/README.md for why each patch exists and its tracking issue.
set -euo pipefail

REPO="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
FORK="$REPO/third_party/fiatjaf.com/nostr"
PATCHES=(
  "$REPO/docs/designs/gonostr-subscription-race.patch"
  "$REPO/docs/designs/khatru-blossom-upload-x-tag.patch"
  "$REPO/docs/designs/khatru-blossom-upload-short-read.patch"
  "$REPO/docs/designs/khatru-blossom-report-body.patch"
  "$REPO/docs/designs/khatru-blossom-expiration-tag.patch"
  "$REPO/docs/designs/khatru-blossom-expiration-value.patch"
  "$REPO/docs/designs/khatru-blossom-client-defects.patch"
  "$REPO/docs/designs/khatru-blossom-auth-lifetime.patch"
  "$REPO/docs/designs/khatru-blossom-http-unification.patch"
  "$REPO/docs/designs/gonostr-reconnect-cursor.patch"
  "$REPO/docs/designs/nip44-extended-length-padding.patch"
  "$REPO/docs/designs/khatru-blossom-vendor-compile.patch"
  "$REPO/docs/designs/nip46-startup-deadline.patch"
)

[ -d "$FORK" ] || { echo "FAIL: fork missing at $FORK"; exit 1; }
for patch_file in "${PATCHES[@]}"; do
  [ -f "$patch_file" ] || { echo "FAIL: patch missing at $patch_file"; exit 1; }
done

# The fork base is independent of the module graph's selected version.
VERSION="$(awk -F '`' '/^\| Forked at \|/ {print $2; exit}' "$REPO/third_party/README.md")"
[ -n "$VERSION" ] || { echo "FAIL: no documented fork base version"; exit 1; }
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

# Reconstruct what the fork is supposed to be: pristine + registered patches.
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/expected"
# "$PRISTINE"/. copies the contents on both BSD and GNU cp. With a bare trailing
# slash GNU cp nests the directory instead, and every patch then finds no files.
cp -R "$PRISTINE"/. "$work/expected"/
chmod -R u+w "$work/expected"
for patch_file in "${PATCHES[@]}"; do
  ( cd "$work/expected" && patch -p1 --silent --no-backup-if-mismatch < "$patch_file" ) \
    || { echo "FAIL: patch does not apply: $patch_file"; exit 1; }
done

# `libsecp256k1` and `go-nostr` are listed in the fork's own .gitignore, so they
# are absent from every fresh clone, worktree and CI checkout while being present
# in the pristine upstream module. Comparing them would make this gate pass only
# on a machine that happens to carry the untracked leftovers.
if diff -r "$work/expected" "$FORK" \
  --exclude='go.mod' \
  --exclude='libsecp256k1' \
  --exclude='go-nostr' > "$work/delta" 2>&1; then
  echo "PASS: fork == upstream $VERSION + registered patches (nothing else)"
  exit 0
fi

echo "FAIL: fork differs from upstream + registered patches:"
cat "$work/delta"
exit 1
