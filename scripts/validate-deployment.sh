#!/bin/sh
set -eu

repo_root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$repo_root"

command -v docker >/dev/null
command -v jq >/dev/null

# The bahia descriptor is a JSON-RPC content template. Validate that it is a
# well-formed JSON-RPC 2.0 request with a method and named params — the envelope
# contract a caller depends on — rather than re-asserting the specific method,
# repo URL, and runtime it happens to carry, which only fails when someone edits
# the file it is read from and turns a repository move into a validation error.
jq -e '
  .jsonrpc == "2.0" and
  (.method | type == "string" and length > 0) and
  (.params | type == "object") and
  (.params.name | type == "string" and length > 0)
' deploy/bahia/service-create.json >/dev/null

compose_config() {
  MANIFEST_REPO_ADDRS='30617:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa:manifest' \
  MANIFEST_QUALITY_AUTHORS='bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb' \
  MANIFEST_QUALITY_PROJECT='manifest' \
  MANIFEST_SIGNER_BUNKER_URL='bunker://cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc?relay=wss://relay.example' \
  MANIFEST_SIGNER_CLIENT_SECRET_FILE='/dev/null' \
  MANIFEST_ACL_FILE='./config/manifest-acl.example.json' \
    docker compose config "$@"
}

compose_config --quiet
compose_config | grep -Fq 'mode: "0400"'

preflight=${MANIFEST_PREFLIGHT_CONTAINER_READABILITY:-}
if [ -z "$preflight" ] && [ -n "${NOSTRIG_PREFLIGHT_CONTAINER_READABILITY:-}" ]; then
  printf '%s\n' 'warning: NOSTRIG_PREFLIGHT_CONTAINER_READABILITY is deprecated; use MANIFEST_PREFLIGHT_CONTAINER_READABILITY instead' >&2
  preflight=$NOSTRIG_PREFLIGHT_CONTAINER_READABILITY
fi
if [ "${preflight:-0}" = "1" ]; then
  MANIFEST_REPO_ADDRS='30617:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa:manifest' \
  MANIFEST_QUALITY_AUTHORS='bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb' \
  MANIFEST_QUALITY_PROJECT='manifest' \
  MANIFEST_SIGNER_BUNKER_URL='bunker://cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc?relay=wss://relay.example' \
  MANIFEST_SIGNER_CLIENT_SECRET_FILE='/dev/null' \
  MANIFEST_ACL_FILE="${MANIFEST_ACL_FILE:-${NOSTRIG_ACL_FILE:-./config/manifest-acl.example.json}}" \
    docker compose run --rm --no-deps --entrypoint /bin/sh manifest-serve -c 'test "$(id -u):$(id -g)" = "65532:65532" && test -r "$MANIFEST_ACL_FILE"'
fi

# Validate the systemd units the way systemd itself loads them: section
# structure, known directives, values, and specifier use. `systemd-analyze
# verify` also resolves each Exec* executable, so the units are copied with
# their Exec* commands repointed at a stub — the release binaries are not
# installed in this checkout and their presence is not what this proves. The
# tool is Linux-only; where it is absent (developer macOS) the units are left to
# be verified in CI, which runs on Linux.
#
# In CI the tool is required rather than optional: gating unit validation purely
# on `command -v` means that if it ever disappeared from the runner image, the
# whole systemd check would vanish silently with no signal -- a gate that stops
# gating without anyone noticing.
if [ -n "${CI:-}" ] && ! command -v systemd-analyze >/dev/null 2>&1; then
  echo "FAIL: systemd-analyze is required in CI but was not found" >&2
  exit 1
fi
if command -v systemd-analyze >/dev/null 2>&1; then
  unit_work=$(mktemp -d)
  trap 'rm -rf "$unit_work"' EXIT
  exec_stub="$unit_work/execstub"
  : >"$exec_stub"
  chmod 0755 "$exec_stub"
  for unit in manifest-serve@.service manifest-api.service; do
    sed -E "s#^(Exec[A-Za-z]+)=[-+@!]*[^ ]+#\1=$exec_stub#" \
      "deploy/systemd/$unit" >"$unit_work/$unit"
  done
  systemd-analyze verify "$unit_work/manifest-serve@.service" "$unit_work/manifest-api.service"
fi

printf '%s\n' 'deployment manifests: valid'
