# bd compatibility live relay tier

The live tier runs the built `bd` binary against real relay infrastructure. It
is the only tier where a `bd` command crosses a network boundary, reaches a
real coordinator, and reads back state that a relay actually stored.

It exists because the hermetic and process tiers cannot see a whole class of
defect. Both run against a seeded local index, and every mutation they exercise
is a dry run, so a request that is well-formed locally but refused by a real
coordinator passes them both. Every gap listed under *Known blockers* below was
found by standing this tier up, not by reasoning about the code.

No result here claims byte or wire compatibility with upstream bd 1.0.3. No
upstream binary is executed.

## Running it

```sh
make compat-live
```

That is the whole contract. The target builds the binaries, starts three
disposable relay containers, runs the tagged corpus, and removes the containers
and their volumes on exit — including when it fails.

It is outside `check`, `test-full`, `compat`, and every release prerequisite. It
needs Docker and takes minutes, so it runs on demand and nightly rather than on
every change.

### Prerequisites

| Requirement | Checked by |
|---|---|
| `docker` on `PATH` and a reachable daemon | `scripts/run-bd-compat-live.sh` |
| `docker compose` v2 | `scripts/run-bd-compat-live.sh` |
| A built, executable `bin/bd` | `make compat-live` depends on `test-binaries` |
| Three loopback relays on ports 17001–17003 | the script waits, then fails |
| At least one committed `TierLive` scenario | `TestBDCompatibilityLiveCorpus` |

**It fails rather than skips.** Every one of those is a hard failure. A live
tier that skipped when its prerequisites were missing would report success for
a run that certified nothing, which is the specific outcome this tier exists to
prevent. There is no `t.Skip` anywhere in the tagged adapter.

## What one run does

1. Generates ephemeral `coordinator` and `operator` actors. Keys are generated
   per run and never reused.
2. Publishes an owner-signed kind-30617 repository announcement for the source
   and destination repositories. Without it every mutation is refused
   `repo_unresolved`, which reads as a `bd` failure rather than as missing
   infrastructure.
3. Publishes an owner-signed kind-30910 policy naming the coordinator as the
   single coordination epoch authority.
4. Starts one `taskfabric.Serve` authorized for both repositories, with
   dual-write enabled. Dual-write is not optional here: without it the
   coordinator publishes only the legacy compatibility projection and never the
   V3 operations `bd`'s local index materializes, so every read would come back
   empty and a scenario would certify a mutation nobody could observe.
5. Runs each `TierLive` scenario through the ordinary `Runner` and
   `ProcessExecutor`. Scenario semantics, normalization, and comparison are the
   same code that compares a hermetic scenario.
6. Writes redacted diagnostics for every scenario, passing or failing.

## Runtime values in a manifest

A live run's coordinator public key, policy coordinate, policy event ID, and
both repository addresses are generated per run, and `bd` accepts the first
three only as flags. A committed manifest cannot hold any of them, so it
references them from a closed vocabulary:

| Placeholder | Expands to |
|---|---|
| `{{recipient}}` | the coordinator public key |
| `{{policy}}` | the repository policy coordinate |
| `{{policy_event_id}}` | the immutable policy revision identifier |
| `{{repo.source}}` | the source repository address |
| `{{repo.destination}}` | the destination repository address |

The set is closed and contains no secret-bearing value. A signing key reaches a
command through the process environment and never through a manifest, so no
placeholder can expand to one. A reference outside the live tier is rejected at
load: there would be nothing to resolve it against, and the literal text would
otherwise reach `bd` as a flag value.

## Backend control steps

A live workflow needs state that no `bd` invocation establishes. A scenario
expresses that with a control step rather than a shell command:

- `workspace-create` initializes one named workspace — a strict
  `.manifest/workspace.json` and a migrated index — through the product's own
  workspace initialization.
- `sync` runs the existing verified refresh until coverage is complete and
  gap-free, using exactly the production completeness test.

A control step declares no catalog coverage: it runs no command, so it can
certify none. The schema refuses one that tries.

**Completeness is not a propagation proof.** A refresh against a relay that is
not listening currently reports complete coverage over zero events
(`nostrig-no7`), so this tier proves relay liveness separately, by requiring an
accepted signed publication before anything syncs.

## Evidence

Everything is retained under `build/compat-live/`, uploaded by CI with
`if: always()`:

| Artifact | Contents |
|---|---|
| `test.log` | the full Go test output |
| `compose-logs.txt` | relay container logs |
| `<scenario>-diagnostics.json` | service state, relay set, actor public keys, journal and outbox counts |
| `<scenario>/NN-<step>.{json,stdout,stderr}` | per-step captures, on failure |
| `commands.json`, `outbox.json`, `materializer.json` | durable coordinator evidence |

### Redaction

The working directory is created with `umask 077` and every artifact is written
`0600`. Redaction is applied when the snapshot is written, not left to the
caller, because the caller is a failing test:

- any environment value whose name contains `SECRET`, `NSEC`, `PRIVATE`,
  `PRIVKEY`, `PASSWORD`, `TOKEN`, `KEY`, or `BUNKER` becomes `[redacted]`;
- any value that *looks* like key material is redacted whatever its name;
- non-loopback relay URLs are reduced to their scheme;
- the encoded snapshot is re-scanned, and the write is **refused** if key
  material survives. A partially redacted artifact would be worse than none,
  because it would look reviewed.

Diagnostics record state, counts, and identifiers only — never request bodies,
event content, or signed payloads.

## Refreshing goldens

```sh
go test -tags=manifest_compat_live -run='^TestBDCompatibilityLiveCorpus$' \
  ./test/compat/beads -update-live
```

Local only. It is guarded by the same `EnsureUpdateAllowed` check as the
hermetic corpus and refuses to run when `CI` is set. `make compat-live` never
passes it: a job that could rewrite the expectations it verifies would prove
nothing.

Live output carries genuinely per-run values. Pin only what is stable, and
prefer dropping a step to mass-normalizing it — `bd --json list` embeds a full
coverage record per relay and stream, and normalizing all of it away would
leave an assertion that no longer says anything. No normalization may remove
diagnostics, task content, or dependency relationships.

## Triage

Classify a failure before changing anything:

| Symptom | Likely class |
|---|---|
| A relay container never accepts a connection | infrastructure; re-run |
| `repo_unresolved` | the announcement was not published or did not propagate |
| A read returns nothing after a complete sync | propagation, or dual-write is off |
| A step's stdout drifts by one field | reviewed contract drift; refresh the golden deliberately |
| A `bd` command is refused by the coordinator | product gap; file a bead |

A product gap is filed as its own bead and is never absorbed into the live
tier's own work item. Goldens change only for reviewed intent.

## Response timestamps

A wrapped response is not stamped after the command it answers. NIP-59 requires
a sender to randomize the seal and gift-wrap `created_at` into the past to
defeat timing correlation, and the implementation this service uses randomizes
by up to ten hours. A relay applies `since` to that outer timestamp, so any
`since` derived from the command's own time hides the answer to it.

Nothing may reintroduce such a filter: a caller that observes no response
cannot distinguish a refusal from a lost request, so it reports the one outcome
that helps least -- an ambiguous timeout whose documented remediation is to
retry something the coordinator will refuse identically. Correlation is proved
by the decrypted rumor's `e`/`correlation` tags, and `since` only bounds how
much history is scanned.

## Known blockers

The committed scenario, `live-relay-readback`, proves what works end to end
today: workspace initialization against live infrastructure, a verified refresh
reaching complete gap-free coverage against three real relays, and the built
binary reading that qualified index authoritatively across a real process
boundary.

The full round trip in the plan — create, dependency mutation, cycle refusal,
export, signed import into a fresh repository, and semantically equivalent
re-export — is **not** committed, because product gaps block it. Each was found
by this tier and filed separately; one is already fixed:

| Bead | Gap |
|---|---|
| ~~`nostrig-br5`~~ | **Fixed** in `8c16925`: `bd create` omitted `repo_addr` and `task_id`, so a real coordinator refused every create as `repo_unresolved`. |
| ~~`nostrig-n5h`~~ | **Fixed**: `bd import` waited out its timeout and reported an ambiguous outcome for a request the coordinator had definitively rejected. The coordinator does publish the refusal; the caller could not see it, because NIP-59 requires the gift wrap's `created_at` to be randomized into the past (up to ten hours here) and the response waiter asked relays for wraps `since` its own command. See *Response timestamps* above. |
| ~~`nostrig-qcb`~~ | **Fixed**: with dual-write enabled — the only configuration that emits the V3 operations `bd` reads — a plain `task/create` failed strict V2 shadow equivalence. V3 declared `created_by` and `updated_at` but carried neither, so the projection dropped them, and the legacy document was stamped with sub-second precision the protocol cannot represent. Both projections now agree, and a mismatch names the fields that differ. |
| `nostrig-no7` | A verified refresh against an unreachable relay reports complete coverage over zero events. |

When the open ones land, the remaining steps extend `live-relay-readback` (or replace
it with the full `live-relay-roundtrip`) and criteria 3 and 4 gain their
end-to-end `bd` proof. The seed fixture for the import step is already
committed at `test/compat/beads/inputs/live-roundtrip.jsonl`.
