# Reproducible builds

Manifest requires Go **1.25.12**. The root module declares Go 1.25 and pins the
recommended toolchain with `toolchain go1.25.12`; the Docker builder uses the
same patch release. All module versions and checksums are committed.

## Cascadia Go dependency

Manifest uses the public module
`git.sharegap.net/cascadia/cascadia-go v1.2.1`. Standard Go commands fetch it
anonymously through the public module proxy (or directly as a fallback). No
ShareGap credentials, `GOPRIVATE`, or netrc configuration is needed.

## Quality gates

From a clean checkout:

```sh
go test ./...
go vet ./...
go test -race ./...
docker build --pull -t manifest:local .
```

The equivalent pinned-toolchain targets are:

```sh
make check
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
