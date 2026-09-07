# Analytics/insights rollout (Phase 3, `nostrig-5t7`)

Closure record for the Phase 3 "Analytics/insights" workstream: measures and
dimensions over retained canonical history, cycle velocity from signed close
snapshots, project/initiative trends over the roadmap graph, dashboards as
signed state, and the certified web surface. The workstream's acceptance
criterion — *"Analytics can be rebuilt from canonical history and declares
incomplete relay coverage"* — is proven at the CLI (permutation tests in
`internal/analytics`) and in the browser (worker-boundary wipe/resync test in
`web/src/worker/dashboards.test.ts`).

## What landed

| Item | Deliverable |
|---|---|
| `nostrig-tew` | `internal/analytics`: closed v1 measure vocabulary (`throughput`, `cycle_time`, `lead_time`, `wip`, `scope_change`, `points`) × closed dimension vocabulary (`team`, `project`, `cycle`, `state_category`, `assignee`, `customer_tier`) under `manifest.analytics-series.v1`; instants are the signed `created_at` of the effecting operation per materializer causal order; `VerifyAnalyticsSeries`; `manifest analytics series`. |
| `nostrig-1gf` | Velocity trends (`manifest.analytics-velocity-trend.v1`) consuming SIGNED close snapshots — a closed cycle's velocity is never recomputed from live state — with rollover mutual-pin verification and re-derived start scopes (omitted, never estimated, when the replay refuses); open-cycle burnup (`manifest.analytics-burnup.v1`) at the cycle's own signed boundaries; `manifest analytics velocity|burnup`. |
| `nostrig-xcf` | Project/initiative trends (`manifest.analytics-project-trend.v1`) reusing `project.BuildGraph`/`ComputeRollup` at sampled instants, membership as the signed scalar at each instant; health history as discrete signed readings, never interpolated; missing child evidence declared per sample; `manifest analytics project|initiative`. |
| `nostrig-j3a` | `manifest.dashboard.v1`: dashboards as signed state under the saved-view scope/lineage model — stored QUESTIONS (closed chart × closed question kinds), answers derived at render; full registry family (`dashboard/create|update|delete|get|list`) with grants/CAS; `manifest dashboard …` incl. `render` at one shared evidence frontier. |
| `nostrig-05u` | Certified web surface: Go-owned vectors for the series derivation and dashboard entity validation, `/dashboards` + `/dashboards/:id` with a typed editor, velocity from signed snapshots on cycle screens, worker-boundary rebuild/coverage acceptance. |

## Frozen vocabularies

The measure, dimension, bucket, chart-type, and question-kind vocabularies are
CLOSED. An unknown value is refused at validation — in the coordinator's exact
words, identically in Go and in the browser (certified against
`internal/protocol/testdata/web/v1/dashboard-entities.json`). **Extending any
of them is a new schema name**, never a new value: a reader promised
`manifest.analytics-series.v1` must never meet a measure it was not promised.
The browser restates the series vocabularies
(`protocol.DashboardSeriesMeasures` et al.) because the protocol layer cannot
import the analytics layer; the drift-rule test in
`internal/analytics/vocabulary_drift_test.go` and
`web/src/domain/analytics/corpus.test.ts` keep every copy byte-agreed.

## No forecasting in v1

Every number this workstream ships is a derivation from retained signed
history at explicit instants. Projection forward — burn-down forecasts,
completion-date estimates, trend lines extrapolated past the last signed
instant — rests on assumptions (velocity stationarity, scope freeze, working
calendars) that signed history cannot supply. It is therefore an **extension
under a new schema name that states its assumptions explicitly**, not a
rendering choice. Nothing in the CLI tables, the dashboard charts, or the web
surface draws an extrapolated value, and the health history renders as
discrete signed readings (steps/points) because the value between two
readings is unknown, not interpolated.

## The browser-vs-CLI frontier boundary

The browser derives from **its own projections at its own qualified
frontier**; the CLI derives from its local index at its frontier. The two
produce byte-identical facts digests **only when they stand at an equal
frontier** — the same retained signed events. At different frontiers they
legitimately differ, and that difference is the evidence system working, not
a port defect: every derivation carries the frontier it was read at, and the
digests exist precisely so two readings can be compared rather than trusted.
The certified corpus (`internal/analytics/testdata/web/v1/analytics-series.json`)
proves the equal-frontier case byte-for-byte across six measure/dimension
questions.

Per-widget honesty in the browser follows the same rule the CLI applies:
bounded-incomplete coverage names its gaps, a widget that cannot be derived
states itself without hiding the rest, and a saved-view count under unproven
coverage declares every unsettled membership rather than reporting a clean
number.

## Deferred with named follow-ups

1. ~~**Browser derivations for `burnup-cycle`, `project-trend`, and
   `initiative-trend` widgets.**~~ **CLOSED by `nostrig-3uc`.** All three now
   derive in the browser from certified Go-owned corpora
   (`analytics-burnup.json`, `analytics-project-trend.json`), and the widget
   renders the derivation instead of stating a deferral. The refusal string
   "not ported to the browser in v1" is gone from the shipped path and both
   the worker-boundary test and the dashboard UI test assert its absence
   (fail-if-improved).

   Two things were larger than the series precedent and are worth naming.
   **Burnup has no window parameter**: the window is the cycle's own signed
   dates in its own signed IANA zone, so the browser resolves the zone itself
   rather than being handed instants — the corpus uses `America/Los_Angeles`
   so a UTC identity cannot pass by accident. **Project-trend needed a real
   port of `project.BuildGraph`/`project.ComputeRollup`**, not a reuse of
   `web/src/domain/entities/roadmap.ts`: that existing certified port answers
   a screen's question with a simplified descendant walk and carries no
   subproject rollup, rollup policy, or gap vocabulary. It also needed the
   retained project *revision history*, which the projection store does not
   keep — the derivation recovers it from the retained signed events, because
   a trend reduces the roadmap as it stood at each instant and today's
   definition applied backwards would be a different (wrong) answer.

   Velocity was **not** ported and did not need to be: `velocity-chain` was
   never on the deferral list and already reads the signed close snapshots
   from the browser's cycle entities.
2. ~~**Protected lifecycle actions and the delete family in the TS
   materializer.**~~ **CLOSED by `nostrig-93l`.** The port previously folded
   only the item-2 subset (field/set-clear, set add/remove, plain lifecycle
   transitions, `archive`); `defer`, `undefer`, `reopen`, `unarchive`,
   `duplicate-merge`, `supersede`, and `delete/*` were rejected, so a
   repository using them derived at a reduced frontier in the browser. The TS
   materializer now folds the whole lifecycle action vocabulary and the whole
   delete family, certified byte-identical against five new Go-owned vectors
   (`lifecycle-reopen-regression`, `lifecycle-protected-family`,
   `delete-live-task`, `delete-completed-purge`, `reopen-then-delete`,
   `delete-refusals`) over 45 additional frozen arrival orders — the last of
   those pinning every refusal the delete family owns, so the browser says
   them in the coordinator's exact words rather than merely declining. Regression
   (`completed→reopened→completed`) and deletion-exclusion are consequently
   derivable in the browser: `series.ts` already folded `deleted_at`,
   `archived_at`, and the re-completion count, but `deleted_at` could never be
   set because the delete ops never applied. Closing the port boundary closed
   the analytics disagreement without touching the series derivation.

   Certifying it surfaced three real divergences the previous corpus could not
   see, all fixed in the port: a plain transition to a `started` destination
   wrongly cleared `closed_at`/`close_reason` (Go retains them; only a
   non-terminal, non-started destination clears); the causal lifecycle state
   was read from the compacted registers rather than re-derived from the
   ancestor operations, so a restore erased the soft delete a concurrent
   sibling still had to witness; and the causal read lacked Go's
   dominance filter, letting a backdated ancestor outrank the descendant that
   overwrote it. The published checkpoint of a purged task now redacts to the
   purge tombstone and drops its conflicts, as Go's does.
3. ~~**The `customer_tier` dimension in the browser.**~~ **CLOSED by
   `nostrig-50k`.** The dimension admits in the browser and derives
   byte-identically. It attributes through APPLIED triage/accept decisions —
   taken from the certified intake fold, not a local guess — and reads the
   customer's tier from the revision in force at the intake's **admission
   cut**, which is the `nostrig-4k5.5` rule the customer report uses.

   The corpus was extended **additively**: `analytics-series.json` grew from
   29 to 42 carried events (intake requests, customer revisions, triage
   decisions) and from 7 to 9 vectors, and every pre-existing vector is
   byte-identical — verified by diffing the regenerated corpus against the
   committed one, not assumed. The generator previously filtered its carried
   events down to task operations; that filter would have made the new
   vectors unreachable for the browser, so it now carries the attribution
   evidence too and the corpus stays self-contained.

   The fixture is built to **discriminate**: `acme` is created `standard`,
   becomes `strategic` before its intake is submitted, and becomes
   `enterprise` long after, while an archived `aardvark` links the same
   intake and sorts first by coordinate. A port that read the current tier,
   or that took the first link without checking archived, lands on
   `enterprise` and fails. `enterprise` appearing in no group is the single
   assertion that proves both halves of the rule.

   Customer attainment **reports** remain Go-only by the documented 4k5.6
   boundary; this closed the analytics dimension, not that surface.
4. **Open-cycle live velocity points in the browser** carry task counts only
   (points require the estimate fold at the open tip); the widget labels them
   `open (live count)` against the signed closed points. This is unchanged by
   `nostrig-3uc`: it is a property of the velocity widget, which was never
   deferred, and not of the burnup port that landed beside it.

## Evidence

- CLI: `internal/analytics` — permutation independence to byte-identical
  output for every derivation family; coverage gaps flip to
  `bounded_incomplete` with `gap:<relay>:<id>:<reason>` named while facts
  digests stay unchanged; verifiers refuse inflated aggregates, stripped
  facts, and foreign frontiers.
- Signed-state discipline: `TestVelocityTrendIgnoresLiveTamperingAfterClose`
  proves live mutation after a close moves nothing; the browser reads the
  same snapshots from its cycle entities (`velocity_*_signed` on the cycles
  screen, the velocity widget on dashboards).
- Web: `make web-test` (certified corpora consumed in place from the Go
  packages), `web/src/worker/dashboards.test.ts` (wipe IndexedDB → resync →
  `toEqual` on the full render; failed relay → declared incomplete), axe on
  `/dashboards` and `/dashboards/:id` in unit and Playwright tiers.
