#!/bin/sh
set -eu

repo_root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$repo_root"

command -v docker >/dev/null
command -v jq >/dev/null

jq -e '
  .jsonrpc == "2.0" and
  .method == "service/create" and
  .params.name == "manifest" and
  .params.repo_url == "https://git.sharegap.net/cascadia/nostrig" and
  .params.runtime_type == "compose"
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

grep -Fq 'Environment=MANIFEST_ACL_FILE=%d/manifest_acl' deploy/systemd/manifest-serve@.service
grep -Fq 'LoadCredential=manifest_acl:/etc/manifest/%i.acl.json' deploy/systemd/manifest-serve@.service
grep -Fq 'Deprecated compatibility unit' deploy/systemd/nostrig-serve@.service

printf '%s\n' 'deployment manifests: valid'
