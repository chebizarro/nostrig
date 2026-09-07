# `@manifest/sdk` — TypeScript client for the Manifest Collaboration API v1

The reference TypeScript client for third-party integrations.

## Audience: non-browser Node integrations only

**The Manifest web client does not use this package and must never use it.**

The web client is a certified Nostr peer: it reads relays and signs events
directly, and every capability this API exposes is reachable there without a
server. A browser bundle depending on this package would be a second, weaker
path to data the peer already has, and would violate the Nostr-first directive
(`docs/designs/nostrig-linear-beads-replacement-plan.md` §11–§12).

This package exists for the genuinely different case: a Node integration —
a bot, a sync job, a CI step — that is not a Nostr peer and wants a typed
client instead of hand-rolled HTTP.

## Not a Manifest authority path

This SDK is a **convenience wrapper**. It is not, and must never become, a way
to change Manifest state. Every mutation flows through the coordinator as a
caller-signed Nostr event.

The write flow is two steps and that shape is the point:

1. `prepareMutation` returns an **unsigned** event.
2. You sign it with a key this package never sees.
3. `submitSignedMutation` forwards those exact bytes.

There is no one-call write, because a one-call write would mean something other
than the caller authored the change.

## Zero runtime dependencies

Not a Nostr library, not an HTTP client. Signing is a function you supply, and
the transport is the platform's own `fetch`. Choosing a Nostr library would be
choosing a signer on your behalf, and a signature may come from a local key, a
NIP-46 bunker, a hardware device, or your own broker.

```ts
import { Client, type Signer } from '@manifest/sdk'

const signer: Signer = async (event) => myBunker.sign(event) // your keystore

const api = new Client({
  endpoint: 'https://api.example/graphql',
  credential: {
    signer,
    installationGrantEventId: '<installation grant event id>',
    installation: { repository: '<coordinate>', profiles: ['task:read'] },
  },
})

const tasks = await api.tasks({ repository: '<coordinate>', limit: 25 })
```

## Two different refusals

| Error | Means | Fix |
|---|---|---|
| `ScopeError` | your installation does not admit this method | widen the installed scope profiles |
| `UnservedMethodError` | your installation admits it; this API exposes no way to reach it | a wider profile would not help |

Keeping them apart matters: widening a scope profile would never fix the second.

**As of `nostrig-rvzz` the second category is empty for every v1 scope profile**,
and both SDKs assert it. The class remains as the guard for the next time.

`ScopeError`'s message is **byte-identical** to the coordinator's own refusal.
That is checked, not intended — see below.

## Rate limits are typed, and this SDK does not retry

A `RATE_LIMITED` response becomes a `RateLimitError` carrying
`retryAfterSeconds`, parsed out of the service's exact wording. Retrying is your
decision:

- a silent retry hides latency, so you would tune timeouts against a number that
  has nothing to do with the service;
- a silent retry amplifies overload, which is what turns a busy service into an
  unavailable one.

## How this package is kept honest

The correctness of a second-language client is not obvious, so none of it is
taken on trust. Four gates, and the first three need **no Node at all**:

| Property | Gate |
|---|---|
| `src/contract.gen.ts` is generated from the current published contract | `go test ./sdk/ts/manifest/...` |
| `contract/*.json` match the published `docs/api/v1` artifacts | `go test ./sdk/ts/manifest/...` |
| No source imports anything outside this package | `go test ./sdk/ts/manifest/...` |
| Every certified fact is reproduced exactly | `make sdk-ts-test` |

The generator is Go on purpose: a contract change made by somebody with no Node
installed still fails the ordinary Go gate if this client was not regenerated.

The fourth gate is the certification. `test/sdkcontract` emits a frozen corpus —
generated from the **coordinator**, never from either SDK — carrying the scope
table, the exact refusal wording over every non-empty profile subset, the error
codes, the NIP-98 constants, the rate-limit wording, method reachability, and
the GraphQL documents. This package reads that corpus **in place** and must
reproduce all of it. Both SDKs are held to the same artifact, which is what
makes "the two SDKs share a contract" a checked statement.

Registered as a certified contract in
[`docs/acceptance/phase3-cross-language-convergence.md`](../../../docs/acceptance/phase3-cross-language-convergence.md).

## Examples

One per scope profile, under `examples/`. Each is **run** by the test suite
against a hermetic stand-in, because a program that compiles and throws on its
first call is not an example of anything.

```
node --experimental-strip-types examples/tasks.ts --repository <coord> --grant <event-id>
```

## Regenerating

```
make api-schema          # refresh docs/api/v1 from the service
make sdk-ts-contract     # refresh contract/ and src/contract.gen.ts
make sdk-contract-corpus # refresh the certified corpus both SDKs are held to
make sdk-ts-test         # re-certify this client against it
```
