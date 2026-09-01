#!/usr/bin/env bash
# Release gate for the `bd` compatibility binary name.
#
# Distributing a binary called `bd` is a naming/trademark question that
# engineering cannot settle by building it successfully. This script reads the
# machine-checkable `status:` field from the review document and fails release
# packaging until a responsible reviewer records an approval.
#
# It deliberately does NOT block `make build`, `make check`, or CI: the source
# tree may be built and tested while review is pending.
set -euo pipefail

DOC="${1:-docs/legal/bd-binary-name-review.md}"

if [ ! -f "$DOC" ]; then
  echo "bd naming review document not found: $DOC" >&2
  echo "Release packaging is blocked until the review exists and is approved." >&2
  exit 1
fi

# The status line is the single authoritative field. Anything other than
# 'approved' blocks, including a missing or malformed line, so an accidental
# edit fails closed rather than silently permitting a release.
status="$(sed -n 's/^status:[[:space:]]*\([a-z_-]*\)[[:space:]]*$/\1/p' "$DOC" | head -n 1)"

if [ -z "$status" ]; then
  echo "bd naming review $DOC has no machine-readable 'status:' line" >&2
  exit 1
fi

case "$status" in
  approved)
    reviewer="$(sed -n 's/^reviewer:[[:space:]]*\(.*\)$/\1/p' "$DOC" | head -n 1)"
    decided="$(sed -n 's/^decided_on:[[:space:]]*\(.*\)$/\1/p' "$DOC" | head -n 1)"
    if [ -z "$reviewer" ] || [ "$reviewer" = "TBD" ] || [ -z "$decided" ] || [ "$decided" = "TBD" ]; then
      echo "bd naming review is marked approved but has no recorded reviewer and decision date" >&2
      echo "An approval without attribution is not an approval." >&2
      exit 1
    fi
    echo "bd naming review approved by ${reviewer} on ${decided}"
    ;;
  pending)
    echo "bd naming/trademark review is still pending in $DOC" >&2
    echo "Release packaging is blocked. Local builds and CI remain available." >&2
    exit 1
    ;;
  *)
    echo "bd naming review status '$status' is not an approval" >&2
    exit 1
    ;;
esac
