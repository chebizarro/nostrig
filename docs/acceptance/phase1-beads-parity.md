# Phase 1 Beads parity — acceptance evidence

**Status: NOT DECLARED — Beads functional parity is blocked.**

Two of the ten Phase 1 acceptance criteria are unproven, and both have filed
blocking beads. Eight criteria pass with cited executable evidence. Nothing in
this document declares a criterion "passed by design": a criterion either names
the test that proves it or names the bead that blocks it.

| Field | Value |
|---|---|
| Certified on | 2026-09-01 |
| Workstream | `nostrig-bbt` (Compatibility acceptance), Phase 1 epic `nostrig-2cy` |
| Evidence commits | `1b39bf0` (harness), `26a26ce` (hermetic corpus and coverage gate), working tree (process tier, CI, this report) |
| Catalog revision | `internal/bdcompat/catalog_specs.go` at `845b97a`, 59 rows: 47 served, 12 stubs |
| Toolchain | `GO_TOOLCHAIN=go1.25.12` (`Makefile`); local certification run on go1.26.2 darwin/arm64 |
| Reproduce | `make compat`, `make test`, `make acceptance-contract` |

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

### 1.3 JSONL round-trips issues, dependencies, labels, comments, memories, and import batches without material loss — **PARTIAL, cited**

* Export shape, stream separation, and semantic equality across two exports:
  `interchange-roundtrip` (`export`, `export-again` with a `semantic_jsonl`
  comparison), compared by `CompareSemanticJSONL`, which sorts by the documented
  type-and-identity tuple and rejects duplicate or untyped records
  (`test/compat/beads/jsonl_test.go`).
* Record families are covered by the owning package rather than by the corpus:
  `internal/beads/export_test.go` (`TestExportPortableAndFullGoldensAreDeterministic`
  covers issue, dependency, label, comment, and batch records),
  `internal/beads/memory_interchange_test.go`, `internal/beads/import_test.go`,
  and `internal/beads/export_index_test.go`.
* **Not proved end to end through `bd`:** export → fresh `bd setup` workspace →
  signed import → index refresh → re-export. `bd import`'s dry run is a
  coordinator preflight rather than an offline render, so it cannot be certified
  hermetically, and the relay-backed tier is not landed (`nostrig-9h7`); the
  corpus pins its configuration refusal instead. The material preservation claim
  rests on `internal/beads` tests, not on a `bd`-driven round trip.

### 1.4 Dependency insertion prevents policy-defined cycles — **PARTIAL, cited**

* Engine-level proof: `internal/dependency/cycle_test.go`
  (`TestValidateMutationRejectsDeterministicCycles`,
  `TestValidateMutationGroupRejectsCyclesAmongProposedTasks`,
  `TestValidateMutationGroupProducesRevalidatableProof`).
* `bd` surface: `agent-fleet/dep-cycles` reports the (empty) cycle set from the
  seeded graph, and `agent-fleet/dep-add` pins the exact edge-addition request.
* **Not proved through `bd`:** rejection of a cycle *before publication* via the
  `bd` surface requires a coordinator; deferred with the live tier
  (`nostrig-9h7`).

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

**Deliberately updated test.** The authority-transition step of
`TestRepositoryPolicyAuthorityTransitionsPreservePinnedHistory` previously
asserted that after publishing a two-authority policy, *both* authorities were
allowed to issue grants. That assertion encoded the unsafe behavior this
criterion forbids, so it was changed to require that the two-authority revision
never becomes current and that the second authority is denied. Contract detail in
[`v3-coordination-contract.md`](../designs/v3-coordination-contract.md#coordination-epoch-safety).

### 1.9 Local mode functions with the network disconnected for reads and safe queued operations — **BLOCKED (`nostrig-dj3`)**

Reads and refusal are proved; queued operations are not implemented.

Proved by `offline-local` (`test/compat/beads/scenarios/offline-local.json`):

* complete indexed reads answer with no relay configured;
* unproven evidence is withheld with exit 7 (`list-withheld`) and qualifies itself
  as non-authoritative under `--allow-incomplete` (`list-qualified`,
  `show-qualified`);
* hygiene withholds on unproven evidence (`stale-withheld`);
* a coordinated mutation refuses (exit 7, `revision_evidence_incomplete`) and a
  `state` assertion proves it left `index.db` byte-identical and created no
  `.beads` projection (`claim-offline`).

Not implemented: **safe queued operations**. No command accepts a mutation
offline, queues it durably, and replays it on reconnect. The design plan already
deferred this in the Local daemon workstream; `nostrig-dj3` is the bead it
referred to. Per the compatibility acceptance rules, offline queued mutation is
not claimed without a landed command and executable proof.

Recorded as **blocked**.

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
| 3 | JSONL round-trip without material loss | PARTIAL | `nostrig-9h7` |
| 4 | Dependency cycle prevention | PARTIAL | `nostrig-9h7` |
| 5 | `ready --explain` accounting | PASS | — |
| 6 | Different-field convergence | PASS | — |
| 7 | Same-field audit and resolution | PASS | — |
| 8 | Coordinator epoch safety | PASS | — |
| 9 | Disconnected local behavior | **BLOCKED** | `nostrig-dj3` |
| 10 | Native `manifest` and V2 compatibility | PASS | — |

**Declaration: Beads functional parity is NOT declared.** Criterion 9 is
unproven, and criteria 3 and 4 lack end-to-end proof through the `bd` surface.

---

## 3. Deliberate divergences from bd 1.0.3

These are frozen in [`bd-compatibility-contract.md`](../designs/bd-compatibility-contract.md)
and are **not** defects.

* **No byte or wire compatibility is claimed.** Upstream bd 1.0.3 informs
  authored expectations but is never executed by any test and never compared
  against. Output layout is Manifest's own.
* **Manifest owns identity.** Canonical task IDs are generated by Manifest and
  never change; a bd-style identifier is a display alias that resolves to one.
  `bd create --id` requests a display alias, never a canonical ID.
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

| Bead | Severity | Effect on parity |
|---|---|---|
| `nostrig-dj3` | P2 | Blocks criterion 9: offline queued mutation is unimplemented |
| `nostrig-9h7` | P2 | Live relay tier not landed; criteria 3 and 4 lack end-to-end `bd` proof |

`knownExitDiscrepancies` (`cmd/bd/compat_catalog_test.go`) **is now empty.**
Every entry it held was fixed rather than tolerated. The mechanism is retained
deliberately: a new disagreement must be filed and quarantined rather than
silently widening a catalog row, and an entry that stops occurring fails
`TestQuarantinedExitDiscrepanciesAreStillReal`, so a quarantine cannot outlive
the bug it describes.

### Closed since the first issue of this report

| Bead | Fix | Proof |
|---|---|---|
| `nostrig-qde` | The task-ACK revision gate tested for a `task.` prefix while the method registry emits `task-`, so it never fired and an ACK with a missing or inconsistent revision was accepted silently. Both copies (`internal/cliapp/ack.go`, `cmd/manifest/agent_cli.go`) now gate on the real names. | `TestValidateMutationACKGatesRealOperationNames` |
| `nostrig-2tz` | Display-alias certification is a coordinated operation, and the shared fixture granted mutation authority only, so it was refused and every reader silently exercised alias fallback. `SharedSeedSpec` now grants coordination. | `TestSharedSpecCertifiesTheDisplayAliasAndReportsRefusalWhenUnprivileged`, `TestCertifiedDisplayAliasIsDistinctFromAliasFallback` |
| `nostrig-mbx` | `bd find-duplicates` defaulted its threshold to zero, which the service rejected, and the refusal was classified `internal` (exit 1). An unset threshold now means the documented `DefaultDuplicateThresholdPPM`, and an out-of-range one is a usage error. | `TestFindDuplicatesDefaultsItsThresholdAndReportsPairs`, `TestFindDuplicatesRejectsOutOfRangeThresholdAsUsage`, `agent-fleet/find-duplicates` |
| `nostrig-b6v` | `bd remember` acquired a signer under `--dry-run` and now renders offline like every task mutation. `bd import`'s dry run is a coordinator preflight and genuinely needs a signer, so its missing-signer refusal is reclassified from `internal` to configuration (exit 2), consistent with `bd forget`. | `TestRememberDryRunNeedsNoSigner`, `TestRememberDryRunWithoutSignerRequiresExplicitOwner`, `TestImportDryRunReportsMissingSignerAsConfiguration`, `memory/remember-dry-run`, `interchange-roundtrip/import-refused` |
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
