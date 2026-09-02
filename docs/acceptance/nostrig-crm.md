# Manifest (`nostrig-crm`) final three-agent acceptance

**Status:** PASS

**Executed:** 2026-09-02 (America/Los_Angeles), three consecutive runs

**Command:** `make acceptance-three-agent`
**Automated test:** `TestFinalThreeAgentLiveAcceptance` (build tag `manifest_acceptance`; legacy `nostrig_acceptance` also supported)

## Infrastructure

The run used the disposable harness from `test/acceptance/compose.yaml`:

- three clean `scsibug/nostr-rs-relay:0.9.0` containers at
  `ws://127.0.0.1:17001`, `:17002`, and `:17003`;
- clean Docker relay volumes for every run;
- Manifest `taskfabric.Serve` running in-process with a durable temporary command
  journal and outbox;
- a required publish acknowledgement quorum of two of three relays;
- five ephemeral local `PrivateKeySigner` identities: the Manifest ceremony
  service, the coordinator that arbitrates claims, Stew, Netward, and Gus;
- a second in-process `taskfabric.Serve` for the coordinated-claim proof, with
  its own repository, its own published kind-30910 policy, and its own journal,
  outbox, materializer state, and index.

The final unattended scenario did not start Signet. The engineering brief explicitly
permits local test-signer identities for this live environment; the separate
`acceptance-signet` target remains available for Signet protocol checks. The
Darwin arm64 host ran the relay's linux/amd64 image through Docker emulation.

## Scenario evidence

The automated test executed all 14 contract steps:

1. Stew created, assigned, and queued the task.
2. Netward independently listed the assignment and durably acknowledged it.
3. and 4. Coordinated claiming was proved against a real coordinator: three
   agents claimed one unassigned task simultaneously, exactly one received a
   confirmed grant, and the two refusals (conflict code `-32009`) each named the
   winning grant, lease, worker, and expiry. A later claim lost to the same
   durable grant, and `task/release` freed the task so the next claim was granted
   a new lease. The winner differs between runs; the property does not.
5. Netward emitted progress and blocked checkpoints with evidence.
6. Stew resolved the blocker and Netward resumed.
7. Netward completed the attempt and requested Gus review.
8. Gus published signed PSTF audit evidence; relay-backed quality projected
   `passing`.
9. Netward's unauthorized close was rejected with `reviewer_required`;
   canonical state remained unchanged.
10. Gus's authorized close passed reviewer and quality gates.
11. Fresh Stew, Netward, and Gus list projections returned the same revision and
    normalized task digest.
12. Manifest was restarted with its journal/outbox, and relay 3 was stopped and
    restarted mid-flow while two-relay quorum continued.
13. After another Manifest restart and cursor rewind, every one of the original
    signed ephemeral commands was republished. Subscribe-before-replay observers
    received the identical durable cached response event for every command.
14. Final canonical state, history, queue, responses, journal, authorization
    audit, and evidence were verified as correct and non-duplicated.

Final PASS line:

```text
PASS nostrig-crm task=nostrig-crm-1788319106095401000 revision=93675a583168415e245e219f2f093e67e95b52a339d908fb49a76772968171fc digest=5ded6d7f5da45c40dc55a2b05b527fccff3635726cf57d30a303c05f66cf7181 commands=12 responses=12 audit=12 denied=1 checkpoints=5 queue_members=1 quality_event=25c65118b2d8fc70502f2c30b1c167ab7bf4533073b1d8fff8905ae7c9e3d05d
```

The ceremony carries twelve commands rather than fourteen because the two claim
commands are now issued against the coordinator that can actually arbitrate them,
and are counted in its own journal and audit.

The complete console transcript is written locally to
`build/manifest-crm-acceptance.log` on each run; `build/` is intentionally
ignored because IDs and temporary paths are regenerated.

## Quality gates

After the final live run, `make test-full` passed: unit/integration tests, `go vet`,
race tests, both bounded ContextVM fuzz targets, the three-agent contract test,
and acceptance smoke tests were all green.

## Defects exposed and fixed

The live exercise found and fixed small underlying issues rather than weakening
the scenario:

- an already assigned worker could not claim its own dispatched task;
- dispatch-attempt state could not transition from `dispatched` to `running`;
- identical multi-relay command deliveries could publish duplicate responses;
- post-restart replay needed per-process relay fan-in deduplication while still
  returning the durable cached response;
- quality projection relied on a non-standard multi-character `#project`
  relay filter instead of trusted-author/kind retrieval plus local project
  validation.

The test also uses bounded relay-consistency barriers and deterministic latest
replaceable-event selection, matching production projection semantics.

## Coordinated claiming (`nostrig-uh7`)

The earlier run above predates the coordination contract: at that time a claim
was an unqualified compare-and-swap, and the ceremony's step 3 passed without a
coordinator. Claiming later became coordination-only -- a grant is derived from
V3 materializer state and issued by the single coordination epoch authority a
published policy names -- and this suite configured none of it: no dual-write, a
repository coordinate whose owner is not a public key, and no published policy.
Every claim was refused as unconfigured, and the suite had been red rather than
proving the criterion it was cited for.

It now stands up a coordinator that satisfies all three requirements and proves
claim arbitration and release against it, live. The ceremony service is
deliberately left on the compatibility path: three of the fields it records --
agent sessions, reference-only evidence artifacts, and a required-but-undecided
quality gate -- have no representation in the frozen V3 operation vocabulary, so
running the ceremony under dual-write would have meant deleting assertions
instead of proving a claim. Those gaps are named in the parity report's open-gaps
section.
