# Slop remediation — working plan

Source of truth for findings: the seven reports in `docs/reviews/slop-*.md`.
Issue tracker: `bd show <id>` for every ID below.

## Ground rules for every work item

- **Fix by subtraction.** delete > inline > call an existing primitive >
  implement the missing feature > (last resort) new abstraction.
  Net lines should go down.
- **Do not add slop while removing slop.** No new wrappers, no new util
  packages, no new config flags, no one-line forwarders left behind where a
  duplicate used to be, no drive-by reformatting of untouched files.
- **Behaviour is preserved** unless the issue explicitly says otherwise.
- **Verify before you change.** Every issue below was written from a review
  report. Read the cited lines first. If a finding does not hold up, say so
  and skip it — do not invent work to fill the item.
- **Do not `git add`, `git commit`, or `git push`.** Leave changes in the
  working tree and report what you touched. The orchestrator reviews all
  items together and lands one commit.
- Run the tests for the packages you touch before reporting done.

## Status

- [x] SSRF blocklist unified behind `internal/netpolicy` (nostrig-ytwy) — landed `394e620`
- [x] `nostr-fork-verify` wired into `make check` (nostrig-xsks) — landed `394e620`
- [x] Agent instruction block deduplicated (nostrig-iqjw) — landed `394e620`
- [x] **Item 1 — red tests on master** (nostrig-lujw P0, nostrig-432n P1, nostrig-9orw P4) — done.
      Cause of the P0 was NOT the 30900 publisher merge but `26cb7f0` (kpvi
      soft-grant), which rerouted `task/assign` dispatch onto an unconditionally
      dereferenced `h.Coordinator` and dropped assign's recordDispatch contract.
      Reverted the dispatch wiring; `PrepareAssign` itself left in place and
      still tested. Follow-up recorded on nostrig-kpvi.
      Purity gate: `internal/sentinel` added to the allowed layer with a written
      rationale (it is a dependency-free leaf), not muted.
- [x] **Item 2 — internal/protocol duplication** (nostrig-6kyx P1, nostrig-nia3 P2,
      plus nostrig-t3mg and nostrig-zbge filed+closed) — done, net −66 lines.
      Five owner-scoped parsers collapsed onto one shared helper; the sixth
      (notification_preferences) was deliberately NOT folded in — its author is
      the preference owner, any repo member, not the repository owner, so the
      "missing" authorship proof was correct all along. Divergence now documented
      in place. 6 of 8 set canonicalizers collapsed; 2 left with stated reasons.
- [x] **Item 3 — internal/indexer error handling** (nostrig-v845 P1, nostrig-pmib P2,
      nostrig-cyuo P2) — done, net +175 (error propagation adds lines; justified).
      Fail-open closed; corroborated by docs/acceptance/phase2 §3.3 recording that
      this exact silent success once made "every disposition empty". Two 26-arm
      switches collapsed to one, bringing EntityPolicy/IdentityAuthority/
      IdentityBinding onto the checked path, with a test that fails pre-fix.
      32 closeGap discards propagated (report said 33).
- [x] **Item 4 — web/src TypeScript** (nostrig-q3yr P1, nostrig-et6r P2,
      nostrig-oicg P2, nostrig-r8qx P2; nostrig-h7bm partial, remainder in
      nostrig-r0ip) — done, net +97.
      Found and fixed a LATENT RUNTIME BUG: dashboard-create/update/delete were
      missing from the TS MUTATIONS registry, so descriptorFor('dashboard-create')
      threw for every valid input. entityPlan 10 params -> 6.
      Two report claims did NOT hold up and were corrected: the "interface->type
      deletes all 14 casts" premise fails for readonly payloads (7 removed, 7-8
      cannot be without weakening JsonValue), and "six copies" of the e2e relay
      was really two byte-identical ones plus four genuinely different harnesses.
- [x] **Item 5 — nostr edge packages** (nostrig-i585 P2, nostrig-velg P2) — done.
      One `durable.FileLock` primitive replaces four hand-rolled flocks; the
      previously-uncancellable epochcustody call site now cancels, with a test
      that fails if it regresses. All seven `requireSameOrigin(x, x)` tautologies
      replaced; the two genuine same-origin checks (oidc.go:93, :216) left alone.
      Six genuinely dead ContextVM builders deleted; two reported as dead were not.
- [ ] **nostrig-tjbg still open** — the doc comment lying about registry
      provenance is fixed, but the ten NIP-34 kinds cannot be re-sourced yet:
      cascadia-go does not export the git kinds, and retyping them to
      `gonostr.Kind` breaks `strconv.Itoa` sites in internal/converter and
      internal/taskfabric. Must ride with the 67-site typed migration.

## Item detail

### Item 1 — the two failures on master (blocker)

Both reproduce on clean `HEAD`; neither is caused by audit work.

- `nostrig-lujw` (P0): `TestTheCeremonySequencePreparesUnderDualWrite` panics,
  SIGSEGV nil dereference at `internal/taskfabric/serve.go:598` in
  `(*Handler).dispatch`, reached from `PrepareIntent`
  (`internal/taskfabric/dualwrite.go:1498`) via `dualwrite_create_test.go:213`
  and `ceremony_dualwrite_test.go:51`. Suspect the approval-state 30900
  publisher merge (`f44bbae` / `b8487af`) left a `Handler` field unset on the
  ceremony prepare path.
- `nostrig-432n` (P1): `internal/tasktemplate` purity gate fails —
  `purity_test.go:56`, the reference evaluator now depends on
  `internal/sentinel`. Either the dependency is deliberate (add it to the
  allowed layer with a stated reason) or the evaluator should not reach into
  sentinel. Related: `nostrig-9orw` records that three local mirrors of
  `taskmodel.IsSentinelTitle` exist *because* this gate blocks the shared
  helper — the right fix here probably resolves that P4 too.

Done when: `go test ./internal/taskfabric/ ./internal/tasktemplate/` passes,
and the fix addresses the cause rather than muting the assertion.

### Item 2 — internal/protocol semantic duplication

- `nostrig-6kyx` (P1, authorization path): six drifted copies of the
  singleton-entity coordinate parser — `conversation_origins.go:41`,
  `intake_configuration.go:100`, `retention_policy.go:164`,
  `sla_policy.go:61`, `abuse_budget.go:138`, `notification_preferences.go:345`.
  Four byte-identical modulo a noun, a fifth rewords the rule, and the sixth
  **omits the owner-is-repository-owner proof entirely**. Correct shape:
  `parseEntityCoordinate` (`team_policy.go:500`) already computes the author at
  `:505` and discards it — widen it to return the author, collapse the six.
  Decide deliberately whether the sixth's missing proof was a bug or intended,
  and say which.
- `nostrig-nia3` (P2): eight literal `30617` sites plus two *string* encodings
  (`internal/materializer/canonical.go:105`, `internal/formula/compiler.go:524`).
  `gonostr.KindRepositoryAnnouncement` exists at
  `third_party/fiatjaf.com/nostr/kinds.go:538` and `internal/protocol` already
  imports `gonostr`. The tell: `cycle.go:586-588` has `case 30617:` and
  `case KindCollaborationEntity:` in adjacent arms of one switch.
- Also in the report and worth doing if they hold up: the eight-member
  sorted-unique-set clone family (`team_policy.go:1201/1225/1245/1269`,
  `notification.go:1202`, `notification_preferences.go:796`,
  `template.go:1046`, `saved_view.go:1445`) collapsing to one
  `canonicalSet(field, values, max, valid)`; and `cloneFormula`
  (`protocol/formula.go:606,612`) swallowing a validating canonicalizer's error
  — a `clone*` that silently erases the bindings map, where the fix is deletion.

### Item 3 — internal/indexer error handling

- `nostrig-v845` (P1, security): `putIntakePolicySnapshot`
  (`internal/indexer/intake.go:810-814`) returns `nil` — success, admitted —
  when the authorizer does not satisfy `IntakePolicyResolver`. Its 32 sibling
  capability assertions return `FailClosedAuthorization`, and
  `interfaces.go:124-126` explicitly documents "never falls back to a
  permissive default". Note the signature returns plain `error`, so the fix is
  an error return, not `FailClosedAuthorization`. Check the test authorizers —
  several test types implement `ResolveIntakePolicy`, but confirm none rely on
  the permissive path.
- `nostrig-pmib` (P2): `verify.go` writes the same 26-arm entity switch twice
  in one function; the second copy (`:416-502`) discards every decode error.
  `EntityPolicy`, `EntityIdentityAuthority` and `EntityIdentityBinding` appear
  **only** in the second switch, so a malformed one becomes a zero-value
  payload fed into `processPolicy`.
- `nostrig-cyuo` (P2): 33 `_ = i.closeGap(...)` sites discard real write
  failures. `closeGap` already converts `sql.ErrNoRows` to `nil` — precisely
  the case the justifying comment comments cites — so what is actually
  swallowed is everything else. Open gaps feed the completeness verdict at
  `coverage.go:31-37`.

### Item 4 — web/src TypeScript

- `nostrig-q3yr` (P1): `descriptorFor()` is called at four sites and its result
  discarded (`admin-planner.ts:173,294,419`, `dashboard-planner.ts:91`) — the
  Go-certified registry used as a throw-assertion — then the correlated
  4-tuple it holds (`cliOperation`/`eventParameter`/`entityType`/`namespace`)
  is re-typed by hand into a 10-positional-parameter `entityPlan` call.
  `registry.ts:4-16` says the module exists to prevent exactly this. This is
  the structural root of several other web findings — do it first.
- `nostrig-h7bm` (P1): 14 `encodeGoJson(x as never)` casts on the
  event-signing path. Root cause is compiler-verified: TS `interface`
  declarations lack an implicit index signature and so are not assignable to
  `JsonValue`, while a structurally identical `type` alias is. Fix the
  declarations, delete the casts. `dashboard-planner.ts:79` is provably dead —
  `payload` is already `JsonObject` and compiles cast-free.
- `nostrig-oicg` (P2): `triage-planner.ts:67` reimplements `buildDValue`
  inline; `split(':')[1] ?? ''` at ten sites replaces `coordinateParts().author`;
  ~30 numeric kind literals bypass existing `KIND_*` constants. The `?? ''`
  fallback turns a corrupt coordinate into a well-formed `30910::…` that
  matches nothing on any relay while every layer reports success — make it a
  typed failure.
- `nostrig-et6r` (P2): three hand-rolled kind-30910 event builders
  (`admin-planner.ts:419-426,294-309`, `dashboard-planner.ts:91-106`) should
  delegate the way `app-install-planner.ts:177` already does, via
  `unsignedAppInstallChallenge` (`protocol/app-install.ts:615`).
- `nostrig-r8qx` (P2): six copies each of `WorkerMock` and `SocketMock` across
  `web/e2e/*.spec.ts`, the `OK`-frame line byte-identical across all six, while
  `web/e2e/support/` already exists and holds two more. Plus
  `e2e/support/realtime-relay.ts:221` returns `Promise<any>`, which makes every
  realtime assertion unchecked.

### Item 5 — nostr edge packages

- `nostrig-i585` (P2): four hand-rolled flock implementations, two already
  diverged. `internal/epochcustody/custody.go:435`'s `time.Sleep` is the poll
  interval of a lock loop whose byte-identical twin at
  `internal/mutationqueue/store.go:626-633` already received the context-aware
  `select` fix. `internal/durable` exists for exactly this and already owns the
  write half of all four call sites.
- `nostrig-velg` (P2): seven `requireSameOrigin(x, x)` self-comparisons in
  `internal/identitydaemon` — a tautology standing in for "is this a valid
  HTTPS URL", on SAML ACS URLs, entity IDs and SSO URLs. Five sites enforce
  nothing and are textually indistinguishable from the two genuine same-origin
  checks. `canonicalHTTPS` (`identitydaemon/network.go:121`) is the real
  primitive. Note `network.go` was edited recently for the SSRF unification.
- `nostrig-tjbg` (P2): `internal/nostr/kinds.go:11-21` hardcodes ten NIP-34
  kinds beside three registry-sourced ones; all ten exist as typed constants at
  `third_party/fiatjaf.com/nostr/kinds.go:428-436,538-539`. The file's doc
  comment claims registry provenance that holds for 3 of 13.
- Also worth doing if it holds up: `internal/nostr/publisher.go:645-699`
  exports 14 ContextVM command builders — eight with zero callers anywhere, six
  referenced only from `internal/taskfabric/*_test.go`, meaning the conformance
  tests certify the server against commands no shipping path produces.

---

# Round 2

Each agent works in its **own git worktree** on its own branch. Round 1 ran all
five agents in one shared worktree; Go packages share a build graph, so one
agent's half-saved file broke every sibling's `go test`, and one agent
temporarily reverted another's files to get a clean run. Isolation fixes that.

New rules for this round, in addition to the Ground rules above:

- You own your worktree. Commit freely on your branch — small, coherent commits.
  Do **not** push, and do **not** merge or rebase onto master.
- **Do not regenerate API contract artifacts** (`docs/api/v1/*`,
  `internal/api/graphql/testdata/*`, `sdk/go/manifest/contract/*`,
  `sdk/ts/manifest/contract/*`). If your change moves the schema, say so in your
  report and leave the artifacts stale — the orchestrator regenerates once after
  merging all branches, so that five agents do not produce five conflicting
  copies of the same generated file.
- Report the branch name and a one-line summary per commit.

## Round 2 items

- [x] **A — web rehydration** — DONE. Root cause was not rehydration: padme.ts
      built a 100M-entry Set at worker module load, making the semantic worker
      take ~8.9s to boot. Replaced with a fixed-point check. 31/31 e2e now pass.
      Old: (nostrig-0cgv P1, nostrig-cvr0 P2) — `web/`
- [x] **B — taskfabric cluster** — DONE, net -110. fepl's PrepareIntent half
      deferred to nostrig-0vtx (relocation, not subtraction, on the auth path).
      Old: (nostrig-3zbw P1, nostrig-2agv, nostrig-ax6m,
      nostrig-fcae, nostrig-fepl) — `internal/taskfabric/`
- [x] **C — CLI/API surfaces** — DONE. manifest task mutations now carry
      expected_frontier_digest. Old: (nostrig-k7zc P1, nostrig-uywm, nostrig-hlvo,
      nostrig-4qv7) — `cmd/manifest/`, `internal/cliapp/`, `internal/envutil/`,
      `internal/api/graphql/`, `sdk/go/manifest/`
- [x] **D — indexer/indexstore** — DONE. 27 interfaces KEPT (external
      consumers in internal/coordination); the 32 hand-typed fail-closed
      assertions collapsed instead. Conformance caught 2 real Postgres bugs.
      Old: (nostrig-rja8, nostrig-6jez, nostrig-m28s) —
      `internal/indexer/`, `internal/indexstore/`
- [x] **E — infra & CI** — DONE. CI now publishes the Trivy-scanned image
      instead of rebuilding it. Old: (nostrig-5geb P1, nostrig-e568, nostrig-n961) —
      `Dockerfile`, `.github/workflows/`, `scripts/`,
      `internal/developmentautomation/`

Not scheduled and why:
- `nostrig-6xq9` (dual-write cutover) is a design decision, not executable work.
- `nostrig-5ms` (grasp relay auth) is an external ops problem, not code.
- `nostrig-tjbg` is blocked on the 67-site `gonostr.Kind` migration, which
  straddles internal/converter and internal/taskfabric and would collide with B.

## Round 2 outcome

All five branches merged into master with zero conflicts. Full gate green:
`go build`, `go vet`, `go test ./...` (whole tree, including ./test/...),
`make nostr-fork-verify`, `make web-check` (typecheck, 1297 unit tests, 31/31
e2e -- previously 4 failing). Regenerating every API contract artifact produces
no diff.

Reviewed adversarially by two agents before push; both returned SHIP. Three
findings from those reviews were fixed in place rather than filed: the
migration-parity test could not detect a dropped `COLLATE "C"` (the one delta
of three it advertised), and a live-tier comment misdescribed its own guard.

Two gate defects of my own were found and fixed this round:
- `nostr-fork-verify`, which I added to `make check` in 394e620, passed only on
  my machine because of an untracked `libsecp256k1` leftover; it failed in every
  fresh clone, worktree and CI runner.
- The SDK contract corpus went stale in 41e1e1f because my verification sweep
  ran `./internal/... ./cmd/... ./sdk/...` and never `./test/...`.

Both are the same mistake in different clothes: trusting a gate I had only ever
run in one environment.

---

# Round 3

Same isolation model as Round 2: one git worktree and branch per agent, no
pushing, no rebasing onto master, and **no regenerating API contract artifacts**
(the orchestrator regenerates once after merging). Round 2 merged five branches
with zero conflicts under these rules.

Ownership is carved so that `cmd/manifest/` belongs to exactly one agent (A),
because several remaining issues straddle a CLI flag and its library field.

- [ ] **A — taskfabric + cmd/manifest**: nostrig-c5ks, nostrig-hov9,
      nostrig-stws, nostrig-ie6z, nostrig-mw3p, nostrig-jbmq; stretch:
      nostrig-1d6n, nostrig-4nbq, nostrig-z56b, nostrig-3bvx, nostrig-mknd,
      nostrig-y9ef
- [ ] **B — web**: nostrig-0iv0, nostrig-0sls, nostrig-r0ip
- [ ] **C — libraries**: nostrig-yijl, nostrig-j543, nostrig-28bg, nostrig-idfs
      (`internal/nostr`, `internal/metrics`, `internal/converter`, `sdk/go`)
- [ ] **D — scripts, deploy, CI, golden corpus**: nostrig-4h9x, nostrig-6fj3,
      nostrig-y1b1, nostrig-yyhr, nostrig-g4ww, nostrig-6mms
- [ ] **E — protocol/indexer correctness**: nostrig-5uvh, nostrig-rvgl,
      nostrig-ku96

Not scheduled: nostrig-6xq9 (design decision, not executable), nostrig-5ms
(external ops), nostrig-tjbg and nostrig-0vtx (both blocked on larger
migrations that would straddle A's area), and the correction-memo protocol
items (nostrig-lxzf, nz9j, 4ml0, 5omn, b3e4, sq7x, kk4q, d1pv, ntu1), which are
feature work rather than slop.

---

# Round 4

Same isolation model: one worktree and branch per agent, no pushing, no
rebasing onto master, no regenerating API contract artifacts.

**The backlog has changed character.** After three rounds the executable slop is
largely gone. Of the 30 open issues, roughly half are design decisions
(nostrig-6xq9 dual-write cutover, m58j adapter boundary, kk4q, sq7x, 7a3f) or
correction-memo protocol features (4ml0, 5omn, lxzf, nz9j, b3e4, d1pv, ntu1) —
neither is slop, and neither should be handed to an agent as a cleanup task.
This round takes the remaining genuine slop and bugs, including the deferred
items that now have a concrete resolution.

- [ ] **A — taskfabric**: nostrig-jbmq (the *safe partial* only, see below),
      nostrig-z56b, nostrig-1d6n, nostrig-4nbq
- [ ] **B — cmd/manifest + envutil**: nostrig-hqgr, nostrig-3bvx,
      nostrig-mknd, nostrig-y9ef, nostrig-ku96
- [ ] **C — typed kind migration**: nostrig-tjbg (`internal/nostr`,
      `internal/converter`, `internal/api/graphql`)
- [ ] **D — NIP-01 completion**: nostrig-9xac (`internal/indexer`,
      `internal/protocol`, `internal/formula`)
- [ ] **E — web**: nostrig-g76k

## Deferred items being revisited, and why they are actionable now

- **nostrig-jbmq** was declined twice, correctly: registry-driving
  `resolveAuthorizationRepo` is relocation on the authorization path, and
  hoisting `validateProjectedReadParams` would convert a test-time class rule
  into a runtime rejection gate. But the first review recorded a **safe
  partial** — collapse the 28 identical `repo_addr is required` guards into one
  local require-arm helper, leaving the three deriving arms
  (`ResourceTask`, `ResourceMemory` mutation, `ResourceFormula`) alone. That is
  subtraction with no behaviour change. Do only that.
- **nostrig-tjbg** was blocked on retyping kinds to `gonostr.Kind` rippling
  through `strconv.Itoa` call sites. That migration is now this round's Item C
  rather than a blocker.
- **nostrig-ku96** and **nostrig-y9ef** were blocked on `cmd/manifest`
  signature changes owned by another agent; Item B owns that package outright.
- **nostrig-9xac** came out of the round-3 NIP-01 work with a specific question
  to answer rather than a guess to apply.

## Staying deferred, deliberately

- **nostrig-0vtx** (registry-drive `PrepareIntent`): two agents independently
  judged it relocation rather than subtraction on the mutation-authorization
  path, with concrete hazards recorded. Leave it.
- **nostrig-va4y**: the fix is inside `third_party/fiatjaf.com/nostr`, which is
  integrity-gated by `make nostr-fork-verify`. Any change there must be
  registered as a patch in `scripts/verify-nostr-fork.sh` with a
  `third_party/README.md` entry. Not a drive-by.

---

# Round 5 — hardening close-out

The executable slop is largely gone. This round finishes the P3/P4 hardening
tail. Design decisions (dual-write cutover, adapter boundary, accessibility
document, multi-region replication) and correction-memo protocol features
(4ml0, 5omn, b3e4, kk4q, lxzf, nz9j, sq7x, d1pv) are deliberately excluded —
those are feature work, not slop. nostrig-6xq9 and nostrig-va4y stay deferred
for the reasons already recorded. nostrig-ku96 was declined twice on merit and
stays that way. nostrig-5ms is external ops.

Same isolation model: worktree per agent, no push, no rebase onto master, no
regenerating API contract artifacts.

- [x] **A — molecule rebuild convergence** (nostrig-38sr) — done.
      Reproduced: rebuild's permissive `>=` on lifecycle revision accepted a
      same-revision content change the live fold rejects as molecule_plan_conflict.
      Live fold authoritative per docs/designs/formula-molecule-runtime-contract.md.
      Both paths now fold through one shared moleculeRunSupersedes predicate;
      byte-identical same-revision duplicate still recorded as applied no-op
      (preserved via bytes.Equal disjunct). TestMoleculeConvergenceLiveVsRebuild-
      SameRevision reddens on a single-site revert.
- [x] **B — stableMutationID NUL collision** (nostrig-90gl) — done.
      Reject-at-construction fail-closed. Found (unmentioned in brief): two
      production sites pre-joined with NUL and passed the result as a single
      part -- refactored both to pass components separately; hash is byte-
      identical (verified by hand-computing the frozen vector id), so no wire
      drift and no golden regeneration needed.
- [x] **C — rule test structural + adapter boot check** (nostrig-jecf,
      nostrig-74iy) -- done.
      Rule test: chose form 2 (pin the accepted VALUE set to {"prod","production"})
      over form 1 (single canonical predicate) because form 1 would have required
      refactoring taskfabric.serveProductionMode outside the agent's area.
      Reviewer flagged three ast forms the analyzer misses (named consts,
      strings.Contains/HasPrefix, indirect envutil.Get helpers) -- filed as
      nostrig-ijoz for a later pass.
      Adapter boot: optional bootValidator interface rejects adapters whose
      configuration cannot possibly succeed regardless of network state.
      failingAdapter test double correctly still boots.

Already closed on master this round: nostrig-g6y6 (live tier drift — fixed in
commits 64a7899 + 792680d during round 4 close-out).

## Round 5 outcome

Three agents in isolated worktrees, zero merge conflicts, one adversarial
reviewer -- SHIP. One low-severity follow-up filed (nostrig-ijoz: rule test
ast blind spots). Whole tree green: go build, make vet (untagged + tagged),
go test ./... with MANIFEST_CONVERGENCE_BROWSER=skip, make nostr-fork-verify,
make web-check (typecheck, 1300 unit tests, 31/31 e2e). Contract artifact
regeneration produces no drift.

Also closed with evidence: nostrig-g6y6 (already fixed in round 4 close-out,
just needed closure).

Backlog: 22 -> 17 open. What remains is genuinely not slop: design decisions
(dual-write cutover, integration-adapter boundary, accessibility document,
multi-region replication), correction-memo protocol features (worker cut-over,
preferences schema re-split, evaluator V4, coordinator key rotation, view-intent
privacy, notification-coordinator key, thin-client fan-out), the third_party
SupportedNIPs incompatibility (needs fork-patch registration), the twice-
declined PrepareIntent registry-drive, and the twice-declined
ValidateNotificationPrefsCoordinator generation sharing. The mechanical de-
slopping is done.

---

# Round 6 — code-only remainder

Closed with won't-fix rather than dispatched (declined on merit, well-argued
rationale on record, re-litigating produces the same answer): nostrig-ku96,
nostrig-0vtx.

Executable tail — three code-only items with no product decision required.
Same isolation model: worktree per agent, no push, no rebase onto master, no
regenerating API contract artifacts.

- [x] **A — task/assign soft-grant integration completion** (nostrig-kpvi P3) — done.
      All 6 subtasks landed in load-bearing order (TS parity first). Nil-coordinator
      P0 verified not reintroduced by reviewer: every h.Coordinator dereference
      is guarded on the same path, and appendAssignDispatch transcribes
      recordDispatch's full contract field-by-field. Oracle-flagged
      retry-races-materialization race is guarded by a strict promotability
      predicate against the durable ActiveGrant. Contract artifacts regenerated
      in the merge commit.
- [x] **B — fork compile incompat** (nostrig-va4y P4) — done, README-only.
      Ticket was stale: the fix already existed in the registered
      khatru-blossom-vendor-compile.patch landed in 26cb7f0. Agent verified
      relay.go:36 already reads SupportedNIPs: []any{...}, and only edit was
      adding nostrig-va4y to that patch's Tracking row in third_party/README.md.
      A proper 'verify before change' outcome.
- [x] **C — production-mode rule test ast blind spots** (nostrig-ijoz P4) — done.
      Chose ast-walk over packages.Load (leaf package, lighter footprint,
      no extra dependency). Named consts, strings.Contains/HasPrefix/HasSuffix,
      and indirect-helper completeness assertion all wired. Reviewer flagged
      two theoretical edge cases (implicit-repeated const specs, local shadowing);
      filed as follow-up.

After this round the remaining backlog is design decisions, external ops, and
correction-memo protocol features — none of which is slop cleanup.


## Round 6 outcome

Three agents in isolated worktrees, zero merge conflicts, one adversarial
reviewer -- SHIP with three LOW findings, all filed as follow-ups. Whole tree
green: go build, make vet (untagged + tagged), go test ./... with
MANIFEST_CONVERGENCE_BROWSER=skip, make nostr-fork-verify, make web-check
(typecheck, 1300 unit tests, 31/31 e2e), make sdk-ts-test (32/32).

Also closed with won't-fix (declined on merit, well-argued rationale on
record, re-litigation produces the same answer): nostrig-ku96, nostrig-0vtx.

The de-slop is done. Remaining 13 backlog items are: design decisions,
external ops, correction-memo protocol features, and the three new LOW P4
follow-ups filed during this review.

---

# Round 7 — the four design decisions

Same isolation model: worktree per agent, no push, no rebase onto master, no
regenerating API contract artifacts.

**File-collision heads-up.** Items B and D both may touch
`docs/designs/nostrig-linear-beads-replacement-plan.md`, but different sections
(B owns plan section 11 / integrations; D owns any multi-region section
wherever it lives). If both need the same file, whichever finishes first wins
the merge and the other rebases their section. Same rule for
`docs/acceptance/phase3-replacement-*.md`. Items A and B may both touch
`cmd/manifest/`; A adds a serve-time mode flag to `cmd/manifest/main.go`
territory, B adds a new `cmd/manifest/webhook_replay_cli.go` — different files.

- [x] **A — dual-write cutover implementation** (nostrig-6xq9 P1) --
      `internal/taskfabric/`, `internal/materializer/`, `cmd/manifest/main.go`
      + serve-time flag, `docs/deployment.md`,
      `docs/designs/dual-write-runtime-contract.md`
- [x] **B — adapter-SDK-only boundary + outbound webhook replay** (nostrig-m58j P3)
      docs: `nostrig-linear-beads-replacement-plan.md` section 11,
      `docs/acceptance/phase3-replacement-inventory.md`,
      `docs/designs/integration-adapter-sdk.md`
      code: `internal/notificationworker/`, `cmd/manifest/webhook_replay_cli.go`
- [x] **C — accessibility baseline document + route-coverage rule** (nostrig-7a3f P3)
      new `docs/product/accessibility-baseline.md` (or wherever product docs
      live), `web/e2e/accessibility.spec.ts`, `web/src/test/a11y.ts`,
      route discovery in `web/`
- [ ] **D — multi-region-by-fork decision** (nostrig-ntu1 P4) —
      `docs/designs/nostrig-linear-beads-replacement-plan.md`
      (multi-region sections), `docs/acceptance/phase3-replacement-acceptance.md`,
      `docs/designs/indexer-resilience.md`, and a light code scrub for any
      speculative `multi-region`/`MultiRegion`/`multiregion` references

Approved product decisions from this session (do NOT re-litigate):
- 6xq9: complete the cutover; the design contract at
  `docs/designs/dual-write-runtime-contract.md` is authoritative.
- m58j: adapter-SDK-only boundary. Sentry / Zendesk-Intercom-Front /
  two-way Jira sync are declared out of scope. Outbound webhook **replay** is
  the one carve-out that ships as a command.
- 7a3f: WCAG **AA**; **owner-facing route subset**; agent chooses the
  route-coverage rule.
- ntu1: multi-region is by **fork** (separate deployment, separate coordination
  epoch, separate signer, no cross-deployment authority). Merge-rule and
  elective-failover models are declined.

## Round 7 outcome

Four agents in isolated worktrees, one adjacent-row doc conflict resolved by
keeping both non-overlapping edits, one adversarial reviewer -- SHIP with one
LOW finding (unfiltered-sweep guard bypass via `--since 0`) fixed inline
before push. Whole tree green: go build, make vet (untagged + tagged), go
test ./... with MANIFEST_CONVERGENCE_BROWSER=skip, make nostr-fork-verify,
make web-check (typecheck, 1304 unit tests, 31/31 e2e), and contract-artifact
regeneration produces no drift.

Two agents surfaced worthwhile scoping questions I had to answer:
- A found the brief was wrong about the current default (V2-only, not
  dual-write), which would have silently flipped production. Answered with
  a four-valued mode and legacy as default.
- A asked whether v3-authoritative reads should be re-routed this session or
  guarded. Answered with the smaller correct increment (typed fail-closed
  guard now, file any structurally-unsatisfiable read as a follow-up).

Cutover-related follow-ups filed by the agents: nostrig-ygif (re-route
read-only task queries off V2 onto V3 checkpoints, the "later" side of the
guard decision), nostrig-xp55 (shadow claim certification -- contract silent
on side-effect-safety of shadow claim preparation).

Backlog: 16 -> 12 open. What remains is external ops (grasp), correction-memo
protocol features (7 items), and the three LOW P4 hardening follow-ups
carried from earlier rounds plus ygif and xp55 filed this round. All
executable slop is complete; all four contested design decisions are landed.
