# TaskFlow one-time migration

No live `PROJECTS.md` or `tasks/*-tasks.md` TaskFlow data was present under
`/Users/bizarro/Documents/Projects` when this importer was implemented. The
parser is therefore covered by format fixtures.

Preview the migration:

```bash
manifest import taskflow \
  --source /path/to/taskflow \
  --canonical-author <hex-pubkey> \
  --dry-run \
  --report taskflow-migration-report.json
```

Publish the migration with the production signer and relay configuration:

```bash
manifest import taskflow \
  --source /path/to/taskflow \
  --relay wss://relay.example \
  --signer-bunker-url 'bunker://...'
```

The importer reads the project table in `PROJECTS.md` and either task tables or
checkbox lists in `tasks/*-tasks.md`. It maps TaskFlow status names to
`open`, `in_progress`, `blocked`, `closed`, or `deferred`. Priority names
and P-levels map to P0-P4; parking-lot or unscheduled work maps to the fleet P9
convention. Notes become comments and explicit checkpoint fields become native
task-model-v2 checkpoints.

Task and child-record IDs are deterministic. After a successful publish, the
import state file records content hashes; unchanged re-runs are skipped and
changed records publish replacements at the same canonical coordinates.
`--dry-run` never writes this state. The default location is `.manifest/taskflow-import-state.json`; an existing `.nostrig/taskflow-import-state.json` is reused as a compatibility fallback.

## Legacy Beads comment cutover

Legacy Beads/task-state-v2 issues can contain comment bodies embedded in the issue event. Migration plans each embedded record as an internal V3 comment create with import source `cascadia.task-state.v2`, a stable import batch/source ID, and the legacy author and creation time recorded as asserted provenance. Requests are ordered deterministically by asserted time (missing first), source ID, then task ID, and must run sequentially through the ordinary durable comment bundle publisher because each accepted import advances the compatibility base event.

Do not replace a legacy compatibility event with a body-free V2 projection until every embedded comment is either visible as an accepted V3 import with the matching task/source ID or the original legacy export remains separately readable. Duplicate source identities fail migration. This cutover rule prevents the V2 compatibility policy—`comment_count` only, never bodies—from making unimported history unreadable.

Beads JSONL export joins the retained embedded comments with the active-generation V3 projection. Imported comments preserve asserted author/time, deleted comments are omitted, and V3 notes appear as ordinary Beads comments because the frozen JSONL contract has no note mode. Threading, revision/moderation history, evidence, deletion provenance, and migration signer/source remain available through the rich V3 comment query rather than ad hoc JSONL metadata.

After the migration report has been reviewed and the publish succeeds, **Manifest
is authoritative**. The TaskFlow files must be made read-only or retired for
fleet work. This command is not a synchronization service and must not be used
to create permanent TaskFlow/Beads/Manifest three-way synchronization.
