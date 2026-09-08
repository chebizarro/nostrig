# Phase 3 acceptance criteria — cross-workstream audit

Workstream `nostrig-x7v` (Replacement acceptance), item 3 `nostrig-y1wj`.
Manifest: [`test/acceptance/replacement/criteria.json`](../../test/acceptance/replacement/criteria.json).
Rule tests: [`test/acceptance/replacement`](../../test/acceptance/replacement) — run by `make test`, and therefore by `make check` and by CI on every push.
Group target: `make acceptance-phase3-criteria`, also in `make check`.
Companion ledgers: [`phase3-replacement-inventory.md`](phase3-replacement-inventory.md) — the same repository by replacement category — and [`phase3-cross-language-convergence.md`](phase3-cross-language-convergence.md), which carries the certified Go↔TypeScript corpora the analytics, notification, saved-view and offline-convergence rows rest on. `TestTheCriteriaAuditCitesTheCertifications` requires every browser test a criterion leans on to be a consumer that ledger names.

The plan states eight acceptance criteria for Phase 3. Each was proved by the
workstream designed to prove it, and after eleven workstreams nobody had asked
whether all eight still hold *together*, or whether the evidence they rest on
still exists. This is that audit.

It is deliberately a different question from the inventory's. The inventory asks
"is every category the plan promised to replace delivered, and what proves it".
This asks "does every sentence in the plan's acceptance list still hold". The two
have to rest on the same evidence, and a rule test enforces that they do.

## What holds this honest

Six rules stand behind the table, and none of them reads prose.

1. **`TestTheAuditCoversEveryCriterionThePlanStates`** parses the criteria out of
   the plan and matches them against the rows one for one. A criterion added to
   the plan and not to the audit fails; so does a row the audit invented. The
   audit cannot be a selection.
2. **`TestEveryCriterionCitesEvidenceThatExistsAndRuns`** resolves every citation
   against the tree — Go tests by parsing the package's sources for a top-level
   `func TestX(t *testing.T)`, web files against the vitest and Playwright
   configs — and follows the cited `make` target until it finds the package
   actually being run. **A criterion with no proving test is a GAP**, and it
   fails here rather than reading as prose.
3. **`TestEveryCriterionIsProvenBySomethingCIRunsOnAPush`** discards the nightly
   jobs and requires each criterion to rest on something the per-push CI runs.
4. **`TestTheGroupTargetRunsEveryCitedGoTest`** parses the
   `acceptance-phase3-criteria` recipe and checks the union in both directions:
   every cited Go test is named in its `-run` alternation and every package is
   listed, and the target runs nothing no criterion cites. The group cannot
   quietly become a subset, and it cannot quietly become a superset either.
5. **`TestTheInheritedPhase2LimitsAreStillTrue`** re-resolves the two Phase 2
   partials Phase 3 inherited (see below).
6. **`TestTheTwoLedgersAgree`** requires every criterion to name inventory
   categories that exist, and every piece of evidence it rests on to be evidence
   the inventory also cites. Disagreement between the two ledgers is itself the
   defect.

## 1. The criteria

<!-- BEGIN GENERATED: criteria-table (regenerate: go test ./test/acceptance/replacement -update) -->

_Generated from [`test/acceptance/replacement/criteria.json`](../../test/acceptance/replacement/criteria.json). Do not edit this region by hand; run `go test ./test/acceptance/replacement -update`._

**8 criteria: 6 PASS, 2 PARTIAL, 0 GAP.** Group target: `make acceptance-phase3-criteria` (in `make check`).

| Criterion | Owning workstream | Proving tests | State |
| --- | --- | --- | --- |
| **daily-operation**<br>A team can operate daily without Linear for issues, projects, cycles, views, triage, notifications, integrations, analytics, and administration. | nostrig-x7v (replacement acceptance), over every Phase 3 workstream | `test/acceptance/replacement/dailyjourney.TestATeamOperatesAWholeWeekWithoutLinear · make acceptance-replacement` | **PASS** |
| **offline-convergence**<br>Web and CLI clients converge after offline changes and display unresolved conflicts. | nostrig-dj3 (offline queue), nostrig-820 / nostrig-e54 (web client) | `internal/mutationqueue.TestFlushLifecycleEndsInMaterialized · make test`<br>`internal/mutationqueue.TestOnlineOnlyOperationsAreRefusedBeforeStorage · make test`<br>`internal/mutationqueue.TestAuthoritativeRefusalsFreezeTheEntry · make test`<br>`internal/mutationqueue.TestIncompleteEvidenceLeavesTheEntryPublished · make test`<br>`cmd/manifest.TestTaskUpdateQueuesOfflineAndIsInspectable · make test`<br>`cmd/manifest.TestQueueFlagRefusesOnlineOnlyOperations · make test`<br>`internal/taskfabric.TestMutationContractExport · make test`<br>`internal/materializer.TestPartitionMergeConvergence · make test`<br>`internal/materializer.TestSetElementConflictUsesCausalLWWAndRetainsDifferentLoser · make test`<br>`web/src/domain/mutation/registry.test.ts :: declares only operations the coordinator actually exposes · make web-test`<br>`web/src/domain/mutation/service.test.ts :: refuses a conflict resolution when its observed checkpoint has moved, before signing · make web-test`<br>`web/e2e/task-workspace.spec.ts · make web-e2e`<br>`web/e2e/offline-shell.spec.ts · make web-e2e` | **PARTIAL**<br><br>_Declared limits:_<br>Each surface is proven on its own side: the CLI queue in Go (eligibility, flush to materialized, stale base frozen as conflicted, incomplete evidence left published) and the web queue in TypeScript. NO single scenario has a web client and a CLI client both queue offline and then converge together, because that needs a browser and a Go process in one test.<br>The bridge between the two is a shared certified artifact rather than a shared run: both sides derive queue eligibility from the exported registry contract internal/taskfabric/testdata/v1/mutation-contract.json, and the web port is held to it by web/src/domain/mutation/registry.test.ts.<br>Convergence itself is proven at the layer that owns it -- the materializer, over partitions and every arrival permutation -- rather than between two clients. |
| **reversible-imports**<br>Imports preserve original identifiers and can be reversed through signed inverse operations. | nostrig-1pd (imports/exports) | `internal/importbatch.TestLinearFixtureJourneyUsesSignedReversalAndNamesInterference · make test`<br>`internal/importbatch.TestReversalTombstonesInReverseDependencyOrder · make test`<br>`internal/importbatch.TestDeriveManifestPinsBatchPurelyFromHistory · make test`<br>`internal/importbatch.TestThirdPartyEditIsRefusedItemWiseWithCitedEvents · make test`<br>`internal/importinterchange.TestLinearJSONFixtureMapsNestedCatalogsNotesAliasesAndAttachments · make test`<br>`test/acceptance/replacement/dailyjourney.TestATeamOperatesAWholeWeekWithoutLinear · make acceptance-replacement` | **PASS** |
| **app-scope-ceiling**<br>API applications cannot exceed their referenced grant scopes. | nostrig-8h5 (API ecosystem) | `test/acceptance/apiecosystem.TestInstalledAppIsAdmittedForExactlyItsProfileMethods · make acceptance-api-ecosystem`<br>`test/acceptance/apiecosystem.TestDeclaringAProfileIsNotConsentToIt · make acceptance-api-ecosystem`<br>`test/acceptance/apiecosystem.TestRotatingAnInstallationRetiresTheOldGrantAndAdmitsTheNew · make acceptance-api-ecosystem`<br>`test/acceptance/apiecosystem.TestAppRevocationRendersTheInstallationInert · make acceptance-api-ecosystem`<br>`test/acceptance/apiecosystem.TestRebuildPreservesTheInstallationAndTheAppProjection · make acceptance-api-ecosystem`<br>`test/acceptance/replacement/dailyjourney.TestATeamOperatesAWholeWeekWithoutLinear · make acceptance-replacement` | **PASS** |
| **loop-safe-forge**<br>Git integration avoids update loops through revision and origin tracking. | nostrig-9hb (development automation), nostrig-gt7 (integrations platform) | `test/acceptance/developmentautomation.TestForgeWriteEchoDoesNotCreateUpdateLoop · make acceptance-development-automation`<br>`test/acceptance/developmentautomation.TestGitHubWebhookMergeLifecycleAndEchoSuppressionJourney · make acceptance-development-automation`<br>`internal/developmentautomation.TestGiteaSourceSuppressesManifestStatusEcho · make test`<br>`internal/developmentautomation.TestGitHubSourceSuppressesManifestStatusEcho · make test`<br>`internal/developmentautomation.TestGitLabSourceSuppressesReservedManifestStatusEcho · make test`<br>`internal/developmentautomation.TestObservationOriginCollisionRollsBackCursor · make test`<br>`internal/developmentautomation.TestObservationPlanningReconsidersChangedRuleRevision · make test`<br>`internal/forgewriter.TestProviderForgeWritersConformance · make test` | **PASS** |
| **rebuildable-analytics**<br>Analytics can be rebuilt from canonical history and declares incomplete relay coverage. | nostrig-5t7 (analytics/insights) | `internal/analytics.TestAnalyticsSeriesIsPermutationIndependent · make test`<br>`internal/analytics.TestAnalyticsSeriesCoverageGapIsBoundedIncompleteAndNamed · make test`<br>`internal/analytics.TestVelocityAndBurnupArePermutationIndependent · make test`<br>`internal/analytics.TestVelocityAndBurnupDeclareCoverageGaps · make test`<br>`internal/analytics.TestProjectTrendIsPermutationIndependent · make test`<br>`internal/analytics.TestProjectTrendDeclaresCoverageGapsOutsideTheDigest · make test`<br>`internal/analytics.TestVerifyAnalyticsSeriesRefusesTampering · make test`<br>`web/src/worker/dashboards.test.ts :: rebuilds an identical render from relays after a full local wipe · make web-test`<br>`web/src/worker/dashboards.test.ts :: declares a failed relay as bounded incomplete with the gap named · make web-test` | **PASS** |
| **provider-independent-reconstruction**<br>Hosted service loss does not prevent reconstruction from team-selected relays and backups. | nostrig-3j4 (operational hardening) | `test/acceptance/opshardening.TestJourney1ReconstructionAfterTotalHostedServiceLoss · make acceptance-ops-hardening`<br>`test/acceptance/opshardening.TestJourney1TamperedArchiveIsRefused · make acceptance-ops-hardening`<br>`test/acceptance/opshardening.TestJourney2RelayFailoverKeepsEveryWrite · make acceptance-ops-hardening`<br>`test/acceptance/opshardening.TestJourney5OneTenantsCatastropheDoesNotTouchAnother · make acceptance-ops-hardening`<br>`internal/backup.TestReconstructionFromArchiveProducesByteIdenticalProjections · make test` | **PASS** |
| **accessibility-baseline**<br>Accessibility, keyboard navigation, and responsive PWA behavior meet the documented product baseline. | nostrig-e54 (complete web product), closed by nostrig-btr | `web/e2e/accessibility.spec.ts :: every product route is axe-clean at · make web-e2e`<br>`web/e2e/accessibility.spec.ts :: keyboard-only shell journey and explicit reduced motion · make web-e2e`<br>`web/e2e/accessibility.spec.ts :: realtime presence, relay health, and pending ghost are axe-clean under reduced motion · make web-e2e`<br>`web/e2e/product-shell.spec.ts :: keyboard navigation skips, restores focus, and announces without reload · make web-e2e`<br>`web/e2e/relay-only.spec.ts :: is installable: a manifest with icons and a registered shell service worker · make web-e2e` | **PARTIAL**<br><br>_Declared limits:_<br>The BEHAVIOUR is proven and proven broadly: all 23 product routes are axe-clean at 1280px and at 360px, the keyboard-only journey skips, restores focus and announces route changes without a reload, presence and relay-health surfaces stay axe-clean under reduced motion, and the app is installable with a manifest, icons and a registered service worker.<br>The BASELINE is not documented. The criterion measures the product against 'the documented product baseline', and no document states one -- no WCAG level is promised, no route or viewport coverage is committed to, and no rule requires a new route to join the axe sweep. The suite is therefore its own de-facto baseline: it can be narrowed without contradicting any written promise. |

### Inherited Phase 2 limits

Phase 2 closed with three PARTIAL criteria, two of which Phase 3 inherited. Both are held by an assertion that FAILS on the day the deferral is lifted, and both assertions are re-resolved here so an inherited limit cannot quietly stop being true without this audit noticing.

| Inherited limit | Phase 2 criterion | Still true today | Fail-if-improved assertion |
| --- | --- | --- | --- |
| removed-member content encryption | Removed members cannot decrypt future private events | Partly lifted and still inherited. MEMORY content is now sealed under the team epoch key, and the removed-member claim is proved over real content for that family. TASK, ATTACHMENT and SEARCH content remains plaintext, so for those families the sentence still means the epoch key itself, notification delivery, and epoch-key distribution. | `test/acceptance/team.TestPrivateTagsHoldAndOnlyMemoryContentIsEncrypted · make acceptance-team` |
| projected export completeness | A team can export its complete canonical and projected state without access to the hosted UI provider | The projected export improved in Phase 3 -- it now carries projects, cycles, saved views and templates -- and still declares five omitted families as bounded_incomplete rather than implying emptiness. | `test/acceptance/team.TestTeamExportsItsStateWithNoHostedProvider · make acceptance-team` |

<!-- END GENERATED: criteria-table -->

## 2. Reading the two PARTIAL rows

Neither PARTIAL is a broken mechanism. Both are a claim that is narrower than the
sentence it answers, and in both cases the narrowing is stated rather than
implied.

**`offline-convergence`** — the criterion is a conjunction, and the conjunction
is what is missing. The CLI queue is proven in Go: eligibility derived from the
registry, a flush that ends in materialized, a stale causal base frozen as
conflicted rather than retried, incomplete evidence leaving an entry published
rather than guessing. The browser queue is proven in TypeScript against the same
exported contract — `internal/taskfabric/testdata/v1/mutation-contract.json` —
so the two surfaces cannot disagree about which operations may be queued at all.
Convergence is proven at the layer that owns it, the materializer, over
partitions and every arrival permutation. What no test does is put a browser and
a Go process in one scenario, have both queue offline, and watch them converge;
that needs two runtimes in one test. This row rests on a declared limit rather
than an executable guard, because nothing asserts the *absence* of such a
scenario.

**`accessibility-baseline`** — the behaviour is proven and proven broadly: all 23
product routes axe-clean at 1280px and 360px, a keyboard-only journey that skips,
restores focus and announces route changes without a reload, presence and
relay-health surfaces axe-clean under reduced motion, and an installable app with
a manifest, icons and a registered service worker. What does not exist is the
*documented product baseline* the criterion measures against. No WCAG level is
promised, no route or viewport coverage is committed to, and no rule requires a
new route to join the axe sweep. The suite is its own de-facto baseline, which
means it can be narrowed without contradicting anything written down. That is a
documentation gap rather than a behavioural one, and the two are worth keeping
apart: what a user gets today is strong, and what the product has promised is
unwritten.

## 3. Inherited Phase 2 limits

Phase 2 closed with three PARTIAL criteria. Two were inherited by Phase 3, and
both are held by an assertion that **fails on the day the deferral is lifted** —
so an inherited limit cannot quietly stop being true without this audit noticing.
Both assertions are re-resolved by the rule tests above; the table in §1 records
what each one still says today.

The projected-export limit is the interesting one, because it *improved*: the
Phase 3 imports/exports workstream taught the export to carry projects, cycles,
saved views and templates, and the acceptance assertion was rewritten to fail on
the five families still omitted rather than deleted. That is what a fail-if-improved
assertion is for — it forced the ledger to move when the truth did.

## 4. Regenerating this document

The table in §1 is generated. The narrative is not.

```bash
go test ./test/acceptance/replacement -update   # rewrites the generated region only
go test ./test/acceptance/replacement           # verifies it, and every citation in it
make acceptance-phase3-criteria                 # runs the union of the Go evidence
```

`-update` refuses to run when `CI` is set: a job that could rewrite the
expectations it verifies would prove nothing.
