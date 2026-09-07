# Manifest Go SDK (reference implementation)

> ## ⚠️ NOT a Manifest-authority path
>
> **Every mutation flows through the coordinator** — a caller-signed Nostr event,
> NIP-59 gift-wrapped, authorized against signed grants through the registry, and
> folded by the materializer into a projection any relay-direct peer can rebuild
> for itself.
>
> **This SDK is a convenience wrapper for third-party integrations only, per the
> Nostr-first directive.** It changes no state. It holds no key. It signs no
> Manifest command. The Manifest web client does not use it, does not use this
> API, and must never depend on either: it is a first-class Nostr peer that reads
> relays and signs events directly.

A thin, typed Go client for the frozen **Manifest Collaboration API v1**.

## What it actually does

Three things, and nothing else worth a dependency:

1. **Builds the NIP-98 authorization header** binding one request's method, URL,
   body digest, and installation grant.
2. **Fails fast on scope**, locally, before a signature is spent or a byte is
   sent — using the coordinator's own wording.
3. **Classifies refusals** into typed Go errors, including the rate limit.

Everything it knows about the wire is **generated** from the published contract
under `docs/api/v1`. Nothing is hand-maintained, so nothing can quietly drift.

## Authority

**The coordinator is the only authority.** The client-side scope check is
advisory in exactly one direction: it can refuse a call the coordinator would
also refuse, and it can never admit one the coordinator would not. A local "yes"
means nothing until the coordinator agrees.

## Writes: prepare → *you* sign → submit

```go
prepared, err := client.PrepareMutation(ctx, repo, manifest.MethodTaskCreate, params)
// prepared.Data carries an UNSIGNED event.
// You sign it, with a key this package never sees.
_, err = client.SubmitSignedMutation(ctx, repo, manifest.MethodTaskCreate, token, signedBytes)
```

There is no one-call write, and there will not be one. A one-call write would
mean something other than the caller authored the change.

## The signer is yours

```go
type Signer func(ctx context.Context, event UnsignedEvent) (SignedEvent, error)
```

A function type, on purpose. A signature may come from a local key, a NIP-46
bunker, a hardware device, or an operator's broker — every one a different
dependency with different failure modes. This SDK does not choose for you and
never sees key material either way. It *does* verify that a signer returned the
event it was asked to sign.

## Rate limits are not retried for you

A `RATE_LIMITED` response becomes a `*RateLimitError` carrying `RetryAfter`. The
SDK does **not** retry, because:

- **A silent retry hides latency.** A call that took four seconds because it was
  refused twice looks like a call that took four seconds, and you would tune
  timeouts against a number that has nothing to do with the service.
- **A silent retry amplifies overload.** A rate limit is the service saying it
  has less capacity than you want. Answering that by resending, from every
  client at once, is how a busy service becomes an unavailable one.

The retry decision is yours; you alone know whether this work is worth waiting
for.

## Two different refusals

| Error | Means | Fix |
|---|---|---|
| `*ScopeError` | your installation does not admit this method | widen the installed scope profiles |
| `*UnservedMethodError` | your installation admits it; **this API exposes no way to reach it** | use a relay-direct client or the coordinator's ContextVM surface |

Keeping them apart matters: widening a scope profile would never fix the second.

**As of `nostrig-rvzz` the second category is EMPTY for every v1 scope profile.**
`TestEveryProfileMethodIsServedByThisAPI` asserts that, and it is a build gate:
if the coordinator ever adds a method to a profile without adding a Query field
for it, the SDK fails to test rather than shipping a client that authorizes and
finds nothing to call. That is exactly how the previous gap was found —
`notification:read` had no field at all, and `project:read` had none for
initiatives, health, rollups, or the roadmap.

The `*UnservedMethodError` type stays, because it is the guard for the next time.

## Usage

```go
client, err := manifest.New(manifest.Config{
    Endpoint: "https://api.example/graphql",
    Credential: manifest.Credential{
        Signer:                   mySigner,           // your keystore
        InstallationGrantEventID: installationGrantID, // revoking it revokes this
        Installation: manifest.Installation{
            Repository: repoCoordinate,
            Profiles:   []manifest.ScopeProfile{manifest.ScopeTaskRead},
        },
    },
})
response, err := client.Tasks(ctx, manifest.TasksInput{Repository: repoCoordinate})
```

## Examples

Runnable against any coordinator, including a local harness:

```bash
go run ./sdk/go/manifest/examples/tasks         --repository <coord> --grant <event-id>
go run ./sdk/go/manifest/examples/comments      --repository <coord> --grant <event-id> --task <task-id>
go run ./sdk/go/manifest/examples/notifications --repository <coord> --grant <event-id>
```

Each has a test that **runs** it against a hermetic stand-in, because a program
that compiles and panics on its first call is not an example of anything.

## Contract drift

`contract_gen.go` is generated from `contract/*.json`, which are copies of
`docs/api/v1/*.json`. Three tests hold the chain together:

- `TestGeneratedContractMatchesThePublishedManifest` — the generated Go matches
  the embedded contract.
- `TestEmbeddedContractMatchesThePublishedArtifacts` — the embedded copy matches
  what the service publishes.
- `TestSDKWasGeneratedAgainstThisBuildsContract` (service side) — the SDK's
  schema ID is this build's.

Refresh with:

```bash
make api-schema    # regenerate docs/api/v1 from the service
make sdk-contract  # copy into the SDK and regenerate contract_gen.go
```

## Publishable on its own

This package imports **nothing** from the service's `internal/` packages and
nothing outside its own subtree — enforced by `TestSDKDependsOnNothingInternal`.
Adding a `go.mod` beside it makes it a standalone module without moving a file.

The two things it necessarily duplicates — the scope-profile table and the exact
refusal wording — are proven byte-identical to the coordinator's by
`test/sdkcontract`. Duplication that is merely intended drifts; duplication that
is tested does not.

## TypeScript SDK

Deliberately **not** built. See `docs/designs/api-ecosystem-rollout.md` §4.
