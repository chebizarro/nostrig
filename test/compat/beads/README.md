# bd workflow compatibility corpus

This directory holds the workflow-level acceptance corpus for the `bd`
compatibility shell: scenario manifests, their input fixtures, their golden
streams, and the harness that executes and compares them.

## What the corpus certifies

It certifies that inventoried Beads 1.0.3 **workflows** run against Manifest
infrastructure, against Manifest's own documented compatibility contract.

It does **not** certify byte or wire parity with upstream bd. Upstream 1.0.3
behavior may inform an authored expectation, but upstream is never executed
here and CI never compares against it. The authoritative contract is
`internal/bdcompat.Catalog().Specs()` in `internal/bdcompat/catalog_specs.go`.

A corpus failure is triaged into exactly one of three buckets:

| Classification | Meaning | Action |
|---|---|---|
| Harness defect | The scenario or the runner is wrong | Fix it here |
| Intentional contract change | Manifest deliberately changed behavior | Refresh the golden locally, explain it in the commit |
| Product gap | `bd` does not do what the workflow needs | **File a bead.** Do not fix it inline and do not weaken the scenario |

## Relationship to the other suites

* `cmd/bd/*_test.go` — per-command unit coverage of the compatibility shell.
* `cmd/bd/testdata/invocations` — representative single-invocation fixtures.
  These are **not** moved or reused here.
* `internal/testsupport/bdfixture` — builds the deterministic seeded index both
  suites read, so the corpus and the unit tests certify the same evidence.
* `test/acceptance` — real service, relay, and journal orchestration.

## Execution tiers

| Tier | Runs | Evidence |
|---|---|---|
| `hermetic` | In process, through the Cobra tree `cmd/bd` builds | Isolated workspace, seeded index, dry-run mutation requests |
| `process` | A real built `bin/bd` | Certifies argv, cwd, environment, stdin, stdout, stderr, exit code across the OS process boundary |
| `live` | Build-tagged, real relay stack | Signs and publishes the exact request event `bd --dry-run` emits. **Not landed yet (`nostrig-9h7`)**; `TestEveryCommittedScenarioHasAnAdapter` rejects a committed live scenario until the harness that runs it exists |

`hermetic` scenarios are untagged and always run. The harness itself never
implements a task transition: coordinated outcomes, cycle rejection, journal
replay, and relay mutation behavior come from the existing services.

## Layout

```
test/compat/beads/
  scenarios/<name>.json      one workflow manifest; the file name is the scenario name
  inputs/                    stdin and file inputs a step supplies
  golden/<scenario>/<step>.stdout|.stderr
  *.go                       the harness (schema, runner, normalize, golden, jsonl)
```

The adapters that execute the corpus live beside the command tree:

* `cmd/bd/compat_corpus_test.go` — the in-process executor and the workspace
  factory that builds each backend profile.
* `cmd/bd/compat_catalog_test.go` — the catalog coverage gate and the stub
  matrix generated from `Catalog().Stubs()`.
* `process.go` and `process_test.go` — the real-process executor and the tier
  that runs the built binary named by `MANIFEST_COMPAT_BD_BINARY`.
* `workspace.go` — the backend-profile builder both tiers share, so a difference
  between them is never a fixture difference.
* `test/compat/beads/corpus_validation_test.go` — everything provable from the
  files alone, with no dependency on `cmd/bd`.

## Committed scenarios

| Scenario | Profile | Certifies |
|---|---|---|
| `solo-lifecycle` | complete-index | One agent reading a task and issuing every lifecycle mutation as a signed request |
| `agent-fleet` | complete-index | Readiness accounting, the dependency graph, annotation traffic, and identical competing claim bases |
| `memory` | complete-index | Offline guidance and the deterministic refusal of coordinator-served memory reads |
| `formula-molecule` | formula-local | Local cooking, proto digest stability, pour request translation, unknown-run reporting |
| `hygiene-preflight` | complete-index | Findings published before exit 8; unproven evidence withheld until qualified |
| `interchange-roundtrip` | complete-index | JSONL on stdout with the report on stderr, and semantic equality across two exports |
| `offline-local` | incomplete-index | Exit 7 qualification rules and a mutation that refuses unproven evidence without writing locally |
| `workspace-bootstrap` | beads-hint-only | `.beads` selects the root, is never read as authority, and is never modified by `setup` |
| `missing-workspace` | empty-workspace | Unconfigured refusals and the onboarding steps that fix them |
| `stub-matrix` | corrupt-manifest | Every cataloged stub failing exit 9 from a workspace whose configuration is poisoned |

Together they cover every row of the disposition catalog: all 47 served rows
and all 12 stubs.

Three more run the built binary as a real process:

| Scenario | Profile | Certifies |
|---|---|---|
| `process-smoke` | complete-index | Same result across the process boundary; stdout and stderr genuinely separate; unknown flag and wrong argument count |
| `process-bootstrap` | empty-workspace | Unconfigured refusal and `setup` initializing a fresh directory |
| `process-stub-matrix` | corrupt-manifest | A stub failing exit 9 in text and JSON as a real process, touching nothing |

Where a process scenario runs the same command against the same evidence as a
hermetic one, `TestProcessTierMatchesTheInProcessTier` requires the two goldens
to be byte-identical. A difference there would be a real finding about argv,
streams, or the environment rather than a fixture difference.

## Backend profiles

| Profile | Workspace |
|---|---|
| `complete-index` | Seeded index with proven coverage plus a strict dependency policy |
| `incomplete-index` | The same evidence without proven coverage |
| `empty-workspace` | A bare directory with no Manifest configuration |
| `formula-local` | `complete-index` plus local formula sources |
| `corrupt-manifest` | An unparseable `.manifest/workspace.json` and a `.beads` sentinel |
| `beads-hint-only` | A `.beads` projection and no Manifest workspace |
| `relay` | Real relay infrastructure; live tier only |

Live scenarios share one coordinator and one relay set, so a scenario that
leaves state behind changes what every later scenario reads. Each owns the
repositories it writes: the round trip owns `{{repo.source}}` and
`{{repo.destination}}`, and a scenario that mutates state outside that story
gets `{{repo.restart}}`. The corpus also restores the coordinator to running
before each scenario and fails a scenario the coordinator did not survive, so a
service that died mid-run cannot be reported as a pass.

## Manifest format

Manifests are decoded with unknown-field rejection: an unrecognized key is
drift between the corpus and the harness and fails the load.

```json
{
  "schema": "manifest.bd.compat-scenario.v1",
  "name": "solo-lifecycle",
  "tier": "hermetic",
  "backend": { "profile": "complete-index", "dry_run": true },
  "criteria": ["a solo agent can drive one issue through its whole lifecycle"],
  "steps": [
    {
      "id": "show",
      "argv": ["--json", "show", "bd-a3f8"],
      "cwd": "sub",
      "stdin_fixture": "inputs/issues.jsonl",
      "env": { "set": { "MANIFEST_ALLOW_INCOMPLETE": "1" }, "unset": ["CI"] },
      "expected_exit": 0,
      "stdout": { "golden": "golden/solo/show.stdout" },
      "stderr": { "empty": true },
      "normalize": [
        { "stream": "stdout", "kind": "json-pointer",
          "selector": "/data/evidence/generation_id", "replacement": "<generation>" }
      ],
      "coverage": [{ "command": "show", "asserts": ["exit", "stdout", "json-envelope"] }]
    }
  ]
}
```

Rules the loader enforces:

* `argv` excludes the executable name.
* Every stream declares either a `golden` or `"empty": true`. Silence is an
  assertion; a missing fixture is never read as "expected empty".
* `cwd`, `stdin_fixture`, and golden paths are relative and may not escape
  their root.
* Environment names must be safe upper-case identifiers, and a variable may
  not be both set and unset.
* Step IDs are unique, and a `semantic_jsonl` reference must name an earlier
  step.
* Every step declares the catalog commands it covers, with assertions drawn
  from `exit`, `stdout`, `stderr`, `json-envelope`, `state`, and
  `semantic-equivalence`. A command may be covered by several steps, but not
  declared twice within one step.
* A declared command must be the leaf the step's argv actually resolves to in
  the real Cobra tree, so a scenario cannot take credit for a command it never
  ran. Command groups are not contract rows and may not be declared.
* Asserting `state` or `semantic-equivalence` requires the step to actually pin
  one, and pinning one requires the matching assertion.

## State assertions

Some of the contract is filesystem behavior rather than output: `bd setup` must
create a Manifest workspace and leave a Beads projection byte-identical, and no
amount of stdout comparison proves that. A step may pin it directly:

```json
"state": {
  "unchanged": [".beads/issues.jsonl"],
  "exists": [".manifest/workspace.json"],
  "absent": ["index.db"]
}
```

`unchanged` files are hashed before the step and compared afterwards, so they
must already exist. Paths are relative to the scenario workspace root.

## Permitted normalizations

Normalization is narrow on purpose. A golden that erased volatility with a
blanket regular expression would also erase the regression that changed the
same bytes. Only these kinds exist, each naming the exact field it replaces:

| Kind | Replaces | Precondition |
|---|---|---|
| `workspace-path` | The exact canonical workspace root | The root must appear in the stream |
| `json-pointer` | One declared field of a single JSON object | The pointer must resolve |
| `jsonl-pointer` | One declared field in each record that carries it | At least one record must carry it |
| `jsonl-pointer` scoped as `type:/pointer` | The same, in one record family only | At least one record of that type must carry it |
| `rfc3339-field` | One declared timestamp the injected clock cannot fix | The value must parse as RFC 3339 |
| `event-id-field` | One declared event, revision, or evidence identifier | The value must be lowercase hex |

A JSONL selector may name the record type it applies to, in the same
`manifest.comment:/id` form a semantic comparison uses for an ignored field.
Scoping only ever narrows a rule: without it, an identity every interchange
record calls `id` could not be erased on the one family whose identity is
per-run without erasing it everywhere.

Arbitrary regular expressions, blanket UUID or hash stripping, array
reordering, diagnostic stripping, and undeclared fields are not available.
JSON is re-encoded canonically after replacement; **JSONL record order stays
significant** unless a step opts into the separate semantic assertion.

## Semantic equivalence

`semantic_jsonl` compares a step's stdout with an earlier step's, for the
export → fresh workspace → import → re-export round trip. It sorts records by
the documented type-and-identity tuple, rejects duplicate identities and
non-object records, drops only the provenance fields the step names in
`ignore_fields`, and compares everything else. It does not define interchange
semantics — `internal/beads` does — it only asks whether two CLI-produced
streams carry the same data.

## Refreshing goldens

```sh
make compat-update
```

which runs both tiers' refresh commands:

```sh
go test ./cmd/bd -run '^TestBDCompatibilityCorpus$' -update
MANIFEST_COMPAT_BD_BINARY=$PWD/bin/bd MANIFEST_COMPAT_REQUIRE_PROCESS=1 \
  go test ./test/compat/beads -run '^TestBDCompatibilityProcessCorpus$' -update-process
```

* Refresh is **local only**. It fails when `CI` is set, because a job that can
  rewrite the expectations it verifies proves nothing.
* Rewrites are atomic: a fixture is written to a temporary file in the same
  directory and renamed.
* A refresh also reports goldens no scenario references, so a deleted step
  cannot leave residue that makes the corpus look broader than it is.

## Quarantined discrepancies

Where the shipped behavior and the frozen catalog disagree about an exit code,
the corpus pins the current behavior and `cmd/bd/compat_catalog_test.go` records
the disagreement in `knownExitDiscrepancies`, naming the bead that tracks it.
That list is not a tolerance:

* A new disagreement is not admitted and fails the gate.
* An entry that stops occurring fails
  `TestQuarantinedExitDiscrepanciesAreStillReal`, so the list cannot outlive the
  bugs it describes.

Fixing one of those product gaps is therefore a visible diff: a golden changes
and a quarantine entry is deleted.

## Failure artifacts

Failures write captured streams plus sanitized invocation metadata to
`$MANIFEST_COMPAT_ARTIFACT_DIR`, defaulting to `build/compat-failures`.
Secret-bearing environment values are redacted in the record while still being
applied to the command, so an artifact is safe to attach to a build.
