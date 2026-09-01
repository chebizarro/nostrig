# Reproducible builds

Manifest requires Go **1.25.12**. The root module declares Go 1.25 and pins the
recommended toolchain with `toolchain go1.25.12`; the Docker builder uses the
same patch release. All module versions and checksums are committed.

## Cascadia Go dependency

Manifest uses the public module
`git.sharegap.net/cascadia/cascadia-go v1.2.1`. Standard Go commands fetch it
anonymously through the public module proxy (or directly as a fallback). No
ShareGap credentials, `GOPRIVATE`, or netrc configuration is needed.

## Binaries

`make build` produces three invocation names in `bin/`:

| Name | What it is |
|---|---|
| `manifest` | the native Manifest CLI |
| `nostrig` | a symlink to `manifest`, retained for compatibility; identical behavior |
| `bd` | the Beads compatibility shell (`cmd/bd`) |

`bd` is a translation and rendering shell over the same application services as
`manifest`; see `docs/designs/bd-compatibility-contract.md`.

```sh
make build          # all three names
make test-binaries  # build, then smoke-test each name dispatches
```

### `bd` naming gate

Building and testing `bd` is unrestricted. **Distributing** a binary under that
name is blocked on an unresolved naming/trademark review recorded in
`docs/legal/bd-binary-name-review.md`.

`make release-image` depends on `bd-name-review-gate`, which runs
`scripts/validate-bd-name-release.sh` and fails while the review says
`status: pending`. The gate fails closed: a missing document, a missing status
line, or an approval without a recorded reviewer all block release. Approving it
is a legal and product decision, not a build fix.

## Quality gates

From a clean checkout:

```sh
go test ./...
go vet ./...
go test -race -gcflags=all=-d=checkptr=0 ./...
docker build --pull -t manifest:local .
```

The `checkptr` flag is required because `fiatjaf.com/nostr`'s pinned optimized
serializer trips that check under `-race`; race instrumentation stays on.

The equivalent pinned-toolchain targets are:

```sh
make check
make test-binaries
make image
```

## SBOM and immutable digest

A release build requires Docker Buildx with an SBOM-capable BuildKit:

```sh
make release-image IMAGE_NAME=manifest:$(git rev-parse HEAD)
```

It writes:

- `build/manifest.oci.tar`: OCI image archive with BuildKit SBOM and provenance attestations;
- `build/image-metadata.json`: BuildKit build metadata;
- `build/image-digest.txt`: immutable OCI manifest digest.

CI runs the quality gates, creates these release artifacts, and uploads them
for retention. Base images, Go toolchain, Go modules, and CI actions are pinned.
