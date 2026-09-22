# Slop Audit — CLI, compatibility shell, GraphQL API, SDK, import pipeline

**Date:** 2026-09-21
**Scope:** `cmd/manifest`, `cmd/manifest-api`, `cmd/manifest-indexer`, `cmd/bd`, `cmd/team-epoch-prototype`, `internal/cliapp`, `internal/bdcompat`, `internal/beads`, `internal/api/graphql`, `internal/importinterchange`, `internal/importbatch`, `internal/converter`, `internal/developmentautomation`, `sdk/go/manifest`
**Mode:** read-only. No code was modified.
**Question asked:** not "is it broken" — tests are green and it runs. "Is it the *wrong shape*": kludges standing in for the correct implementation, and quality patterns imposing avoidable maintenance cost.

Every finding below states (1) the correct shape, cited to something that already exists in this repo or in the standard library, and (2) the cost of leaving it. Findings where the correct shape would be *larger* than what exists are marked **needs review** rather than asserted.

`sdk/go/manifest/contract_gen.go` and `gen/beads/beads.pb.go` are generated; nothing below targets their output.

---

## Summary table

| # | Sev | Code | Location | One line |
|---|-----|------|----------|----------|
| 1 | **critical** | S4 | `cmd/manifest/agent_cli.go:804,1473` | Native task mutations bypass the shared mutation module; strict-V3 CAS protection is `bd`-only |
| 2 | high | S4 | `sdk/go/manifest/errors.go:119` | SDK parses the retry interval out of an English error sentence |
| 3 | high | S2/S3 | `internal/bdcompat/catalog_specs.go` | 34 of 41 `SharedService` rows name Go symbols that do not exist |
| 4 | high | S7/S9 | `internal/developmentautomation/types.go:187`, `watcher.go:18-25` | Three planner interfaces and three `Watcher` fields with zero production implementors |
| 5 | high | S4 | `cmd/manifest/main.go:735-925` | Four different flag→env idioms + 9 `os.Getenv` bypasses of `envutil.Lookup` |
| 6 | med | S4 | `cmd/manifest/agent_cli.go:56` vs `internal/bdcompat/output.go:132` | Exit-code table implemented twice over the same `cliapp.Classify` |
| 7 | med | S7 | `internal/cliapp/runtime.go` | 7 seam interfaces, 1 production impl each; `Dependencies{}` empty at 13 call sites; 18 sites bypass the seam |
| 8 | med | S4 | 14 files | 14 implementations of "trim, drop empty, dedupe a `[]string`" |
| 9 | med | S5 | `internal/importinterchange/vendor.go:485,518` | Universal fallbacks put raw JSON and unvalidated timestamps into signed task data |
| 10 | med | S5 | `internal/beads/import.go:498` | Duplicate detection compares `json.Marshal` output with the error discarded |
| 11 | med | C2/S1 | `internal/api/graphql/resolvers_read.go` | `read()` returns `any`; 23 hand-written type-assert-and-error blocks |
| 12 | med | S1 | `internal/converter/pipeline.go:340` | Three hardcoded public relays; `fetch`/`publish` skip `relaysWithEnv` |
| 13 | med | S2 | `internal/developmentautomation/purity_test.go` | 560 lines of copy-pasted Go-source grepping across 5 packages |
| 14 | med | S4 | 4 files | Priority ⇄ number conversion implemented four times |
| 15 | low | S9 | `internal/importinterchange/vendor.go:44,151,266,642` | `source string` is a dead parameter through all five vendor decoders |
| 16 | low | S7 | `internal/converter/converter.go:16` | `Converter` is a zero-field struct whose receiver is never read |
| 17 | low | C2 | `internal/api/graphql/mutations.go:446,713` | `fmt.Sprint(v) != "<nil>"` as a nil check on an `any` |
| 18 | low | S3/S7 | `internal/importinterchange/vendor.go:446,462,573,586` | Four overlapping "pull a string out of unknown JSON" helpers |
| 19 | low | S9/S3 | `internal/bdcompat/catalog.go:49-61,102` | Build-plan item numbers frozen into a shipped data contract |
| 20 | low | S5 | `internal/api/graphql/subscription.go:323` | Discarded error yields a silently empty resume cursor |
| 21 | low | S3 | `sdk/go/manifest/client.go:29` | Doc comment contradicted 33 lines later |
| 22 | low | S8 | `cmd/manifest/single_active_launcher_rule_test.go:41` | Regex over Dockerfile/Compose/systemd; `yaml.v3` is already a direct dep |
| 23 | low | S1 | `cmd/manifest/agent_cli.go:1882`, `internal/converter/pipeline.go:69` | Hand-rolled `slices.Contains`; nil-context ceremony |

**Checked and clean:** C5 (no `fmt.Print` in library code, no emoji logs — the only `fmt.Printf` calls are in `sdk/go/manifest/examples/*/main.go`, which is correct). S6 (no ghost deps: all 12 direct requires in `go.mod:7-19` are imported by first-party code; no redundant pairs; one intentional `replace` for `third_party/fiatjaf.com/nostr`). `internal/importbatch` — no findings.

---

## Findings

### 1. `critical` · S4 · `cmd/manifest/agent_cli.go:804`, `cmd/manifest/agent_cli.go:1473`

**Observed.** `internal/cliapp/task_mutations.go` is a 440-line module whose entire purpose is to own one task mutation shape across every CLI surface. It carries `TaskMutationRequest` (:146), `TaskParams` (:274), `WritesV3OnlyFields` (:258), and two hand-curated closed sets — `v3OnlyTaskUpdateParams` (:189) and `v3OnlyLifecycleOperations` (:239) — with roughly 100 lines of comment explaining that a mutation touching V3-only state must also cite `expected_frontier_digest`, because the V2 compatibility revision does not move across such a write and `base_event_id` alone cannot refuse a concurrent writer (nostrig-675u, nostrig-gsg6).

`cmd/bd/task_commands.go` calls it — eight times (`:104`, `:118`, `:174`, `:191`, `:217`, `:237`, `:259`, `:274`, `:447`, `:499`), including the `WritesV3OnlyFields` → `ExpectedFrontierDigest` branch at `:115-119`.

`cmd/manifest` calls it zero times. `updateParams` (`agent_cli.go:1473`) assembles `map[string]any` directly from cobra flags. `newTaskLifecycleCmd` (`agent_cli.go:804`) does the same for `defer`, `undefer`, `reopen`, `duplicate`, `duplicate-merge`, `delete`, `restore`, `purge`, `archive`, `unarchive`, `pin`, `unpin`, `hook`, `unhook`. A repo-wide grep for `expected_frontier_digest` (non-test, non-generated) returns six `cmd/manifest` hits — automation, conversation, project, retention, triage — and **not one task mutation**.

**Correct shape.** `cliapp.TaskMutationRequest` + `cliapp.TaskParams` + `cliapp.WritesV3OnlyFields`, exactly as `cmd/bd/task_commands.go:104-119` uses them. It exists, it is tested (`internal/cliapp/v3_only_params_test.go` pins both closed sets against the method registry), and the compatibility shim already consumes it.

**Cost.** Structural, and it has teeth. Every operation in `v3OnlyLifecycleOperations` — `task-defer`, `task-pin`, `task-unpin`, `task-hook`, `task-unhook`, `task-delete`, `task-restore`, `task-archive`, `task-unarchive`, `task-duplicate` — is reachable from `manifest task <name>` and none of them sends the strict base. Two agents running `manifest task pin` against the same compatibility revision both succeed and the later silently discards the earlier: precisely the hole the module was written to close. The same applies to `manifest task update --design`. The protection is real for `bd` and absent for the native CLI that `bd` exists to shim onto. Beyond that: two independent renderings of `task/update` parameters means the `base_event_id`-when-empty rule differs (`TaskParams:281` omits it, `updateParams:1479` always sends it), and the "did the caller supply anything?" check degrades to `if len(params) == 2` (`:1608`) — a magic number that silently breaks the moment a third unconditional key is added.

---

### 2. `high` · S4 · `sdk/go/manifest/errors.go:119-141`, `sdk/go/manifest/client.go:184`

**Observed.** `RateLimitError.RetryAfter` is produced by `parseRetryAfterSeconds`, which scans the server's human-readable message for the literal substring `"retry after "`, then reads digits until the next `'s'`. `ParseRetryAfterForTest` (`:146`) is exported from the published SDK solely so the service module can assert the two spellings still agree.

Meanwhile `internal/api/graphql/errors.go:71-73` states the design: *"It implements the extension interface graphql-go looks for, so the stable code travels in the response extensions rather than being parsed out of a message."* `Extensions()` (`:97`) already carries `code`, `remediation`, and `conflict_details`. The SDK already reads two of those structurally (`client.go:177-178`). Only the retry interval takes the prose path.

**Correct shape.** Add `retry_after_seconds` to `(*Error).Extensions()` at `internal/api/graphql/errors.go:97` — the map is already built there and `RateLimiter.Allow` already computes the exact duration at `internal/api/graphql/ratelimit.go:180` — and read it in `sdk/go/manifest/client.go:177`. Delete `parseRetryAfterSeconds` and `ParseRetryAfterForTest`.

**Cost.** False confidence and a frozen surface. `RateLimitedMessage` (`ratelimit.go:138`) is documented as *"the exact refusal wording, in one place so the API, the documentation, and the tests cannot spell it three ways"* — but the SDK has made the wording load-bearing machine API. Reword it to `"rate-limited; retry in 5 seconds"` and every deployed client's backoff silently becomes zero, with no compile error and no test failure outside the one cross-module check that exists only to prop this up. It also puts a test-only function in a published module's public surface.

---

### 3. `high` · S2/S3 · `internal/bdcompat/catalog_specs.go`, `internal/bdcompat/catalog.go:74-76`

**Observed.** `CommandSpec.SharedService` is documented as *"names the shared cliapp/domain service that performs the work."* 41 rows populate it with 33 distinct values. Eleven of them resolve — `dependency.FindCycles` (`internal/dependency/inspect.go:236`), `dependency.InspectTree` (`:104`), `formula.Cook` (`internal/formula/compiler.go:36`), `beads.Export` (`internal/beads/export.go:242`), and so on.

Twenty-two do not. `cliapp.TaskMutations`, `cliapp.TaskReads`, `cliapp.CommentMutations`, `cliapp.CommentReads`, `cliapp.MemoryMutations`, `cliapp.MemoryReads`, `cliapp.MoleculeMutations`, `cliapp.MoleculeReads`, `cliapp.DependencyReads`, `cliapp.HistoryReads`, `cliapp.Workspace` — none of these identifiers exists anywhere in `internal/cliapp`. That covers 34 of the 41 rows.

The only validation is non-emptiness: `catalog.go:253` and `internal/bdcompat/catalog_test.go:129`. The strings are then rendered verbatim into the published contract table by `cmd/bd/contract_doc_test.go:58`.

**Correct shape.** Delete the field. The sibling field `ServiceOperation` is the one that is actually bound — its doc comment says *"It must resolve through `taskfabric.MethodNameForCLIOperation`"* and that resolution is exercised (`cmd/manifest/app_cli_test.go:30`, `cmd/bd/task_commands_test.go:88`). If a human-readable service label is wanted in the generated doc, derive it from `ServiceOperation` so it cannot drift. (Making `SharedService` machine-checkable instead would require a symbol resolver — larger, and unnecessary given `ServiceOperation` already answers the question.)

**Cost.** False confidence at the exact point the package advertises rigour. The file header calls this "the frozen bd 1.0.3 disposition matrix" and the package doc promises `bd` and `manifest` "can never fork behavior" — but 83% of the rows point at nothing, and a published contract document tells integrators to look for types that were renamed or never existed. A reader auditing whether `bd close` and `manifest task close` share an implementation is sent to `cliapp.TaskMutations.Close` and finds an empty package namespace.

---

### 4. `high` · S7/S9 · `internal/developmentautomation/types.go:187`, `internal/developmentautomation/watcher.go:18-45`

**Observed.** The package declares five planner interfaces. Production impl counts, test fakes excluded:

| Interface | Declared | Production impls | Verdict |
|---|---|---|---|
| `Planner` | `types.go:187` | **0** | Dead. Only `watcher_test.go:267` sets `Watcher.Planner`. |
| `DecisionPlanner` | `watcher.go:18` | **0** | Dead. Only `watcher_test.go:215` sets `Watcher.DecisionPlanner`. |
| `RevisionedDecisionPlanner` | `watcher.go:22` | **0** | Dead — only reachable by type assertion (`watcher.go:147`) on the field above. |
| `DigestDecisionPlanner` | `watcher.go:27` | 3 (`MagicWordPlanner`, `CIPlanner`, `RoutingPlanner`) | **Justified.** |
| `MaterializedDecisionPlanner` | `watcher.go:33` | 1 (`ParentPlanner`) | Single impl, but it is a genuine second dispatch phase; keep. |

Production wiring is `cmd/manifest/automation_cli.go:494-512`, which sets only `Planners` and `MaterializedPlanners`. `Watcher.Planner`, `Watcher.DecisionPlanner`, and `Watcher.Evidence` (plus the `ObservationEvidenceFunc` type at `watcher.go:16`) are never assigned outside tests, yet `watcher.go:139-213` still branches on them, including a validation rule (`:142`) about a field combination that cannot occur.

The remaining `types.go` interfaces, same treatment:

| Interface | Declared | Production impls | Verdict |
|---|---|---|---|
| `ActionStore` | `types.go:191` | 1 (`*SQLiteStore`, `store.go:163`) | Mock-only seam. |
| `SnapshotRepository` | `types.go:202` | 1 (`manifestAutomationSnapshot`, `cmd/manifest/automation_planning.go:322`) | Mock-only seam. |
| `ExactResultSnapshotRepository` | `types.go:208` | 1 — **the same type** (`automation_planning.go:351`) | Pure ceremony: the optional-extension split has one implementor that always satisfies both halves, so the runtime type assertion can never fail. |
| `CommandSubmitter` | `types.go:214` | 1 (`*manifestAutomationSubmitter`, `cmd/manifest/automation_cli.go:51-109`) | Mock-only seam, but a real process boundary (signing/publication) — keep. |

**Correct shape.** Delete `Planner`, `DecisionPlanner`, `RevisionedDecisionPlanner`, `ObservationEvidenceFunc`, the three dead `Watcher` fields, and the `watcher.go:139-213` branch that serves them — the superseded generation the `Digest`/`Materialized` planners replaced. Fold `ExactResultSnapshotRepository` into `SnapshotRepository`, which its only implementor already satisfies.

**Cost.** Cognitive load and false optionality. A reader must work out which of five planner abstractions is live; the tests say all of them are, production says two. The dead branch keeps `watcher.go` carrying two dispatch models, and the checkpoint/idempotency machinery (`runDigestPlanners`, `PlannerCheckpointMatches`) exists only on the live one — so anyone who does wire up `Watcher.Planner`, following the type that looks most primary, gets no checkpointing and no idempotency and will not learn that from the type.

---

### 5. `high` · S4 · `cmd/manifest/main.go:735-925`, plus 9 sites

**Observed.** `internal/envutil` exists to centralize environment compatibility: `Lookup` (`env.go:25`) falls back from `MANIFEST_*` to the deprecated `NOSTRIG_*` spelling and warns once. Within `cmd/manifest` alone, flag-to-environment resolution is spelled four ways:

- inline in `RunE` via `envutil.Get` — `main.go:785` (`MANIFEST_ACL_FILE`), `:806` (`MANIFEST_TEAM_POLICY_INDEX_DB`), `:828`, `:832`
- as the cobra flag *default* via `envutil.Get` — `main.go:894` (`MANIFEST_COMMAND_JOURNAL_PATH`), `:897` (`MANIFEST_INSTANCE_LOCK`), `:908`, `:910`
- via the `envDefault` / `envBool` wrappers as flag defaults — `main.go:906`, `:912`, `:918`
- appended to slice flags inside `RunE` via `splitEnvList(envutil.Get(...))` — `main.go:820`, `:824`, `:838`, `:845`

And nine sites bypass `envutil` entirely with raw `os.Getenv` on `MANIFEST_*` keys: `cmd/manifest/identity_daemon_cli.go:40,361`, `cmd/manifest/dispatch_cli.go:102`, `cmd/manifest/swarm_cli.go:69`, `cmd/manifest-indexer/main.go:240,243,246,249,252`.

**Correct shape.** One resolver owned by `envutil`. The repo already contains the well-shaped version of this decision: `internal/bdcompat/config.go:62-66` documents *why* it uses a narrower lookup and `compatibilityLookup` (`:213`) implements it deliberately. The `cmd/manifest` variance is not deliberate — nothing distinguishes the four idioms.

**Cost.** Drift with a concrete failure. `MANIFEST_DEPENDENCY_POLICY` honours `NOSTRIG_DEPENDENCY_POLICY` when read through `cmd/bd/root.go:124` and `cmd/manifest/agent_cli.go:317`, and silently ignores it in `dispatch_cli.go:102` and `swarm_cli.go:69`. The whole indexer ignores every legacy alias. `envutil`'s own rule test (`env_test.go:57`, `TestProductionEnvReadsUseCanonicalName`) guards exactly one key — `MANIFEST_ENV` — so nothing catches the rest. Separately, the flag-default form evaluates at command-construction time rather than run time, which changes `cmd.Flags().Changed()` semantics (env-supplied values read as "not changed") and renders resolved local paths into `--help` output.

---

### 6. `med` · S4 · `cmd/manifest/agent_cli.go:56-84`, `internal/bdcompat/output.go:132-160`

**Observed.** Two switch statements over `cliapp.Classify(err)` mapping the same 11-value `ErrorKind` vocabulary (`internal/cliapp/errors.go:18-29`) to the same integers. `bdcompat` handles 10 of 11 kinds; `cmd/manifest` handles 8, has no case for `ErrorNotImplemented` or `ErrorIntegrity`, and writes `130` as a bare literal where `bdcompat` names `ExitCanceled`. The comment at `output.go:22` asserts *"Native Manifest keeps its own separate table"* — but the tables are numerically identical everywhere they overlap.

**Correct shape.** One exported `ExitCode(err) int` in `internal/cliapp/errors.go`, beside the `Classify` it switches on. `bdcompat` keeps only its genuine addition, `ExitNotImplemented = 9`; `cmd/manifest` keeps only `commandExitError` for explicit per-command overrides.

**Cost.** Drift, already realized. `manifest` returns `1` for an unimplemented operation where `bd` returns `9`, and `1` for an integrity failure that `bdcompat` classifies deliberately. The comment claiming a separate table makes the gap read as a decision, so nobody closes it. Adding a twelfth `ErrorKind` requires finding both switches, and only one has a test that would notice.

---

### 7. `med` · S7 · `internal/cliapp/runtime.go`

**Observed.** Seven interfaces declared, each with exactly one production implementation:

| Interface | Line | Production impls | Non-default setters outside `*_test.go` | Verdict |
|---|---|---|---|---|
| `StoreOpener` | `:15` | 1 (`sqliteStoreOpener`, `:29`) | 0 | Mock-only **and bypassed** — see below. |
| `Clock` | `:20` | 1 (`systemClock`, `:26`) | 1 (`cmd/bd/root.go:69`) | Keep: determinism seam with a real caller. |
| `QueueStore` | `:41` | 1 (`*mutationqueue.Store`) | 0 | Mock-only; doc comment concedes it mirrors one concrete type exactly. |
| `MutationQueueFactory` | `:56` | 1 (`durableQueueFactory`) | 0 | Mock-only. |
| `SignerResolver` | `:61` | 1 (`defaultSignerResolver`) | 0 | Mock-only, but a key-handling boundary — keep. |
| `QueuedMutationTransport` | `:71` | 1 (`relayStoredTransport`) | 0 | Keep: the doc comment at `:66-70` names real failure modes only a fake can produce. |
| `MutationMaterializationProbe` | `:76` | 1 (`indexedMaterializationProbe`) | 0 | Mock-only. |

`cliapp.NewRuntime(cliapp.Dependencies{})` — the empty struct literal — appears at 13 production call sites (`cmd/manifest/agent_cli.go:1212,1693,1700`, `cmd/manifest/mutation_queue_cli.go:99,124,154,188`, `cmd/manifest/automation_cli.go:101,120,635`, `cmd/manifest/agent_memory_cli.go:631`, `cmd/manifest/agent_history_cli.go:670`, `cmd/manifest/recurrence_cli.go:118`, `cmd/manifest/dispatch_cli.go:246`, `cmd/manifest/interchange_client.go:15`, `cmd/manifest/identity_daemon_cli.go:59`, `internal/api/graphql/config.go:234`). Only `cmd/bd/root.go:69` supplies a field.

Worse, `StoreOpener` is bypassed. Eighteen `cmd/manifest` sites call `indexsqlite.OpenReadOnly` directly rather than going through the seam — `automation_cli.go:230,259,331`, `agent_cli.go:1204`, `molecule_cli.go:58,214,412,492`, `dispatch_cli.go:157`, `backup_cli.go:262`, `swarm_cli.go:85`, `formula_cli.go:209`, `hygiene_doctor_cli.go:181`, `hygiene_stats_cli.go:124`, `automation_planning.go:32,296,317,355`, and `internal/api/graphql/config.go:168`.

**Correct shape.** Keep `Clock`, `SignerResolver`, `QueuedMutationTransport` — each has a stated reason. Collapse the rest: `NewRuntime()` with no argument (or functional options for the three that survive), letting the 13 `Dependencies{}` literals disappear. Either route the 18 direct `OpenReadOnly` calls through `Runtime.WithIndexedStore` (`internal/cliapp/indexed.go:79` already defaults a runtime for exactly this) or drop `StoreOpener`.

**Cost.** Churn and a misleading contract. An interface that one type implements and no production caller varies is a rename tax: `QueueStore` restates twelve `*mutationqueue.Store` method signatures, so every queue method change is a three-file edit. `Dependencies{}` at 13 sites is pure noise that reviewers must read past. And `StoreOpener` is the worst case of all — the abstraction exists, is paid for in indirection, and 18 of 19 call sites ignore it, so it neither hides the dependency nor centralizes it.

---

### 8. `med` · S4 · 14 files

**Observed.** "Trim, drop empties, dedupe a `[]string`" is implemented fourteen times. Byte-for-byte equivalent: `cliapp.CleanStrings` (`internal/cliapp/signer.go:244`), `cmd/manifest/main.go:1213` `cleanStrings`, `cmd/manifest/nip34_cli.go:341` `uniqueStrings`, `internal/converter/pipeline.go:349` `dedupeStrings`, `internal/beads/relay_backend.go:374` `cleanStrings`, `internal/taskfabric/sync.go:440` `cleanStrings`. Subtly different: `internal/api/graphql/readiness.go:116` (no trim, keeps empties), `internal/beads/import_executor.go:288` (adjacent-only, assumes pre-sorted), `internal/bdcompat/read_args.go:188` `cleanList` (also comma-splits) and `:201` `dedupeStrings` (also sorts), `internal/importinterchange/vendor.go:530` `cleanVendorStrings` (sorts, does *not* dedupe), `internal/history/replay.go:478`, `internal/taskmodel/model.go:684` `cleanUnique` (errors on duplicates), `internal/bdcompat/config.go:271` `appendUnique` (O(n²), order-preserving).

**Correct shape.** `cliapp.CleanStrings` for order-preserving, `indexstore.SortedUniqueStrings` (`internal/indexstore/types.go:818`) for sorted — both exported, both already cross-package consumers (`internal/beads/import.go:832` uses the latter). The variants that differ semantically should say so in their name and call the shared one underneath.

**Cost.** Cognitive load and a silent correctness trap. Six of these are identical, so a reader must diff them to learn that. The ones that are *not* identical share names with the ones that are: `dedupeStrings` in `bdcompat` sorts and `dedupeStrings` in `converter` does not; `cleanVendorStrings` looks like `cleanStrings` and leaves duplicates in. Moving a call site between packages changes behaviour without changing the call.

---

### 9. `med` · S5 · `internal/importinterchange/vendor.go:485-516`, `:518-528`

**Observed.** `vendorText` walks Atlassian Document Format by hand over `any`. When the walk produces nothing, it falls through to `b, _ := json.Marshal(v); return string(b)` (`:514-515`) — the error discarded, the raw JSON returned. That value becomes `Task.Description` (`vendor.go:391`), `Project.Description` (`:358`), and `Comment.Body` (`:404`).

`normalizeVendorTime` (`:518`) tries three layouts and, on failure, `return v` — the unparsed string (`:527`).

**Correct shape.** Refuse. Every other decode failure in this file returns an error with the offending issue key (`:120`, `:198`, `:206`, `:290`) — the file already knows how to say "Jira issue %s: %w". The correct shape is the one the surrounding code already uses. For the timestamp path, `taskmodel.normalizeTime` (`internal/taskmodel/model.go:709`) is the repo's own precedent: parse, or return an error naming the bad value.

**Cost.** Security-adjacent and unrecoverable. An import writes signed, published task data. An ADF description whose shape the hand-rolled walk does not cover becomes a wall of raw JSON in a public task body — and because the fallback succeeds, the dry-run plan shows it as a normal import. An unparseable timestamp flows into `due_at`/`created_at` as arbitrary text. "Never fails" here means "always produces something", and something is what gets signed.

---

### 10. `med` · S5 · `internal/beads/import.go:495-503`

**Observed.**

```go
priorJSON, _ := json.Marshal(prior.Issue)
currentJSON, _ := json.Marshal(record.Issue)
if !bytes.Equal(priorJSON, currentJSON) || !maps.Equal(prior.Presence, record.Presence) {
    ... "duplicate_disagreement" ...
}
```

`taskmodel.IssueDocument` has a custom `MarshalJSON` (`model.go:264`) that returns an error for an invalid priority. Both errors are discarded, so two unmarshalable documents both yield `nil` and `bytes.Equal(nil, nil)` reports them as agreeing. The same discard pattern recurs at `:722-723` inside `mergeImportedIssue`.

**Correct shape.** `taskmodel.MaterialEqual(a, b)` (`internal/taskmodel/model.go:998`) — the package's own document-equality primitive, which normalizes first and returns `false` when either side fails to normalize. `taskmodel.MaterialRevision` (`:988`) is the digest form.

**Cost.** False confidence in a diagnostic whose whole job is to catch disagreement. The import planner reports "duplicate issue records disagree" as an `ImportSeverityError` that blocks execution; the case it most needs to catch — two malformed records — is the one it reports as clean. Hand-rolling the comparison also bypasses `MaterialEqual`'s deliberate exclusion of `created_at`/`updated_at` (`model.go:1012`), so two byte-identical imports minutes apart can be flagged as disagreeing.

*(Related, not separately scored:* `mergeImportedIssue` (`:720-753`) merges two typed structs by marshalling both to JSON, copying `map[string]json.RawMessage` keys named by a `presence map[string]bool`, and re-decoding. The correct shape — per-field pointers or a generated merger — is **larger** than what exists; flagged as **needs review** rather than a finding.*)

---

### 11. `med` · C2/S1 · `internal/api/graphql/resolvers_read.go`

**Observed.** `(*queryResolver).read` (`:36`) returns `(any, IndexSnapshotV1, error)`. Every one of the 23 resolvers that calls it then writes the same four lines:

```go
result, ok := raw.(taskfabric.TaskReadResult)
if !ok {
    return TaskResultV1{}, mistyped("task/get", raw)
}
```

`mistyped` (`:117`) is called 23 times. The concrete type is statically known at every single call site.

**Correct shape.** A package-level generic — `func read[T any](ctx context.Context, r *queryResolver, call readCall) (T, IndexSnapshotV1, error)` — pushing the assertion into one place. `go.mod:3` declares `go 1.25.0`; generics have been available since 1.18.

**Cost.** ~92 lines of mechanical ceremony, and a runtime failure mode where a compile-time one would do. `mistyped` produces `CodeInternal` — a 500 — for what is a type mismatch between two files in the same binary. Adding a resolver means remembering to write the block; forgetting it is a panic rather than a compile error.

*The `map[string]any` params in this file are **not** a finding: `read` is a generic dispatcher into a registry-driven method, and the parameter object is genuinely open there. The same applies to `internal/api/graphql/mutations.go` — `decodeMutationParams` (`:494`) receives arbitrary client JSON for an arbitrary registry method and validates it against `descriptor.Parameters` (`:545`). That is the right shape; the 19 `any` hits there are the boundary doing its job. Likewise `internal/bdcompat/task_args.go`: `CreateArgs`/`UpdateArgs`/`LifecycleArgs` **are** the concrete structs, and `map[string]any` appears only on the last hop into `TaskParams`. Of the seven clusters named in the audit brief, four are correctly shaped.*

---

### 12. `med` · S1 · `internal/converter/pipeline.go:340-347`, `cmd/manifest/main.go:96,126`

**Observed.**

```go
func defaultRelays() []string {
	// Sensible defaults; users can override/extend with --relay.
	return []string{"wss://relay.damus.io", "wss://nos.lol", "wss://relay.nostr.band"}
}
```

Reached whenever `FetchOptions.Relays` is empty (`pipeline.go:74-77`). And `manifest fetch` (`main.go:96`) and `manifest publish` (`main.go:126`) pass `relays` straight through **without** `relaysWithEnv` — unlike `migrate` (`:199`), `claim` (`:350`), `assign` (`:417`), `update` (`:528`), and `serve` (`:861`), which all call it.

**Correct shape.** `cliapp.RelaysWithEnv` (`internal/cliapp/signer.go:231`), already wrapped as `relaysWithEnv` at `cmd/manifest/main.go:1198` and used by six sibling commands. `manifest fetch` should call it like everything else, and `defaultRelays` should be deleted rather than promoted — a repository with no configured relay is a configuration error, and every other command in the binary treats it as one.

**Cost.** Security surface and inconsistency. `NOSTR_RELAYS` configures every Manifest command except `fetch` and `publish`; an operator who sets it and runs `manifest fetch` silently queries three third-party public relays instead, disclosing the repository `d` tag and owner pubkey they are interested in to operators they never named. The comment "users can override" understates it: they cannot opt out via the mechanism every other command respects.

---

### 13. `med` · S2 · `internal/developmentautomation/purity_test.go` (+4 siblings)

**Observed.** `TestDevelopmentAutomationHasNoPrivilegedImports` (`:13`) reads its own directory, `parser.ParseFile(..., parser.ImportsOnly)` each non-test `.go` file, and fails if any import path `strings.Contains` one of `"/api/"`, `"/graphql"`, `"/daemon"`, `"/localdaemon"`, `"/manifestapi"`, `"/coordination"`.

Four near-identical files exist elsewhere — `internal/notification/purity_test.go` (145 lines), `internal/intake/purity_test.go` (143), `internal/tasktemplate/purity_test.go` (131), `internal/savedview/purity_test.go` (104) — 560 lines total, each with its own inlined forbidden list and its own copy of the walk. Three of them additionally `strings.Contains` the raw source text for `"time.Now("`, `"rand."`, `"os.Getenv("` (e.g. `tasktemplate/purity_test.go:78`). There is no `.golangci.yml` in the repo, and `make check` (`Makefile:531`) runs `go vet` only.

**Correct shape.** One shared, itself-tested helper in `internal/testsupport`, driven by a per-package table. The repo already has the model: `internal/testsupport/secretscan` (`secretscan.go:69` `Assert`, `:85` `Scan`) is exactly this pattern, complete with a meta-test that a scan which read nothing is a failure (`secretscan_test.go:126`). For the import rule specifically, `go list -deps ./internal/developmentautomation` is the shape that answers the question actually being asked.

**Cost.** Cognitive load and a rule weaker than it reads. `parser.ImportsOnly` on one directory sees only *direct* imports, so the package can reach a forbidden dependency transitively (e.g. through `internal/integrationsdk`) and the test stays green — it asserts "does not name" where the intent is "does not depend on". The substring match is equally loose in the other direction: `"/graphql"` would fire on an unrelated vendored path. The clock checks scan source *text*, so a comment mentioning `time.Now()` fails and `time .Now()` passes. Five copies means a new forbidden package must be added five times, and drift between the lists is invisible.

---

### 14. `med` · S4 · four files

**Observed.** Converting a P-level to an integer and back exists four times with four vocabularies: `taskmodel.PriorityNumber` (`internal/taskmodel/model.go:720`, `P0..P4` plus `P9`, returns `int32`), `bdcompat.priorityNumber` (`internal/bdcompat/read_args.go:153`, `P0..P4` only, returns `cliapp.Usage` errors), `bdcompat.ParsePriority` (`internal/bdcompat/task_view.go:118`, accepts `0..4` and `P0..P4`, returns the canonical string), and `importinterchange.mappedPriority` (`internal/importinterchange/vendor.go:429-434`, re-derives the `P`-prefix-strip-and-range-check inline). A second pair — `taskmodel.ParsePriority`/`PriorityString` (`model.go:940,958`) and `nostr.ParsePriority`/`PriorityString` (`internal/nostr/publisher.go:729,747`) — duplicates the proto conversion outright.

**Correct shape.** `taskmodel.PriorityNumber` and `taskmodel.PriorityString` are the canonical pair; `taskmodel` is the package that owns the priority vocabulary and is imported by all three consumers already. `bdcompat` keeps only its genuine policy (refusing `P9` as bd input) and calls through.

**Cost.** Drift in a closed vocabulary. `P9` exists in `taskmodel` and `nostr`, is rejected by `bdcompat.ParsePriority`, is silently treated as "unmapped" by `mappedPriority`, and `bdcompat.priorityNumber` returns an error for it — four different behaviours for one value. Adding a priority level means finding six functions.

---

### 15. `low` · S9 · `internal/importinterchange/vendor.go:44,151,266,642`, `asana.go:63`, `shortcut.go:176`

**Observed.** `DecodeVendor(format string, r io.Reader, source string, mapping Mapping)` threads `source` into all five decoders. None of them reads it — each hardcodes its own `Source: LinearSource` / `JiraSource` / etc. Callers pass a filename (`cmd/manifest/import_file_cli.go:96` passes `args[0]`) believing it matters.

**Correct shape.** Delete the parameter from all six signatures.

**Cost.** Low, but it is a lie in a public signature. A caller reading `DecodeVendor(format, reader, "linear.json", mapping)` reasonably concludes the provenance filename is recorded somewhere; it is not.

---

### 16. `low` · S7 · `internal/converter/converter.go:16-21`

**Observed.** `type Converter struct{}` with `NewConverter() *Converter`. All three methods (`:25`, `:70`, `:129`) take a pointer receiver and never read it — the only `c.` uses are `c.convertRepoEpic` and `c.convertRootItem` (`:48`, `:60`), calls to its own methods. One production caller: `pipeline.go:44`.

**Correct shape.** Package-level `converter.Convert(agg)`. Delete the type, the constructor, and the `Pipeline.converter` field.

**Cost.** Low — ceremony that implies per-instance configuration exists. `NewPipeline()` (`pipeline.go:39`) reads as wiring two collaborators when one of them is a nil-sized value.

---

### 17. `low` · C2 · `internal/api/graphql/mutations.go:446`, `:713`

**Observed.** `if existing := strings.TrimSpace(fmt.Sprint(decoded["repo_addr"])); existing != "" && existing != "<nil>" && existing != repository` — formatting an `any` to a string, then comparing against the literal `"<nil>"` to detect absence.

**Correct shape.** `existing, ok := decoded["repo_addr"].(string)` — the value's type is known (the map came from `json.Unmarshal` into `map[string]any`, and `repo_addr` is a string parameter in every descriptor that declares it).

**Cost.** Fragility on a security check. `fmt.Sprint` on a JSON number gives `"7"`, on `true` gives `"true"`, on a nested object gives `"map[...]"` — all of which compare unequal to `repository` and therefore *reject*, which is fail-closed and fine today. But the check depends on `fmt`'s formatting of `nil` being exactly `"<nil>"`, which is a property of the formatting verb, not of the data. It is a magic-string test for a condition Go has a first-class operator for.

---

### 18. `low` · S3/S7 · `internal/importinterchange/vendor.go:446,462,573,586`

**Observed.** Four helpers extract a string from an unknown JSON value, with overlapping and partly circular logic: `vendorName` (`:446`, tries `name`/`label`/`title`/`id`), `jiraRef` (`:573`, tries `key`/`id`/`name`), `linearRefAny` (`:462`, tries `identifier` then delegates to `jiraRef`), `jiraSprint` (`:586`, delegates to both). They exist because six struct fields are typed `any` — `State`, `Priority`, `Assignee`, `Parent`, `Project`, `Cycle` (`:53-58`) — plus `Description`, `Epic`, `Sprint`, `CustomEpic`, `CustomSprint`, and comment `Body` in the Jira block.

**Correct shape.** One named type with a `json.Unmarshaler` — `type vendorRef struct{ ID, Name string }` whose `UnmarshalJSON` accepts a string, a number, or an object — replacing all six `any` fields and three of the four helpers. This is roughly the same line count as what exists and moves the polymorphism to the decode boundary where the shape is decided once.

**Cost.** Cognitive load and near-duplicate divergence. Whether a Linear `state` object with only a `title` resolves depends on which of the four helpers the call site happened to use, and nothing in the type signature says. `linearRefAny` calling `jiraRef` for a Linear field is the tell.

---

### 19. `low` · S9/S3 · `internal/bdcompat/catalog.go:49-61,102`

**Observed.** `WorkItem` — "the sequential implementation item that lands a command", values `ItemContract=1` through `ItemComposition=4` — is a field on the shipped `CommandSpec` (`:102`) and is serialized as `"item"` in the public bd JSON catalog. Its only consumers are `catalog.go:226` (range check), `:262` and `:277`, and `cmd/bd/contract_test.go:120` — and all three behavioural uses reduce to "is `Item == ItemContract`", i.e. "is this a stub".

**Correct shape.** `spec.IsStub()` already exists at `catalog.go:106` and reads `Disposition == DispositionStub` — the actual predicate. Delete `WorkItem`, the constants, and the field.

**Cost.** A build plan's phase numbering frozen into a shipped data contract. All four items have landed, so the field now encodes only project history, but it is JSON-serialized into the bd catalog, so removing it is a contract change rather than a deletion. It also creates a second, weaker way to ask whether a command is a stub, and `validateDisposition` (`:263`, `:276`) has to keep the two in sync by hand.

---

### 20. `low` · S5 · `internal/api/graphql/subscription.go:322-326`

**Observed.** `cursor, _ := r.deps.Secrets.encodeGenerationCursor(...)` — the error discarded, `cursor` then assigned into `GenerationRecordV1.Cursor` (`:328`).

**Correct shape.** Return the error. The sibling path four lines up (`:310-316`) shows the deliberate version: it catches the error from `renderEvidence` and *records the degradation* by setting `evidence.Authoritative = false`, with a comment explaining why a partial answer is still true. The cursor has no such honest degradation — an empty cursor is indistinguishable from "start from the beginning".

**Cost.** Swallowed error with a silent client consequence: a subscriber that receives `cursor: ""` cannot resume and will re-stream from scratch, with nothing anywhere saying why.

---

### 21. `low` · S3 · `sdk/go/manifest/client.go:29-30` vs `:62-64`

**Observed.** `// HTTPClient is optional. Supplying one is how a caller sets timeouts, proxies, and transport limits; this package sets none of those for you.` Thirty-three lines later: `client = &http.Client{Timeout: 30 * time.Second}` — with its own comment saying the opposite.

**Correct shape.** Delete the second clause of the doc comment. (The behaviour is right; only the documentation is wrong.)

**Cost.** Low, but it is a published SDK's godoc telling integrators there is no default timeout when there is a 30-second one — the exact fact a caller reads that sentence to learn.

---

### 22. `low` · S8 · `cmd/manifest/single_active_launcher_rule_test.go:41`

**Observed.** `regexp.MustCompile("(^|[\\s\"'\\[,])serve($|[\\s\"'\\],])")`, compiled inside the test body, matched line-by-line against Dockerfiles, a Compose file, and systemd units, gated by a prefix list of six invocation spellings (`:39`). The launcher count is asserted with a magic `< 4` (`:35`).

**Correct shape.** `gopkg.in/yaml.v3` is already a direct dependency (`go.mod:17`) and is used for config parsing in `cmd/manifest-api/main.go` — parsing the Compose file properly costs nothing extra in dependency terms. Systemd units are INI and Dockerfiles are line-oriented, so those two can stay textual.

**Cost.** Low, and this test is better than most of its kind — the `checked == 0` guard at `:70` is exactly the anti-vacuity check these rules usually lack. But the matcher is shape-blind: a Compose `command: ["manifest", "serve", "--instance-lock", "/x"]` and a `command: manifest serve` with the flag supplied via `environment:` are indistinguishable to it, and the `< 4` threshold turns "someone deleted a launcher" and "someone renamed the deploy directory" into the same failure message. **Needs review** on the YAML half — parsing three formats correctly may be larger than the guard is worth.

---

### 23. `low` · S1 · `cmd/manifest/agent_cli.go:1882`, `internal/converter/pipeline.go:69`

**Observed.** `containsAll(values, required []string) bool` (`agent_cli.go:1882`) is a hand-rolled O(n·m) nested loop. `pipeline.go:69` opens `Export` with `if ctx == nil { return nil, fmt.Errorf("context is nil") }`.

**Correct shape.** `slices.Contains` (stdlib, Go 1.21+) inside the outer loop. For the nil check: delete it — `go vet` already flags nil-context passing, all three callers are in-repo, and no other entry point in `internal/converter` or `internal/cliapp` guards it, so the ceremony is inconsistent as well as unnecessary.

**Cost.** Minimal individually; both are the low end of "code a reader must verify is equivalent to the stdlib".

---

## Top 5

1. **`cmd/manifest` never calls `internal/cliapp/task_mutations.go`.** (Finding 1.) The shared module exists, is documented at length, is tested, and is consumed only by `cmd/bd` — the *compatibility shim*. The native CLI hand-rolls the same parameter maps at `agent_cli.go:804` and `:1473`, and as a direct consequence `manifest task pin`, `defer`, `delete`, `archive`, `duplicate`, and `update --design` never send `expected_frontier_digest`. The lost-update protection that nostrig-675u/gsg6 built applies to `bd` and not to the product `bd` shims onto. **This is the one finding with a live correctness consequence, and it is the layer the other three surfaces should also be entering.**

2. **Three planner interfaces and three `Watcher` fields in `internal/developmentautomation` have zero production implementors.** (Finding 4.) `Planner`, `DecisionPlanner`, and `RevisionedDecisionPlanner` are a superseded generation kept alive entirely by `watcher_test.go:215,267`, along with a live dispatch branch (`watcher.go:139-213`) that production never enters — and which lacks the checkpointing the surviving path has, so anyone who wires up the most primary-looking type gets no idempotency.

3. **34 of 41 `SharedService` rows in the "frozen" bd catalog name Go symbols that do not exist.** (Finding 3.) `cliapp.TaskMutations`, `cliapp.TaskReads`, and nine other namespaces are absent from `internal/cliapp` entirely. The field is validated only as non-empty and is rendered verbatim into the published contract document. The sibling field `ServiceOperation` *is* mechanically bound — which is what makes this drift rather than a known limitation.

4. **The SDK reads the rate-limit backoff out of an English sentence** (Finding 2) — in a codebase whose own error type documents that codes travel in extensions *"rather than being parsed out of a message"* (`internal/api/graphql/errors.go:71`). One `retry_after_seconds` key in `Extensions()` deletes `parseRetryAfterSeconds`, deletes the exported test hook, and un-freezes the refusal wording.

5. **Configuration resolution is spelled four ways in `cmd/manifest` plus nine raw `os.Getenv` bypasses of `envutil`.** (Finding 5.) `NOSTRIG_*` legacy compatibility works for `bd` and `manifest task`, and silently does not for `manifest dispatch`, `manifest swarm`, and the entire indexer. `envutil`'s own rule test guards exactly one variable. Adjacent and cheap to fix alongside it: `manifest fetch` skips `relaysWithEnv` altogether and falls back to three hardcoded third-party public relays (Finding 12).
