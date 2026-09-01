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

## bd compatibility gate

`make compat` is the hermetic compatibility gate. It builds the binaries, then
runs the whole `cmd/bd` suite — which contains the in-process workflow corpus
and the catalog coverage gate — followed by the corpus package with the process
tier pointed at the freshly built `bin/bd`:

```sh
make compat            # hermetic corpus, catalog coverage gate, process tier
make compat-coverage   # writes build/compat-coverage.txt
```

The corpus lives in [`test/compat/beads`](../test/compat/beads/README.md). Two
tiers run here:

* **hermetic** — in process against the real command tree, with an isolated
  workspace, a seeded deterministic index, and dry-run mutation requests;
* **process** — the built `bin/bd` as a real operating-system process,
  certifying argv, working directory, the child environment, piped stdin,
  separate stdout and stderr, and exit status. It is selected by
  `MANIFEST_COMPAT_BD_BINARY`, which `make compat` sets. Running `go test ./...` without
  it skips the tier with a message; `MANIFEST_COMPAT_REQUIRE_PROCESS=1` turns a
  missing binary into a failure so a broken build step cannot look green.

`make compat` never invokes Docker and never passes `-update`. The relay-backed
live tier is not landed yet (`nostrig-9h7`); nothing reports a skipped live tier
as passed.

### Refreshing fixtures

Golden refresh is deliberate and local-only:

```sh
make compat-update
```

It refuses when `CI` is set, both in the target and in the tests themselves: a
job that can rewrite the expectations it verifies proves nothing. A refresh also
fails if any golden is left referenced by no scenario.

### Failure artifacts

A failing scenario writes captured streams and sanitized invocation metadata to
`$MANIFEST_COMPAT_ARTIFACT_DIR`, defaulting to `build/compat-failures/`.
Secret-bearing environment values are redacted in the record while still being
applied to the command, so the artifacts are safe to attach to a build. CI
uploads them on failure and uploads `build/compat-coverage.txt` on every run.

### Compatibility testing is not distribution approval

Passing `make compat` says the `bd` shell behaves as its contract describes. It
says nothing about permission to ship a binary under that name, which is gated
separately and fail-closed by `bd-name-review-gate`; see
[`bd` naming gate](#bd-naming-gate) above. Current functional status is recorded
in [`docs/acceptance/phase1-beads-parity.md`](acceptance/phase1-beads-parity.md).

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
