---
name: nostrig-agent
description: Execute authoritative fleet tasks through Manifest. Use whenever an OpenClaw agent starts a work session, selects or claims fleet work, publishes progress or handoff checkpoints, records blockers and evidence, requests validation, or closes accepted work.
compatibility: Requires the manifest CLI, configured relay/repository/author environment, and an environment- or file-backed NIP-46 signer for mutations.
allowed-tools: Bash(manifest:*)
metadata:
  version: "1.0.0"
  owner: "fleet-operations"
---

# Manifest Agent Workflow

Manifest's canonical task event is authoritative. Local Beads files, chat messages,
and dashboards are projections or discussion surfaces. Never edit before an
authoritative claim succeeds.

## Direct board relay lifecycle

For a board workspace, configure `MANIFEST_BOARD_RELAY_URL`,
`MANIFEST_BOARD_OWNER_PUBKEY`, and `MANIFEST_BOARD_GRANT_PUBKEY` (or the
corresponding `board_*` workspace fields) and use the existing signer. Follow
this lifecycle instead of the ContextVM workflow below:

1. Run `manifest task ready --json` (optionally `--role <role>`). Take the task's
   full `coordinate` from that result.
2. Run `manifest task claim --task-id "$coord" --json`. Start work only on
   exit 0 with a `grant_event_id` and a live `expires_at`. Exit 3 means take
   other work. After exit 5, run `task get` before deciding whether to retry;
   exit 7 is incomplete evidence, not an empty board.
3. Report via `manifest task comment add "$coord" --body "$note" --json`, or
   escalate for triage with `manifest task escalate "$coord" --reason "$reason" --json`.
   As foreman, read `manifest task escalations --json` (exit 7 means incomplete),
   then answer with `manifest task comment add` without claiming the task.
4. After merge, run `manifest task close --task-id "$coord" --reason merged
   --acceptance-evidence-id "commit:$merge_sha" --json`. Respect rejection
   reasons (including protected-class review requirements).

Do not supply a ContextVM recipient, base event ID, or a local queue in board mode.

## Required configuration

Configure these outside argv (the matching `NOSTRIG_*` names remain deprecated fallbacks and emit a one-time warning):

- `MANIFEST_AGENT_ID`
- `MANIFEST_REPO_ADDR`
- `MANIFEST_CANONICAL_AUTHORS`
- `NOSTR_RELAYS` or `NOSTR_RELAY`
- `MANIFEST_RECIPIENT`
- `MANIFEST_SIGNER_BUNKER_URL`
- `MANIFEST_SIGNER_CLIENT_SECRET_KEY_FILE` (preferred) or the corresponding
  secret environment variable

Do not place private keys, client secrets, or secret-bearing bunker URLs in
command-line flags, shell history, task notes, checkpoints, evidence IDs, or
NIP-29 messages.

## Formula and molecule work

Treat formulas as bounded declarative data, never commands or expressions. Use `manifest formula validate` before publication and use local-index `formula list`/`molecule cook` for published inputs. After a pour, dispatch only child steps returned by `manifest molecule ready --json`; never dispatch the root epic or ignore incomplete proof. Human decisions use the signed `molecule gate respond` command. Do not assume forge/CI/cross-project gates are satisfied without a configured proof adapter. Use `molecule promote` or `burn` for wisps rather than editing TTL or local projections.

## Mandatory session lifecycle

### 1. Load assigned and ready work at session start

Epics are containers: create them with `manifest task create --type epic`.
Ready lists omit epics and parents with non-terminal children in the loaded
snapshot. Claim individual steps, never the epic.

Run both commands before selecting work. Resolve the agent identity once so the legacy name remains a warned compatibility fallback rather than expanding to an empty assignee:

```bash
if [ -z "${MANIFEST_AGENT_ID:-}" ] && [ -n "${NOSTRIG_AGENT_ID:-}" ]; then
  printf '%s\n' 'warning: NOSTRIG_AGENT_ID is deprecated; use MANIFEST_AGENT_ID instead' >&2
  export MANIFEST_AGENT_ID="$NOSTRIG_AGENT_ID"
fi
: "${MANIFEST_AGENT_ID:?MANIFEST_AGENT_ID is required}"

manifest task list --json --assignee "$MANIFEST_AGENT_ID" \
  --status open --status in_progress --status blocked
manifest task ready --json
```

For dispatcher-managed queues, also run:

```bash
manifest queue list --json --queue backlog
```

Treat `revision`/`event_id` from the response as the only valid precondition for
the next mutation. Never infer a revision from chat or cached local files.

### 2. Claim before editing

Claim selected ready work using the exact revision returned by `get`, `list`,
`ready`, or the queue workflow:

```bash
manifest task claim --json --task-id "$TASK_ID" \
  --base-event-id "$TASK_REVISION" \
  --execution-attempt-id "$ATTEMPT_ID" \
  --agent-session-id "$CONTEXTVM_SESSION_ID" --branch "$BRANCH"
```

The command waits for a correlated authoritative ACK by default. A conflict is
not permission to continue: reload the task and select or negotiate work again.
After a queue reservation, fetch the returned task and claim its current task
revision before editing:

```bash
manifest queue claim-next --json --queue backlog \
  --base-event-id "$QUEUE_REVISION"
manifest task get --json "$TASK_ID"
manifest task claim --json --task-id "$TASK_ID" \
  --base-event-id "$TASK_REVISION" \
  --execution-attempt-id "$ATTEMPT_ID" \
  --agent-session-id "$CONTEXTVM_SESSION_ID" --branch "$BRANCH"
```

### 3. Publish periodic checkpoints

Publish a checkpoint after meaningful progress and before long-running or risky
steps. Reload after every accepted mutation because the ACK returns a new
revision.

```bash
manifest task update --json --task-id "$TASK_ID" \
  --base-event-id "$TASK_REVISION" \
  --checkpoint "Implemented parser and focused tests pass" \
  --evidence-id "commit:$COMMIT_SHA"
```

Checkpoint summaries must say what changed, what was verified, and what remains.
Reference large logs or artifacts by content-addressed evidence; do not embed
them in the task.

### 4. Mark blockers with evidence

Do not leave a blocked task merely described in chat. Record the blocker and at
least one authoritative evidence ID:

```bash
manifest task block --json --task-id "$TASK_ID" \
  --base-event-id "$TASK_REVISION" \
  --reason "Required relay rejects the signed event" \
  --evidence-id "nostr:$EVENT_ID"
```

The block command durably records blocked status, reason, checkpoint, timestamp,
and evidence. Then notify the NIP-29 room with the task ID and resulting event ID.

### 5. Complete the execution attempt and request validation

After implementation and quality gates, complete the durable attempt. Completion
requests review but does not close the task:

```bash
manifest task update --json --task-id "$TASK_ID" \
  --base-event-id "$TASK_REVISION" \
  --execution-attempt-id "$ATTEMPT_ID" --attempt-status completed \
  --attempt-commit "$COMMIT_SHA" --attempt-evidence-id "test:$TEST_EVENT_ID"
```

Reload the returned revision, then publish a checkpoint and set review to
requested. Do not treat your own test run as acceptance.

```bash
manifest task update --json --task-id "$TASK_ID" \
  --base-event-id "$TASK_REVISION" \
  --checkpoint "Implementation complete; requesting validation" \
  --request-validation --reviewer "$REVIEWER" \
  --review-requirement "go test ./..." \
  --evidence-id "commit:$COMMIT_SHA"
```

### 6. Close only after acceptance

Reload the task and confirm authoritative review/quality state. Close only after
the required reviewer or acceptance workflow has approved it, and reference the
acceptance evidence:

```bash
manifest task close --json --task-id "$TASK_ID" \
  --base-event-id "$TASK_REVISION" \
  --reason "Accepted by reviewer" \
  --acceptance-evidence-id "nostr:$ACCEPTANCE_EVENT_ID"
```

If acceptance is absent, leave the task in review/requested state.

### 7. Leave a durable handoff before session end

If the task is not closed, record a handoff checkpoint before ending the session:

```bash
manifest task update --json --task-id "$TASK_ID" \
  --base-event-id "$TASK_REVISION" --handoff \
  --checkpoint "Handoff: current state, verification run, next exact step, risks" \
  --notes "Branch/commit references and any required environment context" \
  --evidence-id "commit:$COMMIT_SHA"
```

The handoff must be sufficient for another agent to resume without relying on
the prior session transcript.

## Policy-scoped memory

Use native memory commands for durable context rather than task notes when the content is not part of one task's audit trail:

```bash
manifest memory remember --json --key build/cache \
  --scope repository --title "Build cache policy" \
  --tag build --tag cache --repo-addr "$MANIFEST_REPO_ADDR" \
  --policy "$MEMORY_POLICY" --policy-event-id "$MEMORY_POLICY_EVENT_ID" \
  "Cache artifacts by toolchain and lockfile digest"
manifest memory list --json --scope repository --tag build --search cache
manifest memory recall --json build/cache --scope repository \
  --scope-ref "$MANIFEST_REPO_ADDR"
manifest memory prime --max-tokens 400 --scope repository --query "build cache"
manifest memory forget --json build/cache --scope repository \
  --scope-ref "$MANIFEST_REPO_ADDR" --repo-addr "$MANIFEST_REPO_ADDR" \
  --policy "$MEMORY_POLICY" --policy-event-id "$MEMORY_POLICY_EVENT_ID"
```

An explicit `--key` updates one stable memory identity; omitting it creates a deterministic content-derived key. Key recall/forget can conflict across scopes, so provide `--scope` and `--scope-ref` rather than guessing. Tags on list/prime use AND semantics. Prime requires exactly one `--max-bytes` or `--max-tokens` budget and never returns partial entries.

Personal and agent memories are readable/writable only by their owner. Repository scope requires current policy authorization and appropriate local roles; team scope requires an explicit team-policy decision. Phase 1 supports plaintext `public` and `internal` only. Never submit private, secret, credential, token, key, or encrypted-required material: encrypted memory and private team memory are Phase 2 work.

Beads memory export/import is intentionally lossy and retains only key/value. Use it for compatibility, not backup of scope, owner, title structure, tags, source references, expiry, sensitivity, or causal history.

## NIP-29 discussion rule

Use NIP-29 rooms for coordination, questions, and concise notifications. Every
task-related room message must reference the authoritative Manifest task ID and,
when discussing a mutation or state, its task/response event ID. A room message
never assigns, claims, blocks, accepts, or closes work by itself.

## Safety and failure behavior

- Use `--dry-run --json` to inspect a command without publishing or waiting for a response. Task dry-runs remain unsigned; memory dry-runs require the configured signer and sign the embedded operation locally so owner, memory ID, and operation ID are final.
- Do not use `--no-wait` when a subsequent action depends on authoritative state.
- Exit `3` means revision/claim conflict: reload and retry from current state.
- Exit `4` means not found; exit `5` timeout; exit `6` remote rejection; exit `7`
  incomplete bounded query. Never act on partial or timed-out results.
- A timed-out mutation may already have been published. Preserve the emitted
  correlation, request, and published event IDs; refetch authoritative task or
  queue state and reconcile the response before retrying. Never blindly republish.
- Preserve returned task, request, response, and evidence IDs in checkpoints and
  handoffs where relevant.
