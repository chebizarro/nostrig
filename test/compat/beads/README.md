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
| `live` | Build-tagged, real relay stack | Signs and publishes the exact request event `bd --dry-run` emits |

`hermetic` scenarios are untagged and always run. The harness itself never
implements a task transition: coordinated outcomes, cycle rejection, journal
replay, and relay mutation behavior come from the existing services.

## Layout

```
test/compat/beads/
  <name>.scenario.json     one workflow manifest
  input/                   stdin fixtures a step pipes in
  golden/                  expected stream fixtures
  *.go                     the harness (schema, runner, normalize, golden, jsonl)
```

## Manifest format

Manifests are decoded with unknown-field rejection: an unrecognized key is
drift between the corpus and the harness and fails the load.

```json
{
  "schema": "manifest.bd.compat-scenario.v1",
  "name": "solo-lifecycle",
  "tier": "hermetic",
  "backend": { "kind": "seeded-index", "fixture": "shared", "complete": true },
  "criteria": ["a solo agent can drive one issue through its whole lifecycle"],
  "steps": [
    {
      "id": "show",
      "argv": ["--json", "show", "bd-a3f8"],
      "cwd": "sub",
      "stdin_fixture": "input/issues.jsonl",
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

## Permitted normalizations

Normalization is narrow on purpose. A golden that erased volatility with a
blanket regular expression would also erase the regression that changed the
same bytes. Only these kinds exist, each naming the exact field it replaces:

| Kind | Replaces | Precondition |
|---|---|---|
| `workspace-path` | The exact canonical workspace root | The root must appear in the stream |
| `json-pointer` | One declared field of a single JSON object | The pointer must resolve |
| `jsonl-pointer` | One declared field in each record that carries it | At least one record must carry it |
| `rfc3339-field` | One declared timestamp the injected clock cannot fix | The value must parse as RFC 3339 |
| `event-id-field` | One declared event, revision, or evidence identifier | The value must be lowercase hex |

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
go test ./test/compat/beads -run TestCorpus -update
```

* Refresh is **local only**. It fails when `CI` is set, because a job that can
  rewrite the expectations it verifies proves nothing.
* Rewrites are atomic: a fixture is written to a temporary file in the same
  directory and renamed.
* A refresh also reports goldens no scenario references, so a deleted step
  cannot leave residue that makes the corpus look broader than it is.

## Failure artifacts

Failures write captured streams plus sanitized invocation metadata to
`$MANIFEST_COMPAT_ARTIFACT_DIR`, defaulting to `build/compat-failures`.
Secret-bearing environment values are redacted in the record while still being
applied to the command, so an artifact is safe to attach to a build.
