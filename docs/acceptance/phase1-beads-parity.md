# Phase 1 Beads parity — acceptance evidence

**Status: DECLARED — Beads functional parity.**

All ten Phase 1 acceptance criteria pass with cited executable evidence. The
last two — interchange round-trip and dependency cycle prevention — are proved
end to end through the `bd` binary against three real relays and a real
coordinator, not at the package level alone. Nothing in this document declares a
criterion "passed by design": a criterion either names the test that proves it
or names the bead that blocks it. The open defects that remain are named in §2
with the reason each is post-declaration hardening rather than a parity
blocker.

| Field | Value |
|---|---|
| Certified on | 2026-09-01 |
| Workstream | `nostrig-bbt` (Compatibility acceptance), Phase 1 epic `nostrig-2cy` |
| Evidence commits | `1b39bf0` (harness), `26a26ce` (hermetic corpus and coverage gate), `249dd6d`/`eed560d`/`8c16925` (offline mutation queue, criterion 9), `e8f4cab`/`79d0bf0` (live-acceptance harness and corpus control steps), `8e77e7a` (live relay tier and `compat-live`), `b00ccc4` (`nostrig-n5h`), `86a87a2` (`nostrig-qcb`), `9f89be2` (live round trip, criteria 3 and 4), `06902bd` (`nostrig-kjq`: comments live), working tree (`nostrig-m3x`: restart recovery live, this report) |
| Catalog revision | `internal/bdcompat/catalog_specs.go` at `845b97a`, 59 rows: 47 served, 12 stubs |
| Toolchain | `GO_TOOLCHAIN=go1.25.12` (`Makefile`); local certification run on go1.26.2 darwin/arm64 |
| Reproduce | `make compat`, `make test`, `make acceptance-contract`, `make compat-live` (Docker; both live scenarios) |

---

## 1. Criterion ledger

Each row names the proving evidence or the bead that blocks it.

### 1.1 The frozen Beads inventory has no unsupported critical workflow — **PASS**

The inventory is `docs/investigations/nostrig-vs-linear-beads-2026-08-29.md`; the
frozen disposition of every command is `internal/bdcompat/catalog_specs.go`.

* Every one of the 47 served catalog rows is exercised by at least one scenario —
  `TestBDCompatibilityCatalogCoverage` (`cmd/bd/compat_catalog_test.go`). The gate
  is catalog-derived, so a new row with no scenario fails it; that failure mode is
  itself proved against a synthetic row by
  `TestCoverageGateFailsForAnUncoveredCatalogRow`.
* A scenario cannot claim a command it did not run: each step's argv is resolved
  through the real Cobra tree and compared with its coverage declaration
  (`resolveStepCommand`), and command groups are rejected
  (`TestCoverageDeclarationsNameLeavesOnly`).
* Every catalog row is reachable and every reachable command is cataloged —
  `TestCatalogAndRegistrationAgreeExactly`, `TestNoRequiredCommandFallsThroughToCobra`
  (`cmd/bd/contract_test.go`).
* All 12 stubs fail deterministically in text and JSON from a poisoned workspace —
  `TestEveryCatalogedStubFailsIdenticallyFromAPoisonedWorkspace`.

Coverage record: `build/compat-coverage.txt` (`make compat-coverage`), retained per
CI run.

> `find-duplicates` is served and usable: an unset `--threshold-ppm` applies the
> documented default and the command runs to completion (`nostrig-mbx`, fixed).
> The corpus tasks are lexically distinct, so its scored candidate set is
> legitimately empty; real pair scoring is proved by
> `TestFindDuplicatesDefaultsItsThresholdAndReportsPairs`.

### 1.2 Golden CLI tests cover text, JSON, exit code, config, and error behavior — **PASS**

* Workflow corpus: 13 scenarios, 82 steps, 88 goldens under
  `test/compat/beads/`, run in process by `TestBDCompatibilityCorpus`
  (`cmd/bd/compat_corpus_test.go`) and as a real process by
  `TestBDCompatibilityProcessCorpus` (`test/compat/beads/process_test.go`).
* Text, JSON, JSONL, stderr, and non-zero exits are all pinned: text
  (`solo-lifecycle/show-text`), JSON envelope (`solo-lifecycle/show-json`), JSONL
  (`interchange-roundtrip/export`), stderr-only diagnostics (`stub-matrix/*`),
  exit 2/4/7/8/9 (`missing-workspace`, `formula-molecule/mol-show-missing`,
  `offline-local`, `hygiene-preflight/stale`, `stub-matrix`).
* Configuration discovery: `missing-workspace` (no configuration),
  `workspace-bootstrap` (`.beads` hint root), `stub-matrix` and
  `process-stub-matrix` (corrupt `.manifest/workspace.json`), plus
  `cmd/bd/config_test.go` for environment precedence and deprecated aliases.
* Per-command unit fixtures remain in `cmd/bd/testdata/invocations` and are
  untouched by this workstream.
* Comparison is honest by construction: normalization is a closed set of five
  narrowly-scoped kinds, undeclared volatility fails
  (`TestUndeclaredVolatilityFailsUntilItIsDeclared`), CI can never refresh a
  golden (`TestGoldenRefreshIsRefusedInCI`, plus the `compat-update` guard), and
  orphaned goldens are rejected (`TestNoGoldenIsOrphaned`).
* The process tier proves the operating-system boundary changes nothing:
  `TestProcessTierMatchesTheInProcessTier` requires the process and in-process
  goldens for `show`, `export` (both streams), and `dolt --json` to be
  byte-identical.

### 1.3 JSONL round-trips issues, dependencies, labels, comments, memories, and import batches without material loss — **PASS**

* End to end through `bd`, over real relays: `live-relay-roundtrip`
  (`make compat-live`) exports a repository the run itself authored, creates a
  second repository that has never seen that state, imports the exact exported
  stream into it, and re-exports. The re-export is compared to the original both
  as a golden and semantically (`CompareSemanticJSONL`), tolerating only what a
  relocation legitimately changes: the repository the records now belong to, the
  edge provenance the importing coordinator restamps, and the import batch the
  destination records and the source never had. Issue, dependency, label,
  comment, and import-batch records all survive; the comment survives as itself,
  with nothing about it ignored, including its identity. The stream fed to
  `import` is the exact bytes `export` produced (`stdin_from_step`), not an
  authored copy.
* Export shape, stream separation, and semantic equality across two exports:
  `interchange-roundtrip` (`export`, `export-again` with a `semantic_jsonl`
  comparison), compared by `CompareSemanticJSONL`, which sorts by the documented
  type-and-identity tuple and rejects duplicate or untyped records
  (`test/compat/beads/jsonl_test.go`).
* Comments are now in the live round trip. `bd comment add` is accepted by a
  real coordinator against a task it has already mutated, `bd comment list`
  reads the body back from the refreshed index, and the comment is carried
  through export, cross-repository import, and re-export (`nostrig-kjq`, which
  had made a comment under dual-write impossible, is fixed). Memory records are
  still not in the live round trip and keep their package-level proof:
  `internal/beads/export_test.go`
  (`TestExportPortableAndFullGoldensAreDeterministic` covers issue, dependency,
  label, comment, and batch records), `internal/beads/memory_interchange_test.go`,
  `internal/beads/import_test.go`, `internal/beads/export_index_test.go`.
* Standing this up is what found the three defects that made a cross-repository
  import impossible at all, each now fixed with a regression test: an imported
  record's repository was rebound in one of the two places that carry it, so
  every record failed normalization; an import stamped its mutations with an
  instant derived from the file's digest, landing anywhere in a thirty-year
  window, so imported state was published before a reader's cursor and never
  seen; and a dependency mutation's legacy document disagreed with its own V3
  projection on edge provenance and count.

### 1.4 Dependency insertion prevents policy-defined cycles — **PASS**

* Through `bd`, against a real coordinator: `live-relay-roundtrip` adds an edge
  with `bd dep add`, which the coordinator admits against its own indexed
  generation of the repository, and then attempts the edge that would close the
  cycle. The coordinator refuses it *before publication* —
  `dependency conflict: dependency_cycle`, exit 3 — and the repository listing
  after the refusal is byte-identical to the listing before it, so the refusal
  changed nothing.
* Engine-level proof: `internal/dependency/cycle_test.go`
  (`TestValidateMutationRejectsDeterministicCycles`,
  `TestValidateMutationGroupRejectsCyclesAmongProposedTasks`,
  `TestValidateMutationGroupProducesRevalidatableProof`).
* Hermetic `bd` surface: `agent-fleet/dep-cycles` reports the (empty) cycle set
  from the seeded graph, and `agent-fleet/dep-add` pins the exact edge-addition
  request.
* This criterion was blocked by a configuration gap the live tier exposed:
  nothing wired a dependency policy or an indexed projection into `serve`, so
  every deployable coordinator refused every edge as
  `dependency_policy_unresolved`. `manifest serve` now takes
  `--dependency-policy`, validated against the repositories it serves and
  against the indexed projection it already opens
  (`TestDependencyPoliciesBindToTheRepositoriesTheyName`,
  `TestDependencyPolicyLoadingRefusesUnservedAndDuplicateRepositories`,
  `TestServeRefusesDependencyPoliciesWithoutAnIndexedProjection`).

### 1.5 `ready --explain` accounts for every excluded task — **PASS**

* `agent-fleet/ready-explain` pins the full accounting for the seeded graph: two
  ready tasks and two excluded, each with a reason
  (`status_not_ready`, `dependency_unsatisfied` naming the relation, edge, and
  target).
* Total accounting is asserted structurally by
  `TestReadyExplainAccountsForEveryTask` and order-independence by
  `TestReadyExplainIsStableAcrossInsertionOrders`
  (`cmd/bd/graph_commands_test.go`), with the readiness rules themselves proved in
  `internal/dependency/readiness_test.go`.

### 1.6 Randomized concurrent writes to different fields converge without losing either change — **PASS**

* `internal/materializer/convergence_test.go`:
  `TestExhaustiveSmallDAGPermutationConvergence`,
  `TestRandomizedMixedDAGPermutationConvergence`,
  `TestPartitionMergeConvergence`, `TestPermanentMissingParentAndLateRepair`.
* `internal/materializer/scalar_test.go`: `TestIndependentScalarFieldsMerge`.
* Surfaced at the `bd` boundary: identical output across reversed ingestion
  orders — `TestReadsAreByteIdenticalAcrossInsertionOrders`
  (`cmd/bd/read_commands_test.go`) and
  `TestReversedIngestionProjectsTheSameTasks`
  (`internal/testsupport/bdfixture/index_test.go`).

### 1.7 Conflicting same-field writes remain auditable and deterministically resolved — **PASS**

* `internal/materializer/scalar_test.go`:
  `TestConcurrentScalarWinnerUsesTimestampThenEventID`,
  `TestScalarConflictResolutionRequiresDescentFromEveryCandidate`,
  `TestCausalScalarWriteSupersedesAncestorWithoutConflict`.
* Auditability at the `bd` boundary: `agent-fleet/history` pins the per-event
  timeline with actor, operation, disposition, and effect; `agent-fleet/diff-revisions`
  pins the field-level revision diff.
* Revision safety: every mutation carries the base revision it edits
  (`base_event_id` in every `solo-lifecycle` mutation golden), and a stale
  revision fails locally as a conflict rather than being rebased
  (`cmd/bd/concurrency_contract_test.go`).

### 1.8 Two coordinators cannot be configured for one coordination epoch without an explicit threshold/election policy — **PASS**

This is now a configuration-time control rather than an operational assumption.
`manifest.repository-policy.v1` carries an additive optional
`coordination.epoch_policy` closed enum: absent or `single` (implemented),
`threshold` and `election` (reserved names, no implementation in this contract
revision). A `coordinated` policy with `epoch_policy` absent or `single` requires
**exactly one** authority; naming two or more requires an explicit
`threshold`/`election` declaration, and both declarations fail closed. A
multi-coordinator policy is therefore never usable, and the refusal names the
missing mechanism rather than silently permitting the previous unbounded
any-listed-authority behavior. `eventual` forbids both authorities and
`epoch_policy`. The field is additive, so pre-existing policy documents decode
unchanged and mean `single`.

`RepositoryCoordinationPolicy.EpochAuthority()`
(`internal/protocol/repository_policy.go`) is the single chokepoint, failing
closed with `ErrCoordinationEpochUnsafe`. It is enforced at five seams: policy
validation/decoding, the authorizer's coordination-capability branch
(`internal/coordination/authorizer.go`), grant issuance, the coordinator release
path (`internal/taskfabric/claim_coordinator.go`), and `manifest serve` startup
(`internal/taskfabric/relay.go`).

**Proving tests.**

* `internal/protocol/repository_policy_test.go`,
  `TestTwoCoordinatorsCannotBeConfiguredForOneEpoch` — the criterion stated
  directly: one authority validates and yields an epoch owner; two undeclared,
  two claiming `single`, two or one via the reserved `threshold`/`election`
  names, an unknown enum value, and zero authorities are each refused with
  `ErrCoordinationEpochUnsafe`. Also pins that the reserved names are refused for
  want of an implementation, not for being unrecognized, and that an `eventual`
  policy cannot declare an epoch policy.
* `TestRepositoryPolicyEpochFieldIsAdditive` (same file) — policy JSON written
  before `epoch_policy` still decodes and still means `single`; the same document
  naming a second coordinator is refused at decode.
* `internal/coordination/policy_integration_test.go`,
  `TestRepositoryPolicyAuthorityTransitionsPreservePinnedHistory` — end to end:
  an owner-signed, structurally well-formed, *newer* two-authority revision does
  not become current, and the would-be second coordinator is denied coordination
  capability. Safe single-authority rotation and pinned-history replay are
  unaffected.
* `internal/coordination/authorizer_test.go`,
  `TestPolicyAuthorizerDeniesCoordinationForEpochUnsafePolicy` — defense in
  depth: given an epoch-unsafe policy constructed directly (bypassing
  validation), every named coordinator and the repository owner are denied, and
  the authority accessors fail closed instead of reporting a usable set.
* `internal/taskfabric/claim_coordinator_test.go`,
  `TestClaimCoordinatorRefusesGrantWhenPolicyNamesTwoCoordinators` — grant
  issuance. A single-authority control grants normally; the only change is a
  second coordinator named for the same epoch, after which this coordinator signs
  no grant at all and cannot take the coordinator release path. Two configured
  coordinators issue **none**, not one each.
* `internal/taskfabric/serve_test.go`,
  `TestClaimPolicyUnresolvedAndDeniedFailAfterLocalACLAllow/epoch_unsafe` — the
  same refusal observed through the `task/claim` handler seam.

Previously proved and still holding: exactly one winner among competing claims
(`TestClaimCoordinatorIdempotencyAndCompetitorConflict`,
`TestClaimCoordinatorSerializesConcurrentGrantIssuanceWithoutDeadlock`), the
pinned-authority requirement for grants
(`TestPolicyAuthorizerClaimGrantRequiresExactPinnedAuthority`), and byte-identical
`agent-fleet/claim-first` / `agent-fleet/claim-second`
(`TestCompetingClaimsShareOneBaseRevision`).

**Now proved live** (`nostrig-uh7`). Every citation above is a package test; the
three-agent live suite configured none of what coordinated claiming requires, so
its claim step was refused as unconfigured and no live proof existed. It now
stands up a real coordinator over the disposable relays --- a repository owned by
the serving identity, an owner-signed kind-30910 policy naming that identity as
the single coordination epoch authority, and the dual-write materializer state
grants are derived from --- and proves against it, through the handler `Serve`
builds rather than a hand-assembled one
(`proveCoordinatedClaim`, `test/acceptance/coordinated_claim_live_test.go`,
`make acceptance-three-agent`):

* three signed claims for one unassigned task, released together, yield exactly
  one confirmed grant and two refusals;
* each refusal names the winning grant, lease, worker, and expiry, so a losing
  agent can tell a lost race from a broken coordinator;
* an independent reader of the canonical state agrees with all three answers;
* a later claim loses to the same durable grant;
* `task/release` frees the task and the next claim is granted a *new* lease and
  grant, so a lease is not permanent.

Starting the service is itself part of the proof: `Serve` refuses to coordinate a
repository whose published policy does not name it as the single epoch authority,
so a coordinator that came up did so against real policy evidence. The run is
repeatable and the winner varies between runs.

**Deliberately updated test.** The authority-transition step of
`TestRepositoryPolicyAuthorityTransitionsPreservePinnedHistory` previously
asserted that after publishing a two-authority policy, *both* authorities were
allowed to issue grants. That assertion encoded the unsafe behavior this
criterion forbids, so it was changed to require that the two-authority revision
never becomes current and that the second authority is denied. Contract detail in
[`v3-coordination-contract.md`](../designs/v3-coordination-contract.md#coordination-epoch-safety).

### 1.9 Local mode functions with the network disconnected for reads and safe queued operations — **PASS**

Both halves are now proved: disconnected reads and refusal, and safe queued
operations. Queueing landed under `nostrig-dj3` across `249dd6d` (durable queue
model and registry-owned eligibility), `eed560d` (queue transport,
flush/reconcile/rebase, native queue CLI), and `8c16925` (`bd` delegation and
the corpus scenario).

**Disconnected reads and refusal** — proved by `offline-local` (`test/compat/beads/scenarios/offline-local.json`):

* complete indexed reads answer with no relay configured;
* unproven evidence is withheld with exit 7 (`list-withheld`) and qualifies itself
  as non-authoritative under `--allow-incomplete` (`list-qualified`,
  `show-qualified`);
* hygiene withholds on unproven evidence (`stale-withheld`);
* a coordinated mutation refuses (exit 7, `revision_evidence_incomplete`) and a
  `state` assertion proves it left `index.db` byte-identical and created no
  `.beads` projection (`claim-offline`).

**Safe queued operations** — proved by `offline-queued`
(`test/compat/beads/scenarios/offline-queued.json`, hermetic tier, added in
`8c16925`):

* an eligible mutation issued with `--queue` while the coordinator is
  unreachable is signed and durably queued, and the enqueue publishes, indexes,
  and projects nothing (`create-queued`, `comment-queued`, `remember-queued`,
  each exit 0);
* operations whose outcome only an authority can decide refuse offline queueing
  deterministically and leave the queue untouched (`claim-refused`,
  `destructive-refused`, each exit 2);
* the queued work reads back through ordinary qualified reads after convergence
  (`materialized-show`, `materialized-comments`).

The reconnect is staged by the scenario itself, not asserted around: the
`materialized-show` step carries `BD_COMPAT_BACKEND=connected`, and the corpus
adapter (`cmd/bd/compat_offline_queue_test.go`) reconnects the backend, flushes
the queue through the shared service, and requires every queued mutation to
converge before the step runs. A partial flush aborts the scenario rather than
being compared, so the two read-back steps can only pass if the reconnect
actually landed the work.

Failure modes that a single hermetic path cannot stage are proved by the owning
package: `TestFlushMaterializesOnlyWithQualifiedEvidence`,
`TestFlushConflictFreezesEntryAndRefusesSilentRetry`,
`TestFlushRejectionFreezesEntry`,
`TestFlushAmbiguousPublicationIsReportedNotRetried`,
`TestFlushMalformedAcknowledgementKeepsTheEntryRetryable`,
`TestFlushDuplicateAcknowledgementConverges`, and
`TestQueueEligibilityPrecedesSignerAndStorage`
(`internal/cliapp/mutation_queue_test.go`). The `bd` surface is covered by
`TestQueuedMutationsCommitWithoutPublishing` and
`TestQueueRefusesOnlineOnlyOperations` (`cmd/bd/mutation_queue_test.go`).

An entry converges only when the acknowledged revision is locally proven, so a
publication whose outcome is ambiguous freezes the entry for inspection instead
of being retried silently.

**Disconnection is now reported rather than assumed away** (`nostrig-no7`). A
refresh that cannot reach its relays records incomplete coverage with an open
gap naming the relay, so the degraded reads above are reached by the same route
whether the network is absent or merely broken. The criterion's shape is
unchanged: offline reads still function and still qualify themselves. A refresh
with `AllowIncomplete` reports the staleness instead of raising it
(`TestRefreshAgainstAnUnreachableRelayStaysReportableWhenIncompleteIsAllowed`),
which is what the daemon and `manifest sync --allow-incomplete` rely on, and
local reads never consult a relay at all. What changed is only that an outage
can no longer be mistaken for an answer.

Recorded as **pass**.

### 1.10 Existing `manifest task` (including the `nostrig` alias) and v2 projection contracts remain supported — **PASS**

* Native CLI behavior is a frozen spec and was not modified by this workstream:
  the production touch set for `cmd/manifest`, `internal/bdcompat`, workspace and
  configuration, query/indexstore/dependency/formula/memory/hygiene/interchange,
  protocol/materializer/indexer, SQLite migrations, and the taskfabric
  registry/journal/outbox/serve is **none**. `make test` and `make race` cover the
  native suites unchanged.
* V2 projection: `internal/materializer/v2_projection_rich_test.go`
  (`TestV2ProjectionOmitsRichFieldsAndKeepsRevision`,
  `TestV2ProjectionMapsProtocolDeferredStatus`,
  `TestV2ProjectionDefensivelyRedactsPurgedTask`); dual-write behavior in
  `internal/taskfabric/dualwrite_crash_test.go` and `linked_mutation_test.go`.
* All three invocation names build and dispatch: `make test-binaries`, and
  `TestBuiltInvocationNamesRespondToHelp`
  (`test/compat/beads/process_test.go`) runs the built `manifest`, `nostrig`, and
  `bd` with a disposable `HOME` and no inherited configuration.

---

## 2. Summary

| # | Criterion | Status | Blocking bead |
|---|---|---|---|
| 1 | No unsupported critical workflow | PASS | — |
| 2 | Golden CLI text/JSON/exit/config/error behavior | PASS | — |
| 3 | JSONL round-trip without material loss | PASS | — |
| 4 | Dependency cycle prevention | PASS | — |
| 5 | `ready --explain` accounting | PASS | — |
| 6 | Different-field convergence | PASS | — |
| 7 | Same-field audit and resolution | PASS | — |
| 8 | Coordinator epoch safety | PASS | — |
| 9 | Disconnected local behavior | PASS | — |
| 10 | Native `manifest` and V2 compatibility | PASS | — |

**Declaration: Beads functional parity is declared.** All ten Phase 1
acceptance criteria pass with cited executable evidence, and criteria 3 and 4 —
the last two to hold out — are now proved end to end through the `bd` binary
against real relay infrastructure rather than at the package level
(`live-relay-roundtrip`, `make compat-live`).

The declaration is made on this report's own standard: a criterion either names
the test that proves it or names the bead that blocks it, and no criterion is
passed by design. Every gap the live tier found between the first issue of this
report and this one was fixed rather than tolerated, each with a regression test
and a live proof: `nostrig-br5` (`8c16925`), `nostrig-n5h` (`b00ccc4`),
`nostrig-qcb` (`86a87a2`), `nostrig-kjq` (comments under dual-write, the
imported comment count, and imported comment identity), `nostrig-m3x` (command
recovery across a restart, and the catalog's understated timeout outcome), and,
in this workstream,
coordinator dependency policy configuration, the mutation revision vocabulary,
cross-repository import, import timestamps, and dependency compatibility drift.

What the declaration does not claim: byte or wire compatibility with upstream
bd 1.0.3 (no upstream binary is executed — see §5), and a live round trip for
memory records, which round-trip at the package level only. Comments are now
proved live end to end (§1.3).

Every defect this report named as open against the certified behavior is now
closed.

`nostrig-no7` -- a verified refresh against a relay that was never reached
reporting complete, gap-free coverage over zero events, so an outage read as
"this repository has no tasks" -- is fixed. A query is now answered only when a
relay acknowledges end of stored events; a refused connection, a CLOSED, and a
stream that dies before that acknowledgement each fail closed with an open gap
naming which of them happened. The boundary is kept by a control: a relay that
is reachable and genuinely holds nothing still records complete coverage, so an
empty repository stays readable. See §1.9 and §4.

Restart recovery was closed the same way, one report earlier. `nostrig-m3x` --
a restarted coordinator resuming stored commands from a randomized NIP-59
timestamp, and so silently skipping roughly half of everything still pending --
is fixed, and the live tier now stops the coordinator, publishes a command into
the outage, starts it again, and reads the recovered task back
(`live-relay-restart`).

Display identity was closed the same way. `nostrig-8va` -- `bd create --id`
accepted and dropped, because the requested alias was sent under a parameter
name no coordinator method reads -- is fixed: the request now carries `alias`,
the parameter display identity is reserved from, and the live tier creates a
task by a chosen short name, reads it back by that name, and refuses a second
task that asks for it (`create-aliased`, `show-aliased`, `create-alias-taken`).

Display identity was also the first instance of a class, and the class is now
closed with it. `nostrig-j1c` -- `bd create/update --parent` sent as `parent_id`,
`bd update --type` and `--acceptance` sent to a handler that read neither, `bd
update --due ''` sent as `clear_due_at`, and `bd supersede` sent the
replacement's ID as `superseded_by` -- was five more flags accepted, signed,
acknowledged, and dropped. Each now reaches the parameter the coordinator reads:
a parent goes through the hierarchy preflight that validates cycles, depth, and
the epic rule; type and acceptance criteria are ordinary update fields; an empty
due date clears through `clear_fields`; and supersede resolves the superseding
task to a revision, so the link the contract calls revision-bound finally is.
The class is now checked rather than remembered: every parameter the bd surface
can emit must be declared by the descriptor of the method it is addressed to,
asserted both over the rendered maximal flag set and over the signed requests
the corpus goldens capture.

Closing that class opened its mirror image. `nostrig-cbm` -- found by the rule
test j1c landed, and by running the mutations for real instead of rendering
them -- is the same silence from the other side: a parameter a method *requires*
and bd never sends is a refusal the caller has no flag to fix. `bd undefer` sent
no destination status, so every undeferral was refused; `bd defer --until` and
both `--due` flags sent Unix seconds where the coordinator's date parameters are
RFC3339 strings, so every deferral and every due date was refused too; and
`bd update --design ''` sent an empty string where clearing goes through
`clear_fields`. All are fixed, the converse rule is now asserted in both places
the first one is, and the fixes are proved by defer/undefer and due-date
mutations executed against the coordinator under dual-write rather than by dry
runs that never have a request authorized.

The last quarantine that class left behind is gone. `nostrig-03q` -- `bd mol
pour` sending the proto's *name* where the method pours the artifact, its
bindings under `variables`, and no category, mode, or evaluation time at all,
so every pour was refused -- is fixed: the artifact is decoded locally by the
same shared loader that is the inverse of the shared cook writer, the category
comes from that decoding, bindings travel under the name the method reads, the
mode is the persistent molecule bd has vocabulary for, and the evaluation time
is the invocation clock. `TestEveryGoldenRequestCarriesTheParametersItsMethodRequires`
now holds over every method the corpus captures, with no exemptions.

Coordinated claiming is now proved live too. `nostrig-uh7` -- the three-agent
acceptance suite never enabling dual-write, addressing a repository coordinate
that parses as nothing, and publishing no policy, so its claim step was refused
as unconfigured -- is fixed: a real coordinator now arbitrates three simultaneous
claims over the disposable relays, and exactly one is granted (§1.8).

The `bd` name itself remains subject to legal review, which is a release gate
rather than a technical one.

---

## 3. Deliberate divergences from bd 1.0.3

These are frozen in [`bd-compatibility-contract.md`](../designs/bd-compatibility-contract.md)
and are **not** defects.

* **No byte or wire compatibility is claimed.** Upstream bd 1.0.3 informs
  authored expectations but is never executed by any test and never compared
  against. Output layout is Manifest's own.
* **Manifest owns identity.** Canonical task IDs are generated by Manifest and
  never change; a bd-style identifier is a display alias that resolves to one.
  `bd create --id` requests a display alias, never a canonical ID: it is
  reserved when it can be honoured and refused when it cannot, never dropped.
* **`.beads/issues.jsonl` is a projection, never authority.** It is treated only
  as a location hint when no Manifest workspace exists. Proved by
  `workspace-bootstrap` (`state.unchanged`), `stub-matrix`,
  `process-stub-matrix`, and
  `TestServedCommandInBeadsOnlyDirectoryFailsWithInitializationGuidance`.
* **Evidence qualification has no bd equivalent.** Reads are qualified by
  completeness and exit 7 rather than silently answering from partial data.
* **Mutations are online and coordinated.** `bd claim` requires coordination and
  never edits local state.
* **No Dolt.** `bd dolt` is a stub reporting N/A; Manifest state is signed Nostr
  events reconciled into a local SQLite index.
* **No secret-bearing flags.** Signing identity comes from the existing signer
  reference mechanism only; asserted by `TestNoSecretBearingFlagsAnywhere`.

### Exit-9 stubs (12)

`compact`, `dolt`, `gc`, `human`, `label group`, `label propagate`, `mol bond`,
`mol distill`, `prune`, `ship`, `squash`, `sync`.

Each fails with exit 9, an empty stdout, and a remediation naming a native
alternative, in both text and JSON form, from a workspace whose Manifest marker
is unparseable — proved by
`TestEveryCatalogedStubFailsIdenticallyFromAPoisonedWorkspace`, the `stub-matrix`
scenario, and the `process-stub-matrix` scenario.

---

## 4. Open filed gaps

**None against the certified behavior.** Every bead this report has named as an
open defect of Phase 1 parity is fixed and listed below.

The three representation gaps this report named at its first issue are **closed**
(`nostrig-i6q`), and closing them closed two more that only became visible
behind them. Every V2 field the compatibility path records is now writable by
the V3 vocabulary, and **the three-agent ceremony runs under dual-write with
every one of its original assertions intact** -- three consecutive green runs of
`make acceptance-three-agent`, with strict shadow equivalence refusing anything
the two projections disagree about.

The closed gaps and what each needed:

* **agent sessions** — a `session/start` / `session/update` / `session/end`
  family and one `agent_sessions/<id>` register each, mirroring the execution
  family exactly;
* **reference-only evidence artifacts** — an additive artifact *form*: an
  artifact is either content-addressed (URL and SHA-256, together, unchanged) or
  a reference that names something the protocol does not host and carries
  neither. No fake hashes were minted and the content-addressed rule was not
  weakened;
* **a required, undecided quality gate** — a `quality/require` / `quality/respond`
  pair, as the review family already had a request and a decision;
* **the checkpoint actor** — carried in the payload rather than derived from the
  signer, which under dual-write is the coordinator and attributed every agent's
  checkpoint to the service (the `nostrig-qcb` shape);
* **the close reason** — carried apart from the status reason, which the V2
  document has always kept separate.

Two compatibility-side agreements complete it: `started_at` is stamped on the
same transitions V3 stamps it on, and artifact collections are ordered
deterministically by the shared V2 normalizer, because a set's append order is
not a disagreement about the task.

One constraint was carried here for a long time and is now closed locally
(`nostrig-jzr`). `fiatjaf.com/nostr` closes a subscription's event channel from
its teardown goroutine while its dispatch goroutine checks an atomic and sends on
that same channel holding nothing, so a send that passed the check before the
close lands on a closed channel: a data race, and in principle a panic no caller
could recover from, because the send runs in a goroutine the dependency owns. It
is present in the pinned version and in upstream HEAD alike, so upgrading is not
the fix -- and HEAD additionally changes the end-of-stored-events channel type at
our seam.

Because upstream is a nostr-native remote that cannot be filed against without an
operator's key, and `make check` was red on a clean tree for ten sessions on
account of this alone, the dependency is now carried as a patched fork under
`third_party/fiatjaf.com/nostr`: verbatim upstream plus two `sub.mu` acquisitions
in `dispatchEvent`, verified byte-for-byte by `make nostr-fork-verify`. The race
target is green. The partial-delivery test that used to be excluded from the race
build now runs in it and acts as the fork's canary. What remains genuinely
external is the upstream filing itself, which is what `nostrig-jzr` now tracks;
the rationale and the criteria for retiring the fork are in
[`../designs/gonostr-subscription-race.md`](../designs/gonostr-subscription-race.md).

`knownExitDiscrepancies` (`cmd/bd/compat_catalog_test.go`) **is now empty.**
Every entry it held was fixed rather than tolerated. The mechanism is retained
deliberately: a new disagreement must be filed and quarantined rather than
silently widening a catalog row, and an entry that stops occurring fails
`TestQuarantinedExitDiscrepanciesAreStillReal`, so a quarantine cannot outlive
the bug it describes. Widening a row is the right answer only when the row
understated an outcome the product genuinely produces, and only as a rule
asserted over the whole catalog -- twice now, for `ExitIncomplete`
(`nostrig-7tm`) and for `ExitTimeout` (`nostrig-m3x`) -- never for one row
whose scenario happened to disagree.

### Closed since the first issue of this report

| Bead | Fix | Proof |
|---|---|---|
| `nostrig-dj3` | Offline queued mutation was unimplemented, so criterion 9 could only claim disconnected reads and refusal. A durable, registry-owned queue now signs an eligible mutation while the coordinator is unreachable, refuses authority-only operations deterministically, and converges an entry only when the acknowledged revision is locally proven. | `offline-queued` scenario; `TestFlushMaterializesOnlyWithQualifiedEvidence`, `TestFlushConflictFreezesEntryAndRefusesSilentRetry`, `TestQueueRefusesOnlineOnlyOperations` (`249dd6d`, `eed560d`, `8c16925`) |
| `nostrig-br5` | `bd create` sent neither `repo_addr` nor `task_id`, and `task/create` requires both, so a real coordinator refused every create as `repo_unresolved`. The corpus never caught it because its only `create` step is a dry run, which builds the request but never has it authorized. Found by standing up the live relay tier. | `TestCreateSuppliesRepositoryAndCanonicalIdentity` and the refreshed `solo-lifecycle/create` golden (`8c16925`) |
| `nostrig-qde` | The task-ACK revision gate tested for a `task.` prefix while the method registry emits `task-`, so it never fired and an ACK with a missing or inconsistent revision was accepted silently. Both copies (`internal/cliapp/ack.go`, `cmd/manifest/agent_cli.go`) now gate on the real names. | `TestValidateMutationACKGatesRealOperationNames` |
| `nostrig-2tz` | Display-alias certification is a coordinated operation, and the shared fixture granted mutation authority only, so it was refused and every reader silently exercised alias fallback. `SharedSeedSpec` now grants coordination. | `TestSharedSpecCertifiesTheDisplayAliasAndReportsRefusalWhenUnprivileged`, `TestCertifiedDisplayAliasIsDistinctFromAliasFallback` |
| `nostrig-mbx` | `bd find-duplicates` defaulted its threshold to zero, which the service rejected, and the refusal was classified `internal` (exit 1). An unset threshold now means the documented `DefaultDuplicateThresholdPPM`, and an out-of-range one is a usage error. | `TestFindDuplicatesDefaultsItsThresholdAndReportsPairs`, `TestFindDuplicatesRejectsOutOfRangeThresholdAsUsage`, `agent-fleet/find-duplicates` |
| `nostrig-b6v` | `bd remember` acquired a signer under `--dry-run` and now renders offline like every task mutation. `bd import`'s dry run is a coordinator preflight and genuinely needs a signer, so its missing-signer refusal is reclassified from `internal` to configuration (exit 2), consistent with `bd forget`. | `TestRememberDryRunNeedsNoSigner`, `TestRememberDryRunWithoutSignerRequiresExplicitOwner`, `TestImportDryRunReportsMissingSignerAsConfiguration`, `memory/remember-dry-run`, `interchange-roundtrip/import-refused` |
| `nostrig-m3x` | A restarted coordinator resumed stored commands from the newest NIP-59 gift-wrap `created_at` it had seen, as both a relay `since` and a skip predicate. That timestamp is randomized into the past, so a command published later is routinely stamped earlier: roughly half of all pending commands were silently never processed, and each caller waited out its timeout on a command that was never run. The scan is now backed off by the randomization bound, what has been handled is decided by the journal's identity of record, and the replay retention window is held to at least the history a restart re-scans. Standing up the live proof also exposed that `bd create` can exit 5 while its catalog row admitted only success — systematically, across 22 of the 24 rows that name a service operation. | `TestRestartProcessesCommandsWrappedOutOfOrderExactlyOnce`, `TestRestartAdmitsRecoveredCommandsByIdentityNotByWrapTimestamp`, `TestCommandRetentionCoversTheGiftWrapScanWindow`, `TestEveryCoordinatedCommandListsExitTimeout`, and the `live-relay-restart` scenario |
| `nostrig-no7` | A verified refresh against a relay that was never reached returned no error, complete coverage and zero open gaps, so a network outage silently degraded into "this repository has no tasks" instead of into a withheld read. The relay transport treated a failed connection as an empty result set, because `Pool.FetchMany` ends a subscription identically whether it received end-of-stored-events or died connecting. A query is now answered only by an explicit end-of-stored-events acknowledgement per relay; a refused connection, a CLOSED, a stream that ends early, and the fabricated EOSE go-nostr dispatches on a timer are each failures, and the indexer opens `relay_unreachable` or `subscription_lost` gaps accordingly. A reachable relay holding nothing is still complete. | `TestRefreshAgainstAnUnreachableRelayWithholdsCoverage`, `TestRefreshAgainstAReachableEmptyRelayRecordsCompleteCoverage`, `TestRefreshAgainstARelayThatDiesMidStreamWithholdsCoverage`, `TestRefreshAgainstAnUnreachableRelayStaysReportableWhenIncompleteIsAllowed` (`internal/localindex`), and `TestFetchAgainstAClosedPortIsNotAnEmptyResult`, `TestFetchAgainstAReachableEmptyRelayIsAnAnswer`, `TestFetchDoesNotAcceptAFabricatedEndOfStoredEvents` (`internal/nostr`) |
| `nostrig-8va` | `bd create --id` was accepted and ignored. The flag rendered the requested display alias as `preferred_alias`, which the coordinator reads nowhere: `prepareHierarchyMutation` reserves display identity from `alias`, so the create succeeded, reserved nothing, and left the task addressable only by the canonical ID it had just minted. The request now carries `alias`. Two requests that could not be honoured are refused as usage errors before anything is signed -- a name outside the root display-alias grammar, and `--id` with `--parent`, since a child's identifier is derived from its parent's -- and a name another task already holds is refused by the coordinator as a conflict, which `bd create`'s row now declares. | `TestTaskCreateReservesTheRequestedDisplayAlias`, `TestTaskCreateRefusesADisplayAliasAnotherTaskHolds` (`internal/taskfabric`), `TestCreateRefusesAMalformedRequestedAlias`, `TestCreateRefusesARequestedAliasUnderAParent`, `TestARequestedDisplayAliasConflictExitsAsAConflict` (`internal/bdcompat`), the `create-with-alias`, `create-alias-malformed` and `create-alias-under-parent` corpus steps, and the live `create-aliased` / `show-aliased` / `create-alias-taken` steps |
| `nostrig-uh7` | Coordinated claiming had no live proof. The three-agent acceptance suite never enabled dual-write, addressed `30617:nostrig-acceptance:three-agent` -- a coordinate whose owner is not a public key and so parses as nothing -- and published no repository policy, so `Serve` recorded at startup that it could not coordinate and refused every claim as unconfigured. The suite now derives its coordinate from the serving identity, publishes the owner-signed policy that names that identity as the single coordination epoch authority, and runs a second coordinator with dual-write for the claim proof: three simultaneous claims, one confirmed grant, two refusals naming it, a durable late refusal, and a release that frees the task for a new grant. Enabling dual-write also exposed that `task/create` never recorded the state and instant of a requested review, so a review-bearing create could not equal its own V3 projection; the compatibility path now writes what `task/update` already did. | `proveCoordinatedClaim` (`test/acceptance/coordinated_claim_live_test.go`, `make acceptance-three-agent`, three consecutive runs with differing winners), `liveacceptance.PublishCoordinationPolicy`, and the unchanged ceremony assertions of `TestFinalThreeAgentLiveAcceptance` |
| `nostrig-j1c` | Four bd parameters the coordinator read nowhere, plus a fifth found by the rule test that closed them. `bd create/update --parent` rendered `parent_id`, which is a projected field name and no method's input, so the flag was accepted and the task stayed a root; `bd update --type` and `--acceptance` were read by `task/create` alone and never by `handleTaskUpdate`; `bd update --due ''` rendered `clear_due_at`, while `clear_fields` is the mechanism; and `bd supersede` sent `superseded_by` while `task/supersede` reads `replacement_task_id` and `replacement_base_event_id`, so neither half of the link arrived. All five now reach the names the coordinator reads: `--parent` enters the hierarchy preflight (cycle, depth, and the parent-is-an-epic rule, refused rather than recorded), `task/update` reads and clears classification and acceptance criteria, an empty `--due` clears through `clear_fields`, and `bd supersede` resolves the superseding task to a revision. `task/update`'s descriptor declares the three parameters it newly reads, and a worker is denied all three: they place, classify, and define the completion of work it holds rather than reports on. | `TestEveryParameterTheBDSurfaceEmitsIsDeclaredByItsMethod`, `TestTheBDEmissionTableCoversEveryCatalogedMutation` (`internal/taskfabric`), `TestEveryGoldenRequestParameterIsDeclaredByItsMethod` (`cmd/bd`), `TestTaskCreatePlacesANewTaskUnderItsRequestedParent`, `TestTaskUpdateMovesATaskUnderItsRequestedParent`, `TestTaskUpdateRefusesAParentThatWouldCycle`, `TestTaskUpdateRefusesAParentThatIsNotAnEpic`, `TestTaskUpdateAppliesClassificationAndAcceptanceCriteria`, `TestTaskUpdateClearsTheDueDateThroughClearFields`, `TestParentReachesTheNameTheCoordinatorResolves`, `TestUpdateSendsClassificationAndAcceptanceCriteria` (`internal/bdcompat`), and the `update-parent`, `update-classification`, `update-clear-due` and refreshed `supersede` corpus steps |
| `nostrig-cbm` | The converse of `nostrig-j1c`, and the reason its rule test could only be asserted one way at first. `bd undefer` sent no `status`, which `task/undefer` requires and refuses without, so every undeferral was signed and rejected for a parameter the caller had no flag to supply; the corpus never saw it because its mutation steps are dry runs. Undeferring now names a destination -- `open` by default, because nothing in the protocol records the status a task held before it was deferred (deferring writes `deferred` over it and stores only the deadline), with `--status` for a caller who knows the work was already under way, and a terminal destination refused before signing. Fixing it exposed a third form of the same silence: `bd defer --until`, `bd create --due` and `bd update --due` all converted their validated timestamps to Unix seconds, while the coordinator's date parameters are RFC3339 strings it converts itself (`defer_until must be an RFC3339 string`) -- so no bd task could carry a due date and no deferral could be accepted. All three now send the canonical UTC RFC3339 string the native CLI has always sent. `bd update --design ''` also now clears through `clear_fields` rather than being refused as an invalid value. | `TestEveryParameterAMethodRequiresIsEmittedByItsBDSurface` (`internal/taskfabric`), `TestEveryGoldenRequestCarriesTheParametersItsMethodRequires` (`cmd/bd`), the non-dry-run `TestUndeferIsAcceptedWithTheDestinationBDSends`, `TestDueDateIsAcceptedInTheFormBDSends` and `TestUndeferRefusesATerminalDestination` (`internal/taskfabric`, executed against the coordinator under dual-write), `TestUndeferNamesADestinationStatus`, `TestDeferRequiresRFC3339`, `TestDueDateIsSentAsTheTimestampTheCoordinatorParses`, `TestUpdateClearsDesignThroughClearFields` (`internal/bdcompat`), and the `undefer`, `undefer-started`, `undefer-terminal-destination`, `update-clear-design` and refreshed `defer` corpus steps |
| `nostrig-03q` | The last member of the `nostrig-j1c`/`nostrig-cbm` class, and the one that was quarantined rather than fixed in passing because it was not a rename. `bd mol pour` sent the proto file path or digest as `proto`, which `molecule/pour` decodes as the artifact itself; sent its `--var` bindings as `variables`, which the method does not read; and sent no `category`, `mode`, or `evaluation_time`, all three of which it requires. Every pour was refused with `category must match the proto category`, and no dry-run corpus step could see it. The artifact is now resolved and decoded before anything is signed, by a shared loader that is the exact inverse of the shared cook writer -- so a proto either binary cooked is one either binary pours -- and the category is taken from that decoding rather than asked of the caller. bd pours the persistent molecule it has vocabulary for; a bounded wisp with a TTL remains the native surface. The evaluation time is the invocation clock in Unix seconds, which is what the molecule parameter family is stated in, unlike the task rich-date family that `nostrig-cbm` corrected to RFC3339. | `TestBDPoursACookedFormulaTheCoordinatorAccepts`, `TestAPourThatBindsNothingIsRefusedForTheRequiredVariable`, `TestAPourWhoseCategoryDisagreesWithItsProtoIsRefused` (`cmd/bd`, which cook and pour through the real command tree and then hand the rendered request to the coordinator's own decoding and preparation), the `mol-pour`, `mol-pour-bindings` and `mol-pour-unknown-proto` corpus steps, and the removal of the `molecule/pour` quarantine from `TestEveryGoldenRequestCarriesTheParametersItsMethodRequires` |
| `nostrig-e3l` | Not a compatibility defect but a formula-pipeline one, found by pouring for real while proving `nostrig-03q`. `$${` escapes a literal `${`, and cooking resolved that escape into the proto -- where it became indistinguishable from a typed slot, so the pour read it as a reference to a variable no formula declares and refused with `substitution_invalid`. The shared `equivalent` fixture cooked to an artifact no surface could pour, native or compatibility. The same gap made the contract's non-recursion rule -- "if a supplied string contains `${other}`, those bytes remain literal data and are not evaluated again" -- hold only within one render: a value carrying `${x}` was re-evaluated by the pour that followed. A cooked proto is now what the contract describes it as, final text plus the slots cooking left, and is still written in the substitution language: cooking escapes literal data and leaves only remaining declared slots live, and pouring is the final render. Cooked digests moved accordingly and were refreshed deliberately; `revision` is unchanged, being taken over the source. | `TestTheSharedFixtureCooksToAProtoThatPours`, `TestEscapedLiteralsSurviveRepeatedRendering`, `TestSuppliedValuesThatLookLikeReferencesStayData`, `TestExpandedListValuesStayData`, `TestCookRetainsRequiredSlotsAndDoesNotRecurse` (extended to pour what it cooks) (`internal/formula`), and `TestBDPoursACookedFormulaTheCoordinatorAccepts` / `TestTheCorpusPourRequestIsOneTheCoordinatorAccepts` (`cmd/bd`), which now cook and pour the shared fixture itself |
| `nostrig-i6q` | The three representation gaps this report had named as Phase 2 vocabulary work, plus two more that were behind them. Each was a V2 field the compatibility path records and no V3 operation could write, so strict shadow equivalence refused every mutation carrying one -- which is why the three-agent ceremony had to run with dual-write off. Agent sessions gained the `session/start`/`update`/`end` family and one register per session, mirroring executions. Evidence gained an additive artifact *form*: content-addressed (a URL and the SHA-256 of what it serves, unchanged and still required together) or a reference naming something the protocol does not host, told apart structurally rather than by `kind`, with a partial content address still invalid -- no synthesized hashes, no weakening. `quality_required` gained `quality/require` beside `quality/respond`, as review already had a request beside its decision, and only the answer requires the gate capability. Closing those exposed two more: a checkpoint's actor was derived from the signer, which under dual-write is the coordinator, so every agent's checkpoint was attributed to the service; and a terminal transition carried one `reason` where V2 keeps the close reason apart from the status reason. The compatibility side supplies `started_at` on the transitions V3 stamps it on, and orders artifact sets deterministically. **The ceremony now runs under dual-write with all of its original assertions**, proved by three consecutive green runs. | `make acceptance-three-agent` × 3 with `DualWrite` enabled on the ceremony service; `TestTheCeremonySequencePreparesUnderDualWrite` and `TestAQualityGateCompilesToTheHalfThatMatchesIt` (`internal/taskfabric`); `TestAgentSessionFamilyStartsUpdatesAndEnds`, `TestAgentSessionUpdateRequiresACausalStart`, `TestQualityRequirementIsNotAnAnswer`, `TestQualityGateHalvesRefuseEachOthersShape`, `TestReferenceArtifactsAreValidEvidence`, `TestContentAddressedArtifactsStillRequireTheirDigest` (`internal/materializer`) |
| `nostrig-kzp` | A relay outage during a coordinated mutation exited 1, as an internal fault of the shell. It is not one: when no relay proves the exchange, nothing was established -- not even whether the coordinator saw the command -- which is exit 7, the same answer an unproven read gives. `RelayUnreachableError` is now classified incomplete. Because that made exit 7 producible by three rows that did not declare it (`create`, `mol pour`, `remember` -- the three that resolve no base revision and so were correctly excluded by `nostrig-7tm`), the catalog was widened first and the rule generalized: every row that reaches a coordinator over relays must list `ExitIncomplete`, asserted over the whole catalog rather than for the three rows that were missing it. Widening the rows exposed that the contract document's exit column had been stale since `nostrig-m3x` added `ExitTimeout` to 22 rows and `nostrig-7tm` added `ExitIncomplete` to 14: the document claimed to be generated from the catalog and was not. It is now asserted row by row against it, and 24 rows were corrected. | `TestACreateAgainstAnUnreachableRelayExitsIncomplete` (a real `bd create` against a closed port), `TestARelayOutageDuringACoordinatedMutationIsIncomplete`, `TestEveryCoordinatedRowListsExitIncomplete`, `TestTheContractTableMatchesTheCatalog` (`cmd/bd`) |
| `nostrig-vkl` | Three connect-secret protections were lost with the dropped `internal/fabric` signer and are restored in the shared resolver, so `manifest` and `bd` inherit them together: a `bunker://` URL carrying an inline `secret=` is refused as a usage error naming the file-based alternative, because a URL is disclosed by process listings, shell history, container inspection, and unit files; a connect-secret file readable by group or other is refused, which is the `0400` mode the compose deployment already ships and `scripts/validate-deployment.sh` already asserts; and an empty secret file is refused rather than establishing a session with a secret nothing wrote. A missing or unreadable file is now a configuration refusal rather than an internal error. | `TestBunkerURLWithAnInlineSecretIsRefused`, `TestClientSecretFileMustNotBeReadableBeyondItsOwner`, `TestAnEmptyClientSecretFileIsRefused`, `TestAMissingClientSecretFileIsAConfigurationRefusal` (`internal/cliapp`), and `scripts/validate-deployment.sh` unchanged and passing |
| `nostrig-7tm` | The omission was systematic, not specific to `claim`: all 14 mutation rows that resolve a base revision omitted `ExitIncomplete`. All now list it; `create`, `mol pour`, and `remember` resolve no base revision and correctly still do not. | `TestEveryRevisionResolvingMutationListsExitIncomplete` |

---

## 5. Certification scope and non-scope

**In scope and executed.**

* Hermetic tier — 10 scenarios, in-process against the real Cobra tree with
  isolated workspaces, a seeded deterministic index, a frozen mutation clock, and
  dry-run requests.
* Process tier — 3 scenarios against the built `bin/bd`, certifying argv without
  shell interpretation, working directory, an allowlisted child environment with
  a disposable `HOME`, piped stdin, separate stdout/stderr, and exit status.
* Catalog coverage gate and the generated stub matrix.
* Harness configuration lives in the `MANIFEST_COMPAT_*` namespace
  (`MANIFEST_COMPAT_BD_BINARY`, `MANIFEST_COMPAT_REQUIRE_PROCESS`,
  `MANIFEST_COMPAT_ARTIFACT_DIR`). The obvious `BD_COMPAT_BINARY` is deliberately
  not used: `bd` accepts no `BD_*` configuration and warns on stderr about every
  `BD_*` variable it sees, so a harness variable in that namespace would inject a
  warning into the output of every command under test.
* CI: the `compat` job runs `make compat` on every push, retains
  `build/compat-coverage.txt` always and `build/compat-failures/**` on failure,
  and never passes `-update`. The `image` job depends on it.

**Out of scope, deferred with a bead.**

* Live relay tier (`nostrig-9h7`). No `make compat-live` target exists yet;
  a skipped live tier is not reported as passed anywhere. The corpus schema
  models the tier, and `TestEveryCommittedScenarioHasAnAdapter` fails on any
  committed live scenario until the harness that runs it exists.

**Separate gate: distribution.**

Functional compatibility testing is not permission to distribute. Shipping a
binary named `bd` remains blocked on the external naming and trademark review in
[`docs/legal/bd-binary-name-review.md`](../legal/bd-binary-name-review.md),
enforced fail-closed by the `bd-name-review-gate` Make target that
`release-image` depends on. Local and CI builds are unaffected. This gate is
independent of every criterion above: resolving all ten would still not authorize
distribution under that name.

---

## 6. Reproducing this report

```sh
make compat            # hermetic corpus, catalog gate, process tier
make compat-coverage   # build/compat-coverage.txt
make test              # full unit and integration suite
make acceptance-contract
```

Golden refresh is local-only and deliberate:

```sh
make compat-update     # refuses when CI is set
```
