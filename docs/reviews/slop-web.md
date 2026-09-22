# Slop Audit — `web/` (src, e2e) and `sdk/ts/manifest`

**Date:** 2026-09-21
**Scope:** `web/src/**`, `web/e2e/**`, `sdk/ts/manifest/**` (TypeScript only)
**Mode:** read-only. No code was modified.
**Hunt:** code that *works* but is the **wrong shape** — kludges standing in for the correct implementation, and quality patterns imposing avoidable maintenance cost. Not a bug hunt.

Every finding below states **(1) the correct shape** — a specific existing constant, module, function, config source, or a deletion, cited by `file:line` — and **(2) the cost**. Findings where the correct shape would be *larger* than what exists are marked **needs review** and are not counted as defects.

---

## Verification method

Claims here were verified against source lines actually read, plus three empirical compiler probes run with the repo's own `web/node_modules/.bin/tsc -p tsconfig.json` (probe file created in `web/src/`, typechecked, then deleted). Two sub-agent probes returned partly fabricated line numbers; their conclusions were discarded and re-derived by hand. Where a probe's claim survived spot-checking it is marked as verified.

**What is NOT slop here, and should be left alone.** The audit brief listed several targets that this codebase is genuinely clean on. Reporting them as findings would be noise:

- **Ghost dependencies (S6): none.** `web/package.json` has 5 runtime deps, all pinned to exact versions; `sdk/ts/manifest/package.json` has `"dependencies": {}`. No lodash, moment, or date-fns.
- **`console.log` as logging in services (S5): none.** Exactly one `console.*` call in all of `web/src` non-test code — `src/domain/store/schema.ts:187`, a genuine user-facing IndexedDB upgrade-blocked warning. SDK `console.log` appears only in `examples/`, which are CLI demos.
- **Empty catch blocks: none.** Zero `catch {}` / `catch (e) {}` in scope.
- **`TODO`/`FIXME`/`HACK`/`XXX` markers: zero** across `src/` and `e2e/`.
- **Implementation-coupled / tautological tests (S2): essentially none.** The assertions that *look* tautological are not. `src/domain/protocol/validate.test.ts:53` recomputes `frontierDigest` — but over a checkpoint decoded from a **Go-owned corpus fixture**, making it a cross-language equivalence check, not a self-comparison. `src/domain/protocol/operation.test.ts:90` compares *two different decoders* on one input. `src/test/corpus-digests.test.ts` recomputes Go-computed digests from Go-owned corpora — the strongest available cross-implementation statement. Wire-format assertions in the planner tests (`unsignedEvent.tags`, `unsignedEvent.content`) are the behavioural contract of an event builder, not internal-structure coupling.
- **Regexes over 80 chars / regex parsing JSON or URLs (S8): none.** The two long regexes are `src/domain/taskmodel/model.ts:246` (RFC3339, the correct shape for a strict timestamp grammar) and architecture-test source greps. URL parsing uses `new URL()` (`src/domain/store/admin.ts:47`).
- **Speculative env flags / config sprawl (S9): none.** Three `import.meta.env.PROD` reads, all feeding one `'production' | 'development-test'` value into the relay-policy gate. One env var total (`e2e/support/live-relay.ts:20`), with a loopback default.
- **Narrative comments (S3): not slop here.** Comments explain *why*, cite issue IDs (`admin-planner.ts:78` cites `nostrig-mr4e`) and design docs. This is the good case.
- **`src/domain/product-boundaries.test.ts` architecture greps: load-bearing, keep.** Source-text regex is the standard TS approach to import-boundary enforcement absent a dependency-cruiser dep, and this repo's near-zero-dependency stance is a stated policy, not an accident.
- **`src/app/settings-client.ts` and `src/app/storage-client.ts` are NOT policy-free wrappers.** `settings-client.ts:1` is a facade that exists because `product-boundaries.test.ts:20` *bans* Preact modules from importing `domain/relay` — it owns an enforced boundary. `storage-client.ts:29-34` owns a field allowlist that keeps secrets out of the diagnostics export. Both are correct.
- **`sdk/ts/manifest` is clean.** Zero runtime deps, 2 casts (both in tests), `src/index.ts` is an explicit named-export facade for a *published package* — the one context where a barrel is the correct shape.

The slop in this repo is concentrated, not diffuse. It sits almost entirely in **`web/src/domain/mutation/*-planner.ts`** and in **`web/e2e`**.

---

## Findings

| # | Sev | Code | File:lines | Observed | Correct shape (cited) | Cost |
|---|-----|------|-----------|----------|----------------------|------|
| 1 | **High** | S4 | `mutation/admin-planner.ts:419-426`, `:294-309`; `mutation/dashboard-planner.ts:91-106` | Three hand-rolled kind-30910 `UnsignedEvent` builders | `app-install-planner.ts:177` delegates to `unsignedAppInstallChallenge` (`protocol/app-install.ts:615`) | Drift across three copies of one wire envelope |
| 2 | **High** | S4/S3 | `admin-planner.ts:411-418` + 5 call sites `:185,189,194,212,223` | `entityPlan` takes 10 positional params; 4 are correlated spellings of one family | `MutationDescriptor` table, `registry.ts:22-28`, `descriptorFor` `:147` | Correlated-tuple drift; unreadable call sites |
| 3 | **High** | S4/C1 | `admin-planner.ts:173,294,419`; `dashboard-planner.ts:91` | `descriptorFor(cliOperation)` called, return value **discarded** | Same, `registry.ts:147` | Certified table consulted then ignored; false confidence |
| 4 | **High** | C1 | `triage-planner.ts:67` | Policy coordinate built by inlining `buildDValue`'s algorithm | `buildDValue('policy', repo, 'current')` `coordinates.ts:84`; `assertPolicyCoordinate` `:170` | Reimplemented canonical encoder; silent mismatch |
| 5 | **High** | C1 | 10 sites incl. `admin-planner.ts:192,254,342`, `triage-planner.ts:66`, `worker/core.ts:282` | `repository.split(':')[1] ?? ''` | `coordinateParts(value).author` `coordinates.ts:154` | Empty owner on malformed input → coordinate matching nothing |
| 6 | **High** | C3 | 14 sites, incl. `dashboard-planner.ts:79,104`, `admin-planner.ts:171,178,307,424`, `triage-planner.ts:77` | `encodeGoJson(x as never)` | Declare payloads as `type` not `interface`; **verified by compiler probe** | `never` disables *all* checking, not just the index-signature complaint |
| 7 | Med-High | C1 | 7 write sites + ~22 compare sites | Numeric Nostr kind literals | `KIND_*` consts `coordinates.ts:13-18`, `contextvm.ts:18-21` | Constants exist and are bypassed; two sources of truth |
| 8 | Med-High | C1 | `dashboard-planner.ts:70`, `admin-planner.ts:370`, `store/admin.ts:118,140,332`, `protocol/intake-events.ts:24` | `` `30910:${owner}:...` `` string-concatenated coordinates | `KIND_COLLABORATION_ENTITY` + `buildDValue` `coordinates.ts:16,84` | Kind change requires 6 unrelated edits |
| 9 | Med-High | S4 | `e2e`: 6 `WorkerMock` + 5 `SocketMock` classes | Same always-accept fake relay written 6× | `e2e/support/` already exists; `install-target.ts:544,619` is the extractable copy | 6 harnesses drift; specs silently test different relays |
| 10 | Med | C3 | `materializer.ts:1744,1760,1767,1779,1936,1937` | `(task as unknown as Record<string, unknown>)[field]` ×7 | Type `SCALAR_FIELDS` `:84` / `STRING_SET_FIELDS` `:78` as `keyof TaskStateV3`; narrow once at `:558`/`:612` | Field-name typo is uncatchable in the hottest CRDT path |
| 11 | Med | C3 | 8 declaration sites + 8 cast sites | `clearTimeoutFn?: (handle: unknown) => void` redeclared 8× → `handle as never` 8× | One shared seam type, `ReturnType<typeof setTimeout>` | Type duplicated 8×; every use launders through `never` |
| 12 | Med | S4 | `admin-planner.ts:435`, `dashboard-planner.ts:159`, `triage-planner.ts:94` | `withSigned*Event` — 3 copies of one expression | One `withSignedEvent(params, key, event)` | Trivial triplication in the signing path |
| 13 | Med | C1 | `triage-planner.ts:70,76`; `admin-planner.ts:164,170,296,302,420,423`; `dashboard-planner.ts:93,99`; `app-install-planner.ts:163` | Schema strings inline | `SCHEMA_OPERATION_V1` `operation.ts:19`, `SCHEMA_COLLABORATION_ENTITY_V1` `validate.ts:52`, `SCHEMA_APP_INSTALL_CHALLENGE_V1` `app-install.ts:36` | 21 such constants exist; planners ignore all of them |
| 14 | Med | C3 | `e2e/support/realtime-relay.ts` ×18, `install-target.ts` ×11 | `window as any` for fixture globals | One `declare global { interface Window {…} }` in `e2e/support/` | `realtime-relay.ts:221` returns `Promise<any>` → spec assertions unchecked |
| 15 | Low-Med | C3 | `analytics/project-trend.ts:89,90` | `sample.tasks as unknown as JsonValue` | `interface TaskRollup` → `type` at `project-graph.ts:95`; **verified by probe** | One keyword deletes two casts |
| 16 | Low-Med | C3 | `ui/task/task-summary.tsx:56` | Preact module index-signature-casts a protocol type | Presentation accessor in `app/view-models.ts` | Cast exists to evade `product-boundaries.test.ts:20` |
| 17 | Low | S7 | `domain/notification/index.ts:1-19` | Barrel with **zero** consumers; uses `export * from './types'` | **Delete** | Dead file; wildcard re-export defeats tree-shaking |
| 18 | Low | C3 | `app/install-client.ts:26,36` | `window as unknown as NonceSource` | `Pick<Window,'crypto'>` / `crypto: Crypto` | Cast where a wider stdlib type would assign cleanly |
| 19 | — | S1 | `domain/store/admin.ts` (456 lines, 13 catches) | Ad-hoc re-validation of 8 schema families | **needs review** — see below | Layer asymmetry, silent collapse to `null` |

---

### 1 — Three hand-rolled kind-30910 event builders (S4, high)

`admin-planner.ts:419-426` (`entityPlan`), `admin-planner.ts:294-309` (`planAppRegistration`), and `dashboard-planner.ts:91-106` each construct the identical envelope: `kind: 30910`, `tags: [['s','manifest.collaboration-entity.v1'], ['d', buildDValue(ns, scope, id)], ['t', 'manifest:'+type], ['a', scope]]`, `content: encodeGoJson({schema, type, scope, id, data} as never)`. `entityPlan` *is* the shared implementation, and two of the three sites do not call it.

**Correct shape (confirmed, and already demonstrated in this repo):** `app-install-planner.ts:177` does not build an event at all — it calls `unsignedAppInstallChallenge(challenge, context.createdAt)`, which lives in `protocol/app-install.ts:615` beside the schema it serialises. One of the four planners already has the right shape; the other three should follow it. `entityPlan`'s body moves to `domain/protocol/` as `unsignedCollaborationEntity(...)`, and all three sites call it.

**Cost:** drift. The `d` tag, the `a` tag, and the content envelope are what a relay indexes a replaceable event by. Three copies means a protocol change to the envelope must be made three times, and a miss produces an event that is accepted by the relay and addresses nothing.

### 2 — `entityPlan`'s 10-parameter correlated ladder (S4/S3, high)

```
entityPlan(snapshot, 'routing-rules-set', 'routing_rules_event', 'routing-rules', 'routing-rules',
           snapshot.repository, 'current', action.expectedEventId ?? '', action.data, context.createdAt)
```
`admin-planner.ts:411-418` declares ten positional parameters. Four of them — `cliOperation`, `eventParameter`, `entityType`, `namespace` — are four different *spellings of one entity family*, and the call sites at `:185, :189, :194, :212, :223` each re-state the correlated 4-tuple by hand. At three sites two of them are literally the same string; at two sites they differ (`'workflow-configuration'` vs `'workflow'`), which is exactly the kind of near-repetition a reader cannot skim.

**Correct shape (confirmed, exists):** `registry.ts:22-28` already defines `MutationDescriptor` and `registry.ts:36` already holds `MUTATIONS`, a table keyed by `cliOperation` and **certified against the exported Go contract** in `registry.test.ts`. Add `entityType`, `namespace`, and `eventParameter` as descriptor fields; `entityPlan` then takes `(snapshot, cliOperation, scope, id, expectedEventId, data, createdAt)` and reads the rest from `descriptorFor(cliOperation)`.

**Cost:** cognitive load and correlated-tuple drift. Nothing in the type system relates the four strings, so a call that pairs `'sla-policy-set'` with `'routing_rules_event'` compiles and publishes a well-formed event under the wrong parameter name.

### 3 — `descriptorFor` called for its side effect, result discarded (S4/C1, high)

`admin-planner.ts:173`, `:294`, `:419` and `dashboard-planner.ts:91` each contain a bare statement `descriptorFor(cliOperation)`. The function returns a `MutationDescriptor` (`registry.ts:147-153`); the return value is thrown away. It is being used purely as an assertion that the operation exists. `triage-planner.ts:81-83` is the same pattern wearing a disguise: it binds `const descriptor = descriptorFor(cliOperation)` and then uses `descriptor.cliOperation`, which is the argument echoed back.

**Correct shape (confirmed, exists):** `registry.ts:147`. The registry is consulted at all five sites — it should *supply* the family metadata (finding 2) rather than being asked a question whose answer is discarded.

**Cost:** false confidence. The comment at `registry.ts:4-16` explains that this table is the honest, Go-certified source of truth. Five call sites reach it and then hand-write the data it holds, which is precisely the second source of truth the comment says the design avoids.

### 4 — `buildDValue`'s algorithm reimplemented inline (C1, high)

`triage-planner.ts:67`:
```ts
const policyCoordinate = `30910:${owner}:policy:${escapeDComponent(context.repository)}:current`
```
This is a character-for-character inlining of `buildDValue` (`coordinates.ts:84`: `` `${namespace}:${escapeDComponent(scope)}:${escapeDComponent(id)}` ``) with `namespace='policy'`, `id='current'`. It imports `escapeDComponent` from `coordinates.ts` — so the correct function was one named import away in a module already imported.

**Correct shape (confirmed):** `buildDValue('policy', context.repository, 'current')` (`coordinates.ts:84`), prefixed with `KIND_COLLABORATION_ENTITY` (`:16`). `assertPolicyCoordinate(value, repository)` at `coordinates.ts:170` exists to validate exactly this coordinate and is used elsewhere (`store/admin.ts:155`).

**Cost:** the inlined form skips `buildDValue`'s namespace validation and its `MAX_D_VALUE_BYTES` check (`coordinates.ts:80-90`), and it skips `escapeDComponent` on the `id`. The file-level comment at `coordinates.ts:4-10` states the design rule this violates: *"A relay-only client assembles no coordinate by hand."* If the `d`-value grammar ever changes, this string silently addresses a different replaceable event than every other call site.

### 5 — `split(':')[1] ?? ''` instead of the parser (C1, high)

Ten non-test sites: `admin-planner.ts:192,254,342`, `triage-planner.ts:66`, `worker/core.ts:282`, `ui/admin/app-registration-panel.tsx:54`, `store/intake.ts:14`, `store/customers.ts:166`, `store/guest-visibility.ts:129`, `entities/intake-fold.ts:16`.

**Correct shape (confirmed):** `coordinateParts(value).author` — `coordinates.ts:154-160` — which returns `{kind, author, d}` and throws `WireError` on anything malformed via `coordinateKind` (`:130`).

**Cost:** the `?? ''` is a universal fallback that converts "this coordinate is corrupt" into "the owner is the empty string". The empty owner then flows into coordinate construction — `admin-planner.ts:370` builds `` `30910:${owner}:${buildDValue(...)}` `` — producing `30910::policy:…`, a syntactically plausible coordinate that matches nothing on any relay while every layer reports success. The same repo has a comment describing this exact failure mode (`coordinates.ts:7-10`).

### 6 — `encodeGoJson(x as never)`: the wrong laundering for a real type problem (C3, high)

Fourteen non-test sites, concentrated in the planners and validators: `dashboard-planner.ts:79,104`, `admin-planner.ts:171,178,307,424`, `triage-planner.ts:77`, `protocol/presence.ts:101`, `protocol/app-install.ts:467,478,615`, `protocol/validate.ts:397,400,476`.

**Root cause — verified empirically.** `encodeGoJson` takes `JsonValue | undefined` (`canonical-json.ts:159`). `JsonValue` includes `JsonObject`, which has an index signature (`wire/types.ts:47-50`). TypeScript does not give `interface` declarations an implicit index signature, so an `interface`-typed payload is not assignable; a `type` alias of the same shape *is*. A probe compiled with the repo's own `tsc -p tsconfig.json` confirmed both halves:

```
src/__slop_probe.ts(8,7): error TS2322: Type 'Iface' is not assignable to type 'JsonValue'.
```
— with the structurally identical `type Alias` producing **no error**.

**Correct shape (confirmed):** declare these payload types as `type X = {…}` (or `interface X extends JsonObject`) and delete the casts.

**One cast is provably dead today.** `dashboard-planner.ts:79` reads `encodeGoJson(payload as never)` where `payload` is declared `const payload: JsonObject` at `:52`. A probe confirmed `encodeGoJson(payload)` typechecks with no cast at all.

**Cost:** `as never` is the most destructive available laundering — `never` is assignable to *every* type, so it suppresses not just the index-signature complaint but every future type error at that call. Pass a `Map`, a class instance, or a function and it compiles; `encodeGoJson` then emits `{}` or throws at runtime. These fourteen sites are all on the path that produces the bytes a Nostr event is signed over.

### 7 — Numeric Nostr kind literals (C1, med-high)

`coordinates.ts:13-18` exports `KIND_OPERATION = 1900`, `KIND_GIFT_WRAP = 1059`, `KIND_PRESENCE = 20900`, `KIND_COLLABORATION_ENTITY = 30910`, `KIND_TASK_CHECKPOINT = 30911`, `KIND_REPOSITORY = 30617`. `contextvm.ts:18-21` exports `KIND_CONTEXTVM_INTENT = 25910`, `KIND_SEAL = 13`, `KIND_STORED_GIFT_WRAP = 1059`, `KIND_EPHEMERAL_GIFT_WRAP = 21059`. `app-install.ts:38` exports `KIND_APP_INSTALL_CHALLENGE = 27235`. **Every kind the client uses already has a constant.**

**Event-construction sites using literals instead** (these are the ones that matter — a wrong kind here publishes an unaddressable event):

- `admin-planner.ts:169` `kind: 1900` → `KIND_OPERATION`
- `admin-planner.ts:300` `kind: 30910` → `KIND_COLLABORATION_ENTITY`
- `admin-planner.ts:422` `kind: 30910` → `KIND_COLLABORATION_ENTITY`
- `dashboard-planner.ts:97` `kind: 30910` → `KIND_COLLABORATION_ENTITY`
- `triage-planner.ts:75` `kind: 1900` → `KIND_OPERATION`
- `mutation/service.ts:313` `kind: 25910` → `KIND_CONTEXTVM_INTENT` (`contextvm.ts:18`, same package)
- `protocol/presence.ts:184` `kind: 20900` → `KIND_PRESENCE` (`coordinates.ts:15`)
- `materializer.ts:2237` `kind: 30911` → `KIND_TASK_CHECKPOINT`

**Comparison / guard sites using literals** (lower severity, same drift): `protocol/presence.ts:105`, `protocol/intake-events.ts:11`, `protocol/triage-events.ts:18`, `protocol/attachment-envelope.ts:67,75`, `ingest/conversation-events.ts:16`, `notification/evaluate.ts:158`, `entities/customer-entities.ts:131,140`, `analytics/burnup.ts:139`, `analytics/timeline.ts:125`, `analytics/entities.ts:43`, `analytics/customer-tier.ts:142,149`, `analytics/project-trend.ts:192`, `store/customers.ts:136`, `store/dashboards.ts:215`, `store/intake.ts:30,31`, `store/guest-visibility.ts:72`, `app/router.ts:73`, `mutation/nip59.ts:132` (mixes `KIND_STORED_GIFT_WRAP` and a bare `21059` **in one expression**, while `KIND_EPHEMERAL_GIFT_WRAP` is exported two lines from where the constant it does use is defined), `materializer.ts:351` (`parts[0] !== '30617'` — the kind as a *string* literal).

**One genuine gap:** `relay/pool.ts:458` uses `kind: 22242` (NIP-42 auth) and **no constant exists**. That one should be added, not just referenced.

**Cost:** `coordinates.ts` exists precisely to be the single source of truth for these numbers, and roughly 30 sites bypass it. Reading any one site, you cannot tell whether `30910` was chosen deliberately or copied. A protocol kind migration becomes a repo-wide grep for integer literals — the exact search that cannot be made safe.

### 8 — String-concatenated coordinates (C1, med-high)

`dashboard-planner.ts:70`, `admin-planner.ts:370`, `store/admin.ts:118,140,332`, `protocol/intake-events.ts:24` all build `` `30910:${author}:${buildDValue(...)}` ``. These sites correctly call `buildDValue` for the `d` component and then hand-prefix the kind and author.

**Correct shape (confirmed):** the constant is `KIND_COLLABORATION_ENTITY` (`coordinates.ts:16`), and the inverse operation already exists as `coordinateParts` (`:154`). The missing piece is a three-line `buildCoordinate(kind, author, d)` in `coordinates.ts` next to its parser — a net deletion once six sites call it.

**Cost:** six edits for one protocol change, and no validation that `author` is 32 bytes of hex (`isHex` at `coordinates.ts:122` is right there). Combined with finding 5, an empty owner produces `30910::…` at three of these sites.

### 9 — Six copies of the fake relay in e2e (S4, med-high)

`WorkerMock` is declared six times: `e2e/triage.spec.ts:13`, `e2e/complete-product.spec.ts:19`, `e2e/guest-visibility.spec.ts:15`, `e2e/admin.spec.ts:29`, `e2e/support/install-target.ts:544`, `e2e/support/realtime-relay.ts:99`. `SocketMock` is declared five times: `triage.spec.ts:24`, `complete-product.spec.ts:35`, `admin.spec.ts:93`, `install-target.ts:619`, `realtime-relay.ts:134`, plus a sixth inline socket in `task-workspace.spec.ts:76`. Every one implements the same always-accept relay, and the `OK`-frame line is byte-identical across six files:

```ts
this.emit('message', new MessageEvent('message', { data: JSON.stringify(['OK', message[1].id, true, 'saved']) }))
```
(`complete-product.spec.ts:35`, `triage.spec.ts:28`, `admin.spec.ts:117`, `task-workspace.spec.ts:78`, `realtime-relay.ts:140`, `install-target.ts:644`.)

**Correct shape (confirmed, exists):** `e2e/support/` is already the shared-harness directory, and two of the six copies already live there. `install-target.ts:619` is the most complete implementation and is the natural extraction target: one `e2e/support/browser-fixtures.ts` exporting an installer the four spec files call.

**Cost:** six harnesses drift independently, so "the e2e suite is green" means six different relays accepted six different things. When a spec fails, the first question — *is the app wrong or is this file's relay wrong?* — has a different answer per file. Note this is distinct from `src/test/relay-fixtures.ts:466` (`fakeRelayFleet`), which is a far richer scripted relay for unit tests; the e2e mocks cannot reuse it directly because they are serialised into the browser context by Playwright, but they can and should share one copy with each other.

### 10 — Seven index-signature launderings in the CRDT projection (C3, med)

`materializer.ts:1744, 1760, 1767, 1779, 1936, 1937` all read or write `(task as unknown as Record<string, unknown>)[field]` against a `TaskStateV3`.

**Correct shape (confirmed):** the legal field set is already **closed and enumerated in this file**. `SCALAR_FIELDS` is a `Map<string, ScalarKind>` at `:84`, consulted at `:558`; `STRING_SET_FIELDS` is a `Set` at `:78-81`, consulted at `:612` where an unknown field is *already rejected* with `rejection('invalid_field', …)`. Every name in both collections is a declared property of `TaskStateV3` (`protocol/task-state.ts:125-170`). Type those two collections as `keyof TaskStateV3` and narrow `field` once at the two validated boundaries (`:558`, `:612`) that already reject unknowns — the parse-at-the-boundary-once shape. The residual per-key value variance then confines to a single helper instead of six independent launderings.

**Cost:** this is the hottest correctness path in the client — it projects CRDT registers onto the task state that drives every view. A field-name typo, a `TaskStateV3` rename, or a field removed from the interface but left in `SCALAR_FIELDS` all typecheck cleanly and silently produce a task object with a property nothing reads.

### 11 — The timer seam type, declared eight times, `never`-cast eight times (C3, med)

The identical pair
```ts
readonly setTimeoutFn?: (handler: () => void, ms: number) => unknown
readonly clearTimeoutFn?: (handle: unknown) => void
```
is declared independently at `relay/pool.ts:39-40`, `relay/publisher.ts:17-18`, `relay/presence-registry.ts:21-22`, `ingest/pipeline.ts:66-67`, `mutation/transport.ts:39-40`, `worker/core.ts:70-71`, `app/tab-coordinator.ts:25-26`, `app/presence-client.ts:13-14`. Because the handle is typed `unknown`, every clear site must launder it: `pool.ts:260`, `publisher.ts:81`, `presence-registry.ts:84,107`, `pipeline.ts:272`, `transport.ts:135`, `presence-client.ts:103`, `tab-coordinator.ts:58`.

**Correct shape:** one exported seam type — `interface TimerSeam { setTimeoutFn?: (handler: () => void, ms: number) => ReturnType<typeof setTimeout>; clearTimeoutFn?: (handle: ReturnType<typeof setTimeout>) => void }` — imported by all eight. `ReturnType<typeof setTimeout>` is the stdlib-correct handle type and resolves the Node-vs-DOM divergence that `unknown` was papering over. `tsconfig.json:4` already loads both `DOM` and `WebWorker` libs.

Note the injectable-clock seam itself is a **good** pattern here — it is what makes `pool.test.ts` and `pipeline.test.ts` deterministic without sleeps. The slop is the eightfold redeclaration and the `unknown`, not the seam.

**Cost:** eight copies of one type, and eight `as never` casts that each disable all checking at a `clearTimeout` call. Passing the wrong handle silently fails to cancel a timer — a leak that no type error and no test surfaces.

### 12 — `withSigned*Event` written three times (S4, med)

`admin-planner.ts:435-437`, `dashboard-planner.ts:159-161`, `triage-planner.ts:94-97` are three copies of `{ ...plan.params, [key]: event as unknown as JsonValue }`. Two of the three derive `key` from the plan (`plan.eventParameter`, `plan.cliOperation === 'triage-accept' ? … : …`); one hardcodes it.

**Correct shape:** one `withSignedEvent(params, key, event)` in `mutation/`. Note that `triage-planner.ts:95` re-derives the key by re-testing `plan.cliOperation`, duplicating the decision already made at `:88` — the shared helper should take the key the plan already computed, as `admin-planner.ts` does via `plan.eventParameter`.

**Cost:** low individually, but this is the seam where a signed event enters the coordinator RPC parameters. Three copies means three places to get the parameter name wrong, and the `as unknown as JsonValue` (finding 6's pattern) means a wrong-shaped event is not caught.

### 13 — Schema strings inline beside their own constants (C1, med)

Twenty-one `SCHEMA_*` constants exist (`operation.ts:19`, `validate.ts:51-52`, `app-install.ts:36-37`, `customer-entities.ts:20-23`, `dashboard-entities.ts:26`, `notification/types.ts:1-6`, `notification/delivery.ts:8`, `tasktemplate/types.ts:26-27`, `savedview/types.ts:3-4`, `presence.ts:6`, `gate.ts:4`). The planners use none of them.

The sharpest instance: `app-install-planner.ts:163` writes `schema: 'manifest.app-install-challenge.v1'` while `:2-7` imports six symbols **from `../protocol/app-install`** — the very module that exports `SCHEMA_APP_INSTALL_CHALLENGE_V1` at `:36`.

**Cost:** a schema version bump (`.v1` → `.v2`) must find string literals rather than follow references. `triage-planner.ts:53` already shows the hazard live, switching between `'manifest.intake-decision.v2'` and `'manifest.intake-decision.v1'` as untracked literals.

### 14 — `window as any` across the e2e harness (C3, med)

Twenty-nine sites: `e2e/support/realtime-relay.ts:60,118,131,132,144,150,159,167,172,182,183,187,192,196,200,205,215,221` and `e2e/support/install-target.ts:562,571,589,629,637,647,670,671,672,677,678`. (Line numbers verified against source, not taken from the probe.)

These are Playwright `page.evaluate` browser-context callbacks shimming injected globals. **Verified: none of them indicates a production type defect** — no `web/src` type is too narrow here; the harness is genuinely reaching for globals it injected itself.

**Correct shape:** one ambient declaration in `e2e/support/` — `declare global { interface Window { __realtime: RealtimeState; __relayReceived: unknown[]; __coordinatorAnswer: Promise<unknown>; __manifestSign(raw: string): Promise<string>; nostr: unknown } }` — which is how TypeScript is designed to type test-injected globals. `tsconfig.json:32` already includes `e2e` in the program.

**The one that matters:** `realtime-relay.ts:221` — `async state(client: ClientName): Promise<any>`. This leaks `any` out of the harness and into the spec files' assertions, so every `expect(...)` against a relay state object in the realtime specs is unchecked. Harness-internal `as any` is low severity; an `any` in a **return type consumed by assertions** is where it becomes false confidence.

### 15 — Two casts removable by one keyword (C3, low-med)

`analytics/project-trend.ts:89-90`:
```ts
tasks: sample.tasks as unknown as JsonValue,
subprojects: sample.subprojects as unknown as JsonValue,
```
**Verified by compiler probe:** `TaskRollup` is declared `export interface TaskRollup` at `analytics/project-graph.ts:95`, and `interface`-declared types are not assignable to `JsonValue` (error TS2322), whereas the structurally identical `type` alias is. Changing `interface TaskRollup` / `interface SubprojectRollup` to `type` aliases deletes both casts with no other change.

**Cost:** small, but this is the analytics path that feeds `facts_digest` (`project-trend.ts:84`), a value used to decide whether a cached answer can be trusted. Casts around digest inputs are the worst place to hold a suppressed type error.

### 16 — The UI cast that exists to evade the boundary test (C3, low-med)

`ui/task/task-summary.tsx:53-57`:
```ts
function currentValue(workspace: TaskWorkspace, field: string): string {
  if (field === 'title') return workspace.task.title
  if (field === 'status') return workspace.task.status
  const value = (workspace.task.state as unknown as Record<string, unknown>)[field]
```
The two special cases are hand-maintained, and the fallback casts away the protocol type.

**Diagnosis:** `product-boundaries.test.ts:20` **forbids** `.tsx` modules from importing `domain/protocol`, so this file cannot name `keyof TaskStateV3` even though `field` originates from `PendingIntent.field` (`app/pending-intents.ts:22,24`, typed `string`).

**Correct shape:** `app/view-models.ts` is the presentation-safe projection layer the same test *requires* `SettingsView.tsx` to use (`product-boundaries.test.ts:23-26`). A `taskFieldValue(workspace, field)` accessor belongs there; the `.tsx` file then imports a permitted module and the cast and both special cases disappear.

**Cost:** the cast is a boundary violation wearing a type-system disguise — it reaches into `domain/protocol` data while satisfying the grep that bans importing `domain/protocol`. That makes the architecture test report a boundary that is not actually held.

### 17 — A barrel nobody imports (S7, low)

`domain/notification/index.ts` (19 lines) re-exports eight symbols from `./evaluate`, a wildcard `export * from './types'`, and six from `./delivery`. **Verified by grep across all of `src/` and `e2e/`: zero modules import it, and zero modules import its underlying files from outside `domain/notification/`.**

**Correct shape: delete it.** For contrast, the other three barrels are *not* findings — `materializer/index.ts` has 12 consumers, `tasktemplate/index.ts` has 5, `savedview/index.ts` has 2 — and `sdk/ts/manifest/src/index.ts` is the correct shape for a published package's public surface.

**Cost:** a dead file that reads as public API, plus `export *`, which defeats tree-shaking and makes the module's surface unreviewable. (Context, not a finding under this brief's scope: the whole `domain/notification/` package appears to have no non-test consumer. That is a *wiring* question for a production-readiness pass, not a shape question.)

### 18 — `window as unknown as NonceSource` (C3, low)

`app/install-client.ts:26` and `:36` default their scope parameter to `window as unknown as NonceSource` / `NavigationTarget`. The casts are needed only because the hand-written structural types are *narrower* than the DOM's: `NonceSource.crypto.getRandomValues<T extends Uint8Array>` (`:17-19`) versus the stdlib's `<T extends ArrayBufferView | null>`.

**Correct shape:** `interface NonceSource { crypto: Pick<Crypto, 'getRandomValues'> }` and `interface NavigationTarget { location: Pick<Location, 'assign'> }`, after which `window` assigns with no cast. Both `Crypto` and `Location` come from the `DOM` lib already loaded at `tsconfig.json:4`.

**Cost:** the file's own comment (`:1-14`) explains that this module exists to be the *only* impure seam in the install flow. A double cast at that seam means the one place the codebase isolates for auditing is the one place the type system is switched off.

### 19 — `store/admin.ts` re-validates what certified validators own (S1) — **needs review**

`domain/store/admin.ts` is 456 lines with 13 `catch` blocks, 12 of which are `catch { return null }` or `catch { return false }` (`:31, 47, 64, 89, 155, 167, 181, 285, 308, 316, 343, 430`). It hand-rolls structural validation for eight schema families — `manifest.role-grant-snapshot.v1/v2/v3` (`:23`), `manifest.identity-authority.v1` (`:126`), `manifest.identity-binding.v1` (`:137`), `manifest.repository-policy.v1` (`:150`), `manifest.organization-team.v1` (`:163`), `manifest.workflow-configuration.v1` (`:293`) — with local helpers `object()` (`:27`), `text()`, `strings()`, `optionalScope()`, `exactFields()`, `validMethod()` (`:41`), `canonicalIssuer()` (`:46`).

**The layer asymmetry is real and confirmed.** Its siblings delegate: `store/intake.ts:30-31` calls `validateIntakeRequestEvent` and `validateTriageDecisionEvent`; `store/customers.ts` uses `domain/entities/customer-entities`. And `domain/entities/` holds certified validators with a consistent signature — `validateCustomerData` (`customer-entities.ts:148`), `validateConversationOriginsData` (`:271`), `validateSLAPolicyData` (`:312`), `validateRoutingRulesData` (`:355`), `validateDashboardData` (`dashboard-entities.ts:331`), `decodeAppRegistration` (`app-registration.ts:205`). `store/admin.ts`'s eight families are the ones with **no** such validator, so it grew its own.

**Why this is "needs review" and not a defect:** the correct shape — certified `validateRepositoryPolicyData` / `validateOrganizationTeamData` / `validateRoleGrantSnapshotData` in `domain/entities/`, Go-corpus-certified like their siblings — is *more* code than exists today, and per this audit's rules that disqualifies it as a confirmed finding. It is recorded because the asymmetry predicts where the next drift will happen.

**One sub-part IS confirmed, and is finding 13:** the eight schema strings at `:23, 126, 137, 150, 163, 293` should be `SCHEMA_*` constants like the 21 that already exist.

**Cost if left:** every failure collapses to `null` with no reason code, and `worker/messages.ts:289,451` already carries a `readonly reasons: readonly string[]` evidence channel that is the right home for "N rows failed to decode". Today a schema drift between the hand-rolled check here and the certified check in Go is indistinguishable from "the operator has no grants" — the UI renders an empty, confident admin screen.

---

## Top 5

1. **`descriptorFor()` called and discarded at 4 sites, while the data it returns is hand-written at 5** — `admin-planner.ts:173,294,419`, `dashboard-planner.ts:91`, against `registry.ts:22-28,147`. The Go-certified registry is consulted purely as an assertion, then the correlated 4-tuple it holds is re-typed by hand into a 10-parameter call. This is the structural root of findings 1, 2, 3, 12 and 13, and it defeats the exact "second source of truth" hazard `registry.ts:4-16` says the design exists to prevent.

2. **`encodeGoJson(x as never)` at 14 sites on the event-signing path** — `dashboard-planner.ts:79,104`, `admin-planner.ts:171,178,307,424`, `triage-planner.ts:77`, `app-install.ts:467,478,615`, `validate.ts:397,400,476`, `presence.ts:101`. Compiler-verified root cause: `interface` lacks an implicit index signature; a `type` alias fixes it. `never` is assignable to everything, so these casts suppress *all* future type errors at the point where bytes to be signed are produced — and `dashboard-planner.ts:79` is already provably unnecessary.

3. **Coordinates and kinds assembled by hand, against a module built to prevent it** — `triage-planner.ts:67` reimplements `buildDValue` inline; `split(':')[1] ?? ''` at 10 sites replaces `coordinateParts().author`; ~30 numeric kind literals bypass the `KIND_*` constants. `coordinates.ts:4-10` states the rule ("assembles no coordinate by hand") that its own callers break. The `?? ''` fallback turns a corrupt coordinate into a well-formed one that matches nothing, with no error anywhere.

4. **Three hand-rolled kind-30910 event builders, when a fourth planner already shows the right shape** — `admin-planner.ts:419-426,294-309` and `dashboard-planner.ts:91-106` versus `app-install-planner.ts:177` → `unsignedAppInstallChallenge` (`app-install.ts:615`). The fix is not invention; it is making three files do what the fourth already does.

5. **Six copies of the fake relay in e2e, and an `any` leaking into spec assertions** — `WorkerMock` ×6, `SocketMock` ×6, with the `OK`-frame line byte-identical across six files, while `e2e/support/` already exists and already holds two of the copies. Compounded by `realtime-relay.ts:221` returning `Promise<any>`, which makes every realtime-spec assertion against relay state unchecked. Green e2e currently means six different relays accepted six different things.

---

## Appendix — audited and found clean

`sdk/ts/manifest` (zero runtime deps; 2 casts, both in tests; `src/index.ts` is a correct published-package facade). Dependency pinning in both `package.json` files. Logging discipline. Error-swallowing outside `domain/store`. Regex usage. Env-flag and config surface. Test honesty — the corpus-driven cross-language tests in `src/test/corpus-digests.test.ts`, `protocol/validate.test.ts` and `protocol/operation.test.ts` are a notably strong pattern and should not be mistaken for tautology. Comment quality. `src/domain/product-boundaries.test.ts` and `src/domain/no-server-dependency.test.ts` as load-bearing architecture enforcement. `app/settings-client.ts` and `app/storage-client.ts` as policy-owning facades rather than empty wrappers.
