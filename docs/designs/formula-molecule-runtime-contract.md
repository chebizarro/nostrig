# Formula and Molecule Runtime Contract

Status: Phase 1 runtime contract frozen. Formula publication, deterministic molecule execution, proof-derived gates/progress, and the wisp lifecycle are implemented.

## Scope and authority

A formula is declarative data. Parsing, validation, normalization, composition, and cooking MUST NOT execute shell commands, plugins, scripts, or expressions. They MUST NOT read environment variables, clocks, random sources, signer state, indexes, relays, or the network. Local component resolution is the only filesystem read performed by the compiler and is confined to an explicit canonical formula root.

This contract defines strict formula documents, local cooked proto artifacts, authorized publication, deterministic molecule task materialization, proof-derived progress/readiness, and bounded wisp lifecycle mutations. It never treats formula data as executable code. The explicit deferrals are listed at the end of this document.

Formula variable values are not secrets. Values can be rendered into later signed task state and durable command journals. V1 therefore has no secret or sensitive variable mode. Adapter configuration rejects common credential field names recursively.

## Formula source

The wire schema is `manifest.formula.v1`. Required root fields are:

- `schema`
- `formula_id`
- `name`
- `category`, one of `work`, `swarm`, or `patrol`
- one or more `steps`

Optional root fields are `revision`, `description`, `variables`, `dependencies`, and `components`. Unknown fields and duplicate keys are errors.

Variables use the closed types `string`, `integer`, `boolean`, and `string-list`. A variable is required or has a typed default. An optional variable without a default is invalid. Defaults are canonical JSON values and are included in semantic identity.

Steps have a static `key`; template-capable `title`, `description`, `acceptance_criteria`, `design`, `queue`, `labels`, `skills`, and `spec_ids`; and static `issue_type` and `template_id`. Empty `issue_type` normalizes to `task` in the cooked proto. Identity fields cannot contain substitutions.

Dependencies identify a dependent `step` and prerequisite `requires`. Omitted `relation` normalizes to `blocks`; otherwise the relation must be in the frozen dependency vocabulary. Both endpoints must resolve to flattened steps and the complete flattened graph must be acyclic.

A dependency may carry one gate. Gate keys are static. Modes are `human`, `timer`, `ci`, `forge`, or `cross-project`. Human gates have no mutable decision in a formula. Timer gates contain an integer `not_before` or an entire typed substitution that renders to an integer. Adapter gates contain bounded canonical JSON configuration and no credential-like field names.

## Strict decoding and limits

The source limit is 256 KiB. JSON rejects duplicate keys, unknown fields, trailing values, excessive depth, and excessive nodes. Numeric variable values are checked against their declared type and integers are signed 64-bit base-10 values.

YAML is parsed with `gopkg.in/yaml.v3`, inspected as a node tree before conversion, and then passed through the same strict JSON-shaped decoder. YAML aliases, anchors, merge keys, custom tags, duplicate mapping keys, non-string mapping keys, floats, timestamps, multiple documents, excessive depth, and excessive nodes are rejected.

Limits are checked before component resolution or recursive compilation:

- document depth: 32
- document nodes: 65,536
- variables across the flattened composition: 64
- flattened steps: 256
- flattened dependencies and gates: 2,048
- components across the flattened composition: 32
- composition depth: 8
- step, component, and variable keys: 128 bytes
- rendered scalar field: 16 KiB
- canonical cooked proto: 192 KiB

Errors use stable codes including `formula_decode`, `formula_unknown_field`, `formula_limit_exceeded`, `formula_composition_cycle`, `formula_revision_mismatch`, `formula_dependency_cycle`, `formula_path_escape`, `variable_missing`, `variable_type_mismatch`, `substitution_invalid`, and `proto_digest_mismatch`. Context cancellation remains a Go context error rather than a domain result.

## Composition

Source-only components may specify `path`; publishable formulas may specify only `formula_coordinate` plus an exact `revision`. A component specifies exactly one source form, a static alias, and optional typed bindings.

A local path is resolved relative to the containing formula. The configured formula root and candidate are canonicalized through symlinks, and the canonical candidate must remain within the canonical root. Local paths never enter a kind-30910 formula entity.

Component step keys are prefixed with `alias.`. Nested aliases compose with dots. Variables left unresolved by a component are qualified by the same alias. Component bindings may bind a child variable to a parent variable without reading any ambient state. Composition cycles are detected by canonical source identity and report a deterministic path.

Both per-document and flattened collection limits apply. Reordering variables, steps, dependencies, or components does not change semantic identity.

## Substitution language

`${name}` is the only interpolation form. `$${` emits a literal `${`. Other dollar characters are literal.

Scalar variables render as their UTF-8 string, canonical base-10 integer, or lowercase `true`/`false`. A `string-list` variable is valid only as an entire list element and expands in place. Unknown variables, malformed substitutions, type mismatches, and unused supplied bindings fail closed.

Cooking may leave required variables as typed slots in a reusable proto. Substitution is non-recursive: if a supplied string contains `${other}`, those bytes remain literal data and are not evaluated again. A later pour must resolve every remaining typed slot.

Non-recursion holds across renders, not only within one. A molecule is rendered twice — cooked, then poured — so a cooked proto is not final text: it is final text plus the typed slots cooking left, and it is still written in this language. Cooking therefore emits literal data escaped: `$${` stays `$${`, and a substituted value containing `${` is escaped so the pour reproduces its bytes exactly. Only a remaining declared slot is a live reference in a proto. Pouring is the final render: it resolves the slots, turns `$${` into a literal `${`, and nothing renders its output again.

A consequence worth stating: an escaped literal and a slot are spelled differently in a cooked artifact even though they are spelled the same in the source, so two protos that differ only in that distinction have different digests.

## Canonical identities and local artifacts

A canonical formula sorts variables by name, steps by key, dependencies by `(step, requires, relation, gate key)`, and components by alias. `revision` is lowercase SHA-256 of canonical `FormulaV1` JSON with `revision` cleared. A caller-supplied non-empty revision must match.

Cooking emits `manifest.formula-proto.v1` containing:

- root formula ID, revision, and category
- sorted component revision provenance
- remaining typed variable slots
- canonical supplied/default bindings
- fully flattened, alias-qualified steps and dependencies

It contains no run ID, task IDs, timestamps, repository mutations, signer information, relay data, or progress state. `proto_digest` is lowercase SHA-256 of canonical proto JSON with `proto_digest` cleared. Collections are emitted deterministically and the digest is verified whenever an artifact is read.

`manifest formula validate <file|->` accepts strict YAML or JSON, typed repeatable `--var name=json-value`, and an optional `--formula-root`. Stdin and filenames without a recognized extension require `--format`.

`manifest molecule cook <file|formula-coordinate>` cooks local files or an exact published `--revision`. Published coordinates resolve only from the active local SQLite index and never fall back to a relay. `--out` writes atomically; otherwise the artifact is placed in the workspace `.manifest/protos` store.

## Publication and indexed authority

`manifest formula publish <file|->` rejects local-path components, strictly normalizes the declarative source, builds and signs the kind-30910 Formula entity locally, and submits that signed entity through `formula/publish`. The command signer and entity signer must match. The service verifies NIP-01 identity/signature, schema, repository, revision, ACL, and expected-event CAS, then journals and publishes the exact unchanged event. Formula publication creates no protocol operation, checkpoint, V2 projection, or materializer state.

Formula, molecule-run, and gate-state projections are disposable and generation-scoped; verified raw events and authorization evidence remain durable. Formula selection is deterministic by `(created_at,event_id)`. Molecule runs reject plan changes and non-monotonic lifecycle revisions. Gate proof revisions bind the causal maximal frontier, deterministic winner, and decision. Repository coverage and open gaps qualify every offline read.

`manifest formula list` is local-index-only, supports exact formula ID/category filters, emits `nostrig.formula-list.v1`, and rejects incomplete evidence unless `--allow-incomplete` is explicit.

## Persistent molecule pour and recovery

`manifest molecule pour <proto-file|proto-digest>` requires a stable instance key, final typed bindings, repository policy evidence, and a ContextVM recipient. Persistent mode is the default. `--wisp --ttl <duration>` creates a TTL-bound run and gives the root and every child the same signed `expires_at`; expiration affects readiness but does not itself rewrite task state. The same repository and instance key derive the same run ID. Re-pouring the same plan returns the durable group, while changed inputs under that instance key fail with `molecule_plan_conflict` before new signing.

A pour validates the complete proposed hierarchy and dependency graph before journaling. It reserves requested display aliases in one index transaction, signs real task operations/checkpoints/V2 projections through the normal task mutation planner, and records a journal-v5 mutation group with its dependency proof and immutable bundle order:

1. lifecycle `preparing` MoleculeRun entity;
2. root epic;
3. child tasks sorted by step key;
4. lifecycle `active` MoleculeRun entity.

Only one bundle is active at a time. The active run cannot enter the outbox until every task bundle reaches its normal publication and compatibility quorum. A crash resumes from the durable active bundle using the exact signed events. Partial visibility is deliberate: observers may see the preparing run and a prefix of real tasks, but the API does not report success until the active entity and response are complete. Operator retry republishes the same signed bytes; it does not claim relay-atomic rollback.

`manifest molecule show <run-id|instance-key>` reads only the active local SQLite generation and emits `nostrig.molecule-show.v1` with the exact run entity plus generation, completeness, and gap evidence. Incomplete evidence is rejected unless `--allow-incomplete` is explicit.

## Gates and proof-derived run analysis

Human formula gates are emitted with `response_required:true`, embedded `pending` state, stable run/gate IDs, and no response body. `manifest molecule gate respond <run> <gate-id> --decision approved|rejected` signs a `gate/respond` operation locally. The service requires the command signer to equal the operation signer, validates run-edge identity, authorization capabilities, exact gate proof revision, and causal frontier, then journals and publishes the unchanged operation. Exact duplicates are idempotent; stale or non-causal corrections fail with `gate_proof_conflict`.

The readiness engine resolves response-required human gates only from complete indexed gate proofs in the same active generation as the task graph and MoleculeRun. Approved satisfies, rejected is unsatisfied, and missing/invalid/incomplete evidence is unresolved. Exclusion reasons expose only the proof revision, not response content. Legacy human metadata retains its embedded-state semantics. Timer gates compare `not_before` only with the caller-supplied UTC evaluation time. CI, forge, and cross-project modes remain fail-closed when no proof adapter is configured.

`manifest molecule progress <run>` and `manifest molecule ready <run>` are offline reads. One index transaction supplies the run, graph, coverage/gaps, and gate rows. `progress` reports proof coordinates, declared lifecycle, derived state, counts, structural findings, missing tasks, and sorted per-step readiness. `ready` reuses that exact readiness evaluation and partitions only child steps; the root epic is never dispatchable. Incomplete evidence is reported and uses the standard incomplete exit unless `--allow-incomplete` is explicit. Ordinary task progress never republishes a MoleculeRun entity.

Derived states are `preparing`, `active`, `complete`, `expired`, `burning`, `burned`, `promoted`, `partial`, and `invalid`. Completion depends only on every child being completed or policy-accepted canceled; root status cannot manufacture completion.

## Wisp lifecycle and cleanup

`manifest molecule promote <run>` is valid only for an unburned wisp. It journals normal signed task mutations clearing `expires_at` from every non-deleted run task, preserves terminal status, and publishes a promoted persistent MoleculeRun with no expiry. `manifest molecule burn <run>` works for persistent runs and wisps: it publishes `burning`, emits sorted normal protected cancel mutations for every nonterminal root/child, skips completed or already canceled tasks, and publishes `burned`. Both commands require exact run event/revision, generation, plan digest, and task compatibility revisions. Their mutation groups are bounded, crash-safe, CAS-serialized per run, and idempotent on replay.

`manifest serve` repairs pending journal groups before starting expiry discovery. The bounded sweeper scans active projections on startup and at a configurable interval, derives a deterministic burn request ID from run ID plus expiry, and sends cleanup through the coordination signer and the same signed mutation-group journal/outbox pipeline. It never edits SQLite, purges history, or schedules recurrence. A partial burn is resumed from the journal; an expired preparing/active wisp is rediscovered after restart.

## Frozen boundaries and explicit deferrals

The final touch set is additive: kind-30910 typed Formula/MoleculeRun entities and gate operations; V3 `template_id`; dependency group validation and snapshot reuse; generation-scoped formula/run/gate projections in SQLite migration 0009; taskfabric journal-v5 groups; and the native formula/molecule CLI. Task operation families, task reducer behavior, and V2 projection semantics are otherwise unchanged.

The following remain explicitly out of scope:

- the `bd` shim and `nostrig-4ye`;
- bond and distill;
- CEL or arbitrary executable expressions;
- patrol or recurrence scheduling;
- marketplace, remote sharing, and formula discovery;
- forge, CI, and cross-project adapter implementations;
- offline or cross-host atomic pour guarantees; and
- purging published wisp history.
