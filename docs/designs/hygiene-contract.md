# Native Manifest hygiene contract

Status: frozen Phase 1 hygiene groundwork (`nostrig-4r5`, work items 1-2 of 3).
This document freezes the shared hygiene vocabulary, the repository activity and
staleness semantics, the description lint rule set, Git orphan detection, and
the Doctor diagnostic surface. Work item 3 adds `stats` and `preflight`
**additively**: it may add vocabulary members, evidence fields, and report
types, but it may not change any meaning frozen below without a new contract
version.

## Scope and non-goals

`internal/hygiene` is a read-only application service. It composes landed
index, history, dependency, and operational services and owns no durable
storage. Hygiene reports:

- create no protocol events and no task state;
- perform no mutation, repair, or interactive closing;
- add no SQLite migration, table, index, or column.

Semantic relay-history compaction, relay-history GC, automatic repair,
interactive orphan closing, and the `bd` CLI shim (`nostrig-4ye`) remain
explicitly deferred. V2 events, V2 projections, legacy relay reads, and every
existing CLI command are unchanged; all hygiene schemas and commands are
additive.

## Snapshot and evidence

Every report is derived from exactly one `indexstore.Store.View` transaction
against the repository's **active** generation. Inside that single transaction
the service captures the generation record, the full repository projection
snapshot, repository-wide task activity, coverage records, and open coverage
gaps. A generation that is absent or not `active` is refused with
`ErrRevisionUnavailable`; facts observed in different states are never combined.

`ReportEvidence` carries the repository, generation, coverage state and reason,
coverage records, open gaps, aggregate completeness, missing-seed provenance,
pending count, task count, and `authoritative`. A report is authoritative only
when coverage is complete, completeness is complete, no seed provenance is
missing, and no pending-parent work remains.

`index_proof_token` is a SHA-256 digest over canonical JSON with schema
`manifest.hygiene-index-proof.v1`, covering:

- repository and generation ID;
- aggregate coverage state and reason;
- for every task, ordered by task ID: task ID, projection revision, frontier
  digest, materializer completeness, missing-seed provenance, and pending count;
- for every open gap: gap ID, reason, and a digest of its canonical details.

Two reports carrying the same token observed the same repository state. External
probes (git, relay, policy, integrity) must publish their own observation
timestamps and must never be folded into this token.

## Repository activity

`indexstore.ReadTx.ListTaskActivity(ctx, repository, generationID, limit)`
returns one `TaskActivityRecord` per task projection, ordered by task ID. The
backend reports only `LatestAppliedOperationAt`: the maximum `created_at` over
kind-1900 operations addressed to the task whose **selected effective**
authorization attempt resolved to `allowed` and whose disposition in the
requested generation is `applied`.

- No-effect and conflict-losing operations count whenever the materializer
  accepted them as applied.
- Denied, unresolved, quarantined-only, rejected, and pending-parent events are
  excluded.
- A task with no allowed-and-applied operation in the requested generation
  reports a nil timestamp; checkpoint-seeded tasks and imports that produced no
  accepted operation are the normal cases.
- Row identity and projection revision are verified against the canonical
  `record_json`; disagreement is `ErrIntegrityViolation`.
- The query is executed at `limit+1`; exceeding it returns
  `ErrHygieneScanLimit` with **no partial result**.

The application service derives `last_activity_at` and an explicit
`activity_source`:

| Available timestamps | Result | `activity_source` |
|---|---|---|
| `UpdatedAt` later than the operation | `UpdatedAt` | `updated_at` |
| Operation later than `UpdatedAt` | operation | `operation` |
| Both present and equal | that value | `both` |
| Only one present | that value | `updated_at` / `operation` |
| Neither, but `CreatedAt` present | `CreatedAt` | `created_at_fallback` |
| None | absent | `unknown` |

Unix zero is a valid timestamp and is normally stale. It is never conflated
with an absent timestamp.

## Stale

`manifest stale` evaluates staleness against one captured, UTC-normalized
evaluation instant supplied by the caller, so every finding in one report shares
one cutoff.

- Default window: **30 exact 24-hour days**. Allowed range: 1–36,500.
- `cutoff = evaluated_at - days * 24h`. A task is stale when
  `last_activity_at <= cutoff` (inclusive equality).
- Status normalization trims, lowercases, and maps `-` to `_`.
- Qualifying statuses: `open`, `active`, `in_progress`, `blocked`, `deferred`.
- Always excluded: tasks with `DeletedAt` or `ArchivedAt`, status `purged`, and
  the `completed` and `canceled` lifecycle categories.
- Stale reasons: `older_than_cutoff` and `activity_unknown`. Unknown activity is
  reported as stale under its own reason so missing evidence is never read as
  freshness.
- Activity after the evaluation instant is **not** stale; it emits an
  `activity_in_future` warning diagnostic with remediation `inspect_task_clock`.
- Findings sort by task ID; diagnostics sort by code then task ID.
- Any stale task makes an authoritative report `fail`.

## Lint

`manifest lint` applies rule set `manifest-description-lint-v1` to every
non-deleted, non-archived, non-purged task, including closed tasks.

| Normalized issue type | Required level-2 sections |
|---|---|
| `bug` | `Reproduction`, `Expected Behavior` |
| `feature`, `story` | `Problem`, `Acceptance Criteria` |
| `task`, `chore` | `Acceptance Criteria` |
| `epic`, `milestone` | `Outcome`, `Scope` |
| `decision` | `Context`, `Decision` |
| `spike` | `Question`, `Exit Criteria` |

Unknown, empty, and custom issue types receive the warning
`unknown_issue_type`; no implicit template is ever chosen for them.

Parsing rules:

- Only ATX `##` headings satisfy a section. Setext and level-3+ headings do not.
- Heading comparison removes an optional closing `#` sequence, collapses
  whitespace, and is Unicode case-folded.
- Headings inside fenced code blocks (``` or `~~~`) are literal text.
- A required section must carry non-whitespace content before the next level-1
  or level-2 heading.
- Codes: `missing_description`, `missing_section`, `empty_section`,
  `unknown_issue_type`.
- An absent description emits exactly one `missing_description` finding instead
  of duplicating every section it would imply.
- Error findings fail lint; warnings alone yield `warn`.
- Findings order by task ID, then code, then normalized section.

## Status and exit contract

`ReportStatus` is `pass`, `warn`, `fail`, `incomplete`, or `error`.
`Severity` is `info`, `warning`, `error`, or `critical`. `DiagnosticStatus` is
`pass`, `warn`, `fail`, `error`, or `skip`. `RemediationCode` is a closed,
additive-extensible operator-action vocabulary.

Incomplete evidence dominates every other outcome: a report derived from
unproven evidence is `incomplete` and can never claim `pass` or `clean`, even
when it found nothing.

| Report status | Exit code |
|---|---:|
| `pass`, `warn` | 0 |
| `incomplete` | 7 |
| `fail`, `error` | 8 |

`--allow-incomplete` permits rendering explicitly qualified best-effort
findings; it still exits 7 and never upgrades `authoritative`.
`ErrHygieneScanLimit` exits 7, because a truncated hygiene scan cannot prove a
clean repository.

**Doctor is the one deliberate exception.** Unproven index evidence is Doctor's
subject matter, not a disqualifier: incomplete coverage is reported as the
failing `coverage_incomplete` diagnostic and exits 8. Only snapshot drift or an
external observation that could not be completed at all makes Doctor itself
`incomplete`.

## Git orphan scanning

`manifest orphans` cross-references reachable Git history against still-open
work. The scan is read-only: it never fetches, writes, or mutates anything.

Scanner behaviour:

- `git -C <root> --no-pager log --all -z --format=%H%x00%B` enumerates commits
  reachable from current local refs. Unreachable objects and reflogs are
  excluded; merge commits are included; commit hashes are deduplicated.
- Git forbids NUL inside commit messages, so the record grammar is unambiguous.
  Malformed output is a finding, never a silent empty result.
- Defaults: 100,000 commits and 64 MiB of parsed output, both bounded by the
  command context. Hard ceilings prevent a caller-supplied bound from
  overflowing the `+1` probe used to detect truncation.
- A shallow repository still returns the matches it found, but scan evidence is
  incomplete: absence of a match proves nothing when history is unfetched.
- Missing Git, a non-repository root, command failure, malformed output,
  shallow history, ambiguity, or limit exhaustion can never produce an empty
  clean report.
- Only commit hashes and matched identifiers are returned. Unrelated commit text
  never leaves the scanner.

Identifier matching:

- Canonical task IDs, `task:<canonical-id>`, and current `TaskStateV3.Aliases`.
- Matching is case-sensitive and byte-exact.
- Both sides must be bounded by a byte outside `[A-Za-z0-9._:/-]`. The grammar
  is frozen: widening it creates false negatives, narrowing it false positives.
- Canonical identity always wins over an alias mapping.
- An identifier claimed by more than one task produces
  `ambiguous_alias_reference`, resolves to no task, and makes scan evidence
  incomplete.
- The identifier namespace spans every task the repository still recognizes,
  including completed and canceled work, so a terminal task always reserves its
  own canonical identity. Only candidates can produce findings, but without that
  reservation an open task carrying a closed task's ID as an alias would capture
  the closed task's commits.
- Candidate statuses are `open`, `active`, and `in_progress` after
  normalization. Blocked and deferred work is excluded because it is knowingly
  parked, not forgotten; deleted, archived, purged, completed, and canceled work
  is excluded outright.
- Findings carry `canonical_id_reference` or `alias_reference`, the task ID, the
  matched identifier, and sorted unique commit hashes, ordered by task ID,
  reference kind, identifier, then commits.

## Doctor

`manifest doctor` composes landed services; it duplicates no graph, integrity,
or policy logic. Every adapter is optional, and a nil adapter yields an explicit
`skip` diagnostic rather than a silent pass.

Diagnostic codes:

| Group | Codes |
|---|---|
| Schema | `schema_current`, `schema_migration_required`, `schema_too_new`, `schema_checksum_mismatch`, `schema_corrupt`, `schema_probe_skipped` |
| Integrity | `sqlite_integrity_ok`, `sqlite_integrity_failed`, `projection_integrity_ok`, `projection_integrity_failed` |
| Projection | `active_generation_missing`, `coverage_complete`, `coverage_incomplete`, `coverage_gap`, `pending_parents_present`, `pending_parent_buildup`, `snapshot_drift` |
| Dependency | `dependency_policy_unconfigured`, `dependency_policy_unresolved`, `dependency_policy_resolved`, `dependency_graph_clean`, `dependency_graph_finding` |
| Coordination policy | `repository_policy_probe_skipped`, `repository_policy_resolved`, `repository_policy_unresolved` |
| Relay | `relay_probe_skipped`, `relay_connected`, `relay_unreachable` |

Rules:

- Pending thresholds are frozen: 1-99 pending operations warn with
  `pending_parents_present`; 100 or more fail with `pending_parent_buildup`.
- Physical integrity runs on any schema. Current-schema projection, coverage,
  and dependency checks run only when the schema is current and the ordinary
  reader opened successfully; a reader that fails despite a current schema is
  reported as `projection_integrity_failed`.
- The schema is inspected exactly once per command. Store attachment and
  Doctor's own decision reason about that same observation, so a concurrent
  migration cannot cause snapshot checks to be silently skipped.
- Doctor composes `dependency.Validator.CheckHygiene`. Each graph finding
  becomes one `dependency_graph_finding` retaining the original code, affected
  tasks, edge, relation, completeness, and snapshot token.
- Before composing graph results, the graph snapshot's generation, task count,
  projection revisions, and frontier digests are compared with the index
  snapshot. A mismatch emits `snapshot_drift`, skips graph evaluation entirely,
  and makes the report incomplete.
- A dependency policy is required for graph checks. Its absence is a warning;
  a configured but unresolvable policy is a failure.
- The coordination-policy probe is optional: absent is `skip`, configured but
  unresolved is `fail`.
- Diagnostics are ordered by code, subject, then detail. Required `fail` or
  `error` diagnostics fail Doctor; warnings yield `warn`; skips never fail it.

### Relay probe

- Relay URLs are sorted and deduplicated; each is queried independently.
- One bounded, repository-scoped kind-1900 query per relay, `limit=1`. This uses
  the single-shot fetch path that stops at end-of-stored-events, not the
  paginating fetcher.
- A completed query returning zero events is `connected`: an empty repository is
  not an unreachable relay.
- A partial observation that nonetheless returned events is `connected` with the
  incompleteness preserved in the detail. A demonstrably reachable but slow
  relay must not be reported as unreachable.
- Default five-second per-relay timeout and maximum concurrency of four.
- Malformed relay URLs are rejected before any dial.
- The probe never ingests returned events, subscribes long-term, publishes, or
  applies acknowledgement semantics.

### Diagnostic database access

The Doctor path opens the index twice on purpose:

- `sqlite.OpenDiagnosticReadOnly` uses `mode=ro`, `query_only=1`, and foreign
  keys, applies no migration, and never changes journal mode. It reads migration
  versions and checksums and runs PRAGMA integrity/FK checks even on databases
  this binary cannot otherwise open, so an old or damaged index still receives
  actionable findings and is never modified.
- A ledger is `current` only when every supported version is recorded exactly
  once with a matching checksum. A gap below an already-maximal version, or an
  unusable version number, is `corrupt` rather than healthy.
- The ordinary read-only store is opened only for current schemas and supplies
  all logical projection and digest verification.

## Envelopes

`nostrig.stale.v1`, `nostrig.lint.v1`, `nostrig.orphans.v1`, and
`nostrig.doctor.v1` are deterministic. Every array, finding, and diagnostic has
a stable order, and every envelope carries the shared `evidence` block. External
Git, integrity, policy, and relay observations expose their own timestamps
separately from `index_proof_token`, because they can never be transaction-atomic
with it. Additive fields may be introduced without a version bump; removing or
reinterpreting a field requires `.v2`.
