# Phase 3 acceptance ledger — the frozen Linear/Beads replacement inventory

Workstream `nostrig-x7v` (Replacement acceptance), item 1 `nostrig-u7yf`.
Manifest: [`test/acceptance/replacement/inventory.json`](../../test/acceptance/replacement/inventory.json).
Rule tests: [`test/acceptance/replacement`](../../test/acceptance/replacement) — run by `make test`, and therefore by `make check` and by CI on every push.
Companion ledger: [`phase3-criteria-audit.md`](phase3-criteria-audit.md) — the same evidence read against the plan's eight acceptance criteria rather than by replacement category. `TestTheTwoLedgersAgree` requires every criterion to rest on evidence this inventory also cites, so the two cannot drift apart silently.
Plan: [`../designs/nostrig-linear-beads-replacement-plan.md`](../designs/nostrig-linear-beads-replacement-plan.md).

This is the outer table of contents for the whole replacement claim. Every
category the plan committed to replacing has exactly one row here, and every row
cites a test that exists and runs. It is the document `nostrig-x7v.5` closes
with, and the document that has to be wrong before "Manifest replaces Linear and
Beads" can be wrong without anybody noticing.

## What a row means

- **PASS** — the category is delivered and proven, with no declared shortfall.
- **PARTIAL** — delivered, with a limit stated in the row's own words. Every
  PARTIAL row carries either an assertion that fails on the day the limit is
  lifted (so the ledger cannot silently become stale in the *good* direction) or
  a bead that tracks it. Rows that carry only a bead are named in §4; they are
  weaker evidence and are marked as such rather than dressed up.
- **GAP** — not delivered. Every GAP row names the bead that tracks it. A GAP
  row may still cite tests: what those tests prove is the *honest refusal*, not
  the capability.

The states are not a score, and PARTIAL is not a synonym for incomplete. Several
PARTIAL rows describe limits the plan itself chose — a webhook is never payload
authority, private search is client-side, the API serves integrations and not
the web client — and one GAP row describes a deployment path nobody has needed
yet. The states are here so a reader can tell a chosen boundary from an unpaid
debt without reading ten rollout documents; §4 and §5 do that separation
explicitly.

## How the rules hold this honest

Four rule tests stand behind the table. None of them checks prose.

1. `TestEveryCitedTestIsRealAndIsRunBySomething` resolves every citation. A Go
   citation is resolved by parsing the package's test sources and finding a
   top-level `func TestX(t *testing.T)` — not by grepping, and not by trusting
   the string. It then follows the cited `make` target through its
   prerequisites, and through any `./scripts/*.sh` the recipe invokes, until it
   finds the package actually being run. A build-constrained (live-tier) test
   may only cite a target that passes a build tag, because `go test ./...` never
   compiles it.
2. `TestEveryDeliveredCategoryIsProvenOnAnOrdinaryPush` parses
   `.github/workflows/ci.yml`, discards jobs carrying an `if:` (the nightly live
   tiers), and requires every PASS and PARTIAL row to cite at least one piece of
   evidence CI runs on every change. The live tiers stay in the table; they
   cannot be the only thing holding a category up.
3. `TestEveryCategoryCitesTheSectionOfThePlanItAnswers` requires each row's
   `plan_section` to be literal text in the plan. Delete the promise and the
   ledger stops claiming to answer it.
4. `TestEveryAcceptanceSuiteIsClaimedByTheInventory` closes the other direction:
   a suite under `test/acceptance/` that no row cites is drift, and fails.

A row with no citation at all is refused outright. That is the item's own
acceptance rule: an uncited category is a real gap, and it gets filed.

## 1. The inventory

<!-- BEGIN GENERATED: inventory-table (regenerate: go test ./test/acceptance/replacement -update) -->

_Generated from [`test/acceptance/replacement/inventory.json`](../../test/acceptance/replacement/inventory.json). Do not edit this region by hand; run `go test ./test/acceptance/replacement -update`._

**36 categories: 16 PASS, 18 PARTIAL, 2 GAP.**

| Category | Origin | State | Delivered by | Live evidence | Declared limits / deferrals |
| --- | --- | --- | --- | --- | --- |
| **history-retention-compaction-and-cleanup**<br>Compaction and cleanup — semantic compaction, squash, gc, prune, relay-history retention | beads | **GAP** | — | `internal/bdcompat.TestStubsAreDeterministicAndLandWithTheContractItem · make test`<br>`cmd/bd.TestEveryCatalogedStubFailsIdenticallyFromAPoisonedWorkspace · make test` | deferred: `nostrig-jifg` |
| **hosted-index-backend-and-standalone-indexer-service**<br>Hosted/team deployment — PostgreSQL index store and a standalone indexer service | linear | **GAP** | — | `internal/indexstore/sqlite.TestStoreConformance · make test` | deferred: `nostrig-2e0h` |
| **analytics-insights-and-dashboards**<br>Analytics — measure/dimension series, velocity, burnup, project trends, dashboards as signed state | linear | **PARTIAL** | `nostrig-tew` `nostrig-1gf` `nostrig-xcf` `nostrig-j3a` `nostrig-05u` | `internal/analytics.TestAnalyticsSeriesDerivesThroughputByTeamWithRegression · make test`<br>`internal/analytics.TestDashboardRenderDerivesEveryWidgetAtOneFrontier · make test`<br>`internal/analytics.TestVelocityTrendIgnoresLiveTamperingAfterClose · make test`<br>`internal/analytics.TestAnalyticsSeriesCoverageGapIsBoundedIncompleteAndNamed · make test`<br>`web/src/domain/analytics/corpus.test.ts · make web-test`<br>`web/src/worker/dashboards.test.ts :: rebuilds an identical render from relays after a full local wipe · make web-test`<br>`test/acceptance/replacement/dailyjourney.TestATeamOperatesAWholeWeekWithoutLinear · make acceptance-replacement`<br>`internal/analytics.TestAnalyticsSeriesIsPermutationIndependent · make test`<br>`internal/analytics.TestVelocityAndBurnupArePermutationIndependent · make test`<br>`internal/analytics.TestVelocityAndBurnupDeclareCoverageGaps · make test`<br>`internal/analytics.TestProjectTrendIsPermutationIndependent · make test`<br>`internal/analytics.TestProjectTrendDeclaresCoverageGapsOutsideTheDigest · make test`<br>`internal/analytics.TestVerifyAnalyticsSeriesRefusesTampering · make test`<br>`test/acceptance/replacement/convergence.TestAnalyticsSeriesVectorsAreReproducibleFromTheCorpusOwnEvents · make acceptance-cross-language`<br>`test/acceptance/replacement/convergence.TestTheAnalyticsCorpusIsSelfContainedExceptForItsCoverageQualifier · make acceptance-cross-language`<br>`test/acceptance/replacement/convergence.TestTheAnalyticsCorpusCarriesTheFrontierItsVectorsWereTakenAt · make acceptance-cross-language` | No forecasting in v1; vocabularies are closed and every derivation cites its evidence frontier.<br>The browser derives series and dashboards; burnup and project-trend derivation are not ported to TypeScript (nostrig-3uc).<br>Browser customer-tier attribution for analytics is not implemented (nostrig-50k).<br>fails-if-improved: `internal/analytics.TestDashboardVocabulariesMatchTheFrozenAnalyticsVocabularies · make test`<br>deferred: `nostrig-3uc` `nostrig-50k` |
| **api-graphql-sdk-and-app-ecosystem**<br>API and SDK — GraphQL contract, NIP-98, prepared/delegated mutations, app registrations and scoped installations | linear | **PARTIAL** | `nostrig-4e9` `nostrig-29zn` `nostrig-l4mh` `nostrig-6d9m` `nostrig-itjl` `nostrig-cunn` | `test/acceptance/apiecosystem.TestInstalledAppIsAdmittedForExactlyItsProfileMethods · make acceptance-api-ecosystem`<br>`test/acceptance/apiecosystem.TestAppRevocationRendersTheInstallationInert · make acceptance-api-ecosystem`<br>`test/acceptance/apiecosystem.TestTheGoSDKReachesTheCoordinatorOverNIP98 · make acceptance-api-ecosystem`<br>`test/sdkcontract.TestSDKWasGeneratedAgainstThisBuildsContract · make test`<br>`internal/api/graphql.TestSchemaContractBytesAreFrozen · make api-contract`<br>`internal/api/graphql.TestIntegrationQueryPrepareSubmitThenObserveTheGenerationAdvance · make test`<br>`test/acceptance/replacement/dailyjourney.TestATeamOperatesAWholeWeekWithoutLinear · make acceptance-replacement`<br>`test/acceptance/apiecosystem.TestDeclaringAProfileIsNotConsentToIt · make acceptance-api-ecosystem`<br>`test/acceptance/apiecosystem.TestRotatingAnInstallationRetiresTheOldGrantAndAdmitsTheNew · make acceptance-api-ecosystem`<br>`test/acceptance/apiecosystem.TestRebuildPreservesTheInstallationAndTheAppProjection · make acceptance-api-ecosystem` | The API serves third-party integrations only; the web client is a Nostr peer and depends on nothing here.<br>Subscriptions are SSE only — WebSocket is deliberately not offered — and recovery always precedes current.<br>There is no OAuth token issuance endpoint: an installation is an ordinary signed grant carrying an app block.<br>Query fields are missing for the notification:read and project:read scope-profile methods (nostrig-rvzz), so those profiles can be installed but not fully exercised over GraphQL.<br>A TypeScript SDK for non-browser Node integrations is deferred (nostrig-firt).<br>fails-if-improved: `internal/api/graphql.TestReadCatalogPublishesOnlyAnsweredMethods · make api-contract`<br>deferred: `nostrig-rvzz` `nostrig-firt` `nostrig-qdnq` |
| **bd-cli-compatibility**<br>`bd` command compatibility — parsing, output, exit codes, config discovery, catalog coverage | beads | **PARTIAL** | `nostrig-4ye` `nostrig-bbt` `nostrig-9h7` `nostrig-kzp` `nostrig-7tm` | `cmd/bd.TestBDCompatibilityCatalogCoverage · make test`<br>`cmd/bd.TestTheContractTableMatchesTheCatalog · make test`<br>`test/compat/beads.TestBDCompatibilityProcessCorpus · make compat`<br>`test/compat/beads.TestBDCompatibilityLiveCorpus · make compat-live` | Ten command paths are cataloged stubs with exit 9 and a named native alternative: dolt, sync, squash, compact, gc, prune, human, ship, label group, label propagate.<br>Distributing a binary named `bd` remains gated on legal review (`make bd-name-review-gate`).<br>fails-if-improved: `cmd/bd.TestDispositionsRemainConsistent · make test`<br>fails-if-improved: `internal/bdcompat.TestDoltIsNotApplicableRatherThanUnimplementedDatabase · make test` |
| **customer-requests-and-sla**<br>Customer requests and SLA — directory, conversation links, tiered SLA policies, routing, reports | linear | **PARTIAL** | `nostrig-81q` `nostrig-9am` `nostrig-bd7` `nostrig-5v1` `nostrig-s8i` `nostrig-gag` `nostrig-2ms` | `internal/notification.TestCustomerSLABreachRuleIsStrictAndLateAnswerStillBreaches · make test`<br>`internal/notificationworker.TestCustomerSLABreachSchedulingEndToEnd · make test`<br>`internal/customerreport.TestCustomerReportDerivesRevisionPinnedAttainment · make test`<br>`internal/coordination.TestCustomerAuthorizationUsesSignedActionGrantAndRefusesUnauthorizedPrincipal · make test`<br>`web/src/domain/entities/customer-entities.test.ts · make web-test`<br>`web/e2e/product-shell.spec.ts :: the customer directory route is reachable · make web-e2e`<br>`test/acceptance/replacement/dailyjourney.TestATeamOperatesAWholeWeekWithoutLinear · make acceptance-replacement`<br>`test/acceptance/replacement/convergence.TestCustomerReportsAreDeliberatelyGoOnly · make acceptance-cross-language` | Conversation origins are an allowlisted reference fold: Manifest records where a conversation lives and never fetches, mirrors, or synchronises its thread.<br>Customer/SLA reports are derived by the CLI from canonical history; the web surface states that boundary rather than deriving reports in the browser.<br>fails-if-improved: `internal/protocol.TestConversationReferenceAcceptedAndNormalizedWithoutFetching · make test` |
| **dependency-graph-and-readiness**<br>Dependencies — full relation vocabulary, cycles, gates, external capabilities, ready --explain | both | **PARTIAL** | `nostrig-khp` | `internal/dependency.TestReadinessConvergesAcrossInputPermutationsAndRepeatedEvaluation · make test`<br>`internal/dependency.TestCheckHygieneFindsAllCyclesInStableOrder · make test`<br>`internal/dependency.TestChildGatesUseAllAndAnyFanOutSemantics · make test`<br>`cmd/bd.TestReadyExplainJSONFixture · make test` | External capability coordinates are supported as blocking or advisory targets; Beads' `bd ship` (cross-project capability shipment) has no backend and is a cataloged stub.<br>fails-if-improved: `cmd/bd.TestDispositionsRemainConsistent · make test` |
| **duplicate-detection**<br>Duplicate detection — deterministic exact/lexical scoring, reverse links, mark and merge | beads | **PARTIAL** | `nostrig-ux2` `nostrig-mbx` | `internal/search.TestCompareDuplicateDocumentsLexicalWeightingAndRounding · make test`<br>`internal/indexer.TestDuplicateReadServicesClassifyScorePaginateAndQualify · make test`<br>`internal/indexer.TestDuplicateScanLimitsFailWithoutPartialResults · make test` | Semantic/embedding duplicate detection is deferred by the plan; only exact and lexical `lexical-duplicate-v1` scoring is implemented.<br>deferred: `nostrig-cs2r` |
| **enterprise-identity-oidc-scim-guests-and-private-teams**<br>Enterprise identity — identity bindings, OIDC code+PKCE, SCIM provisioning, guests, private-team administration | linear | **PARTIAL** | `nostrig-trrt` `nostrig-01jd` `nostrig-jiwq` `nostrig-nsdz` `nostrig-5zf9` | `internal/identitydaemon.TestSCIMLazyGrantJourneyAndDeprovision · make test`<br>`internal/identitydaemon.TestHermeticCodePKCEBindingAndJournalRestart · make test`<br>`internal/identitydaemon.TestEnterpriseIdentityLifecycleAcceptance · make test`<br>`internal/teampolicy.TestGuestRequiresAnExplicitTaskOrProjectScope · make test`<br>`web/e2e/guest-visibility.spec.ts · make web-e2e`<br>`test/acceptance/identity.TestEnterpriseIdentityLifecycleJourney · make acceptance-identity`<br>`test/acceptance/identity.TestRestartMidProvisionResumesByteIdentically · make acceptance-identity`<br>`test/acceptance/identity.TestReplayedTokenForADifferentPubkeyIsRefused · make acceptance-identity`<br>`test/acceptance/identity.TestGuestMappedGroupProducesGuestScopedVisibility · make acceptance-identity` | OIDC only, via an allowlisted authorization-code + PKCE bridge; a native SAML assertion bridge is deferred (nostrig-tsq1).<br>SCIM provisioning is lazy: a signed grant is minted when the principal first binds a pubkey, not at directory-write time.<br>deferred: `nostrig-tsq1` |
| **formulas-molecules-and-wisps**<br>Formulas, molecules, wisps and gates — declarative runs, human/timer/adapter gates, TTL promotion | beads | **PARTIAL** | `nostrig-49t` `nostrig-e3l` `nostrig-z47` `nostrig-03q` | `test/acceptance.TestFormulaMoleculePourGateProgressAndWispExpiry · make test`<br>`internal/formula.TestInstantiateIsDeterministicAndBuildsRealTaskIdentities · make test`<br>`internal/dependency.TestAdapterGateResolversAreClosedProofBackedAndCalledOncePerGroup · make test` | Substitution is the closed non-recursive ${name} language; CEL and arbitrary expressions are deferred by the plan.<br>Forge, CI, and cross-project gate adapters remain fail-closed extension interfaces rather than shipped resolvers.<br>`bd mol bond` and `bd mol distill` are cataloged stubs: composition is not invented on the compatibility surface.<br>fails-if-improved: `internal/bdcompat.TestBondAndDistillAreStubsNotInventedComposition · make test`<br>fails-if-improved: `internal/dependency.TestMissingGateResolverNeverDefaultsToSuccess · make test` |
| **hierarchy-and-swarm**<br>Hierarchy — display aliases, rollups, close eligibility — and swarm validation | beads | **PARTIAL** | `nostrig-36r` | `internal/indexer.TestHierarchyServicesDirectRecursiveRollupAndEligibility · make test`<br>`internal/dependency.TestSwarmAnalyzerHierarchyBlocksReadinessAndWaves · make test`<br>`cmd/manifest.TestSwarmValidateCLIStableJSONAndText · make test` | `manifest swarm validate` is read-only and creates no run: swarm run execution, patrol scheduling, and automatic dispatch remain outstanding per the plan's own Phase 1 row.<br>deferred: `nostrig-xjlj` |
| **imports-and-exports**<br>Imports and exports — reversible signed batches, canonical interchange, CSV, Linear/Jira/GitHub/GitLab/Asana/Shortcut, projected export | linear | **PARTIAL** | `nostrig-8ix` `nostrig-c4m` `nostrig-17n` `nostrig-5109` `nostrig-c3od` `nostrig-h0sa` | `internal/importbatch.TestLinearFixtureJourneyUsesSignedReversalAndNamesInterference · make test`<br>`internal/importbatch.TestReversalTombstonesInReverseDependencyOrder · make test`<br>`internal/importinterchange.TestLinearJSONFixtureMapsNestedCatalogsNotesAliasesAndAttachments · make test`<br>`internal/importinterchange.TestJiraJSONFixtureMapsEpicSprintSubtaskADFNotesAndOmission · make test`<br>`internal/importinterchange.TestShortcutJSONJoinsWorkflowEpicIterationMembersAliasesAndNotes · make test`<br>`internal/importinterchange.TestShortcutJSONRefusesEveryUnresolvableReference · make test`<br>`internal/importinterchange.TestShortcutIdentifierNamespacesDoNotCollide · make test`<br>`internal/importbatch.TestShortcutFixtureJourneyUsesTheSameSignedReversal · make test`<br>`test/acceptance/team.TestTeamExportsItsStateWithNoHostedProvider · make acceptance-team`<br>`test/acceptance/replacement/dailyjourney.TestATeamOperatesAWholeWeekWithoutLinear · make acceptance-replacement`<br>`internal/importbatch.TestDeriveManifestPinsBatchPurelyFromHistory · make test`<br>`internal/importbatch.TestThirdPartyEditIsRefusedItemWiseWithCitedEvents · make test` | The projected export carries the cheap current entity families and declares five omitted ones — team_policies, notifications, intake, analytics_results, project_health — as bounded_incomplete rather than implying emptiness.<br>fails-if-improved: `test/acceptance/team.TestTeamExportsItsStateWithNoHostedProvider · make acceptance-team` |
| **integrations-adapters-webhooks-and-forge-writes**<br>Integrations — adapter SDK, Gitea/GitHub/GitLab/NIP-34 sources, loop-safe writers, webhooks, Slack | linear | **PARTIAL** | `nostrig-vfs` `nostrig-soe` `nostrig-v87` `nostrig-gnd` `nostrig-1c2` `nostrig-pkr` `nostrig-i0z` | `test/acceptance/developmentautomation.TestForgeWriteEchoDoesNotCreateUpdateLoop · make acceptance-development-automation`<br>`test/acceptance/developmentautomation.TestGitHubWebhookMergeLifecycleAndEchoSuppressionJourney · make acceptance-development-automation`<br>`test/acceptance/developmentautomation.TestVerifiedWebhookAcceleratesOrdinaryPollWithoutPayloadAuthority · make acceptance-development-automation`<br>`internal/forgewriter.TestProviderForgeWritersConformance · make test`<br>`internal/notificationworker.TestSlackNotificationFactDeliveryAcceptance · make test`<br>`internal/developmentautomation.TestGiteaSourceSuppressesManifestStatusEcho · make test`<br>`internal/developmentautomation.TestGitHubSourceSuppressesManifestStatusEcho · make test`<br>`internal/developmentautomation.TestGitLabSourceSuppressesReservedManifestStatusEcho · make test` | An inbound webhook is a polling accelerator and never payload authority: a forged delivery can neither wake a poller into believing it nor leak.<br>Reference adapters are Gitea, GitHub, GitLab, NIP-34, and Slack. The plan's other named adapter targets — Sentry, Zendesk/Intercom/Front-style intake, and two-way Jira synchronisation — are not built; the versioned adapter SDK is the extension point.<br>Outbound webhook subscriptions have retry, backoff and dead-lettering but no replay command.<br>fails-if-improved: `test/acceptance/developmentautomation.TestVerifiedWebhookAcceleratesOrdinaryPollWithoutPayloadAuthority · make acceptance-development-automation`<br>deferred: `nostrig-m58j` |
| **memory**<br>Persistent memory — remember/recall/forget/prime, scopes, Beads interchange | beads | **PARTIAL** | `nostrig-ica` | `internal/memory.TestPackPrimeDeterministicAndAtomicBudgets · make test`<br>`internal/memory.TestReducerConvergesAcrossArrivalPermutations · make test`<br>`cmd/bd.TestPrimeGuidanceFixture · make test` | Only plaintext `public` and `internal` sensitivity is supported; encrypted/private memory was deferred to Phase 2 and has not landed in Phase 3.<br>fails-if-improved: `internal/memory.TestPackPrimeFailsClosed · make test`<br>deferred: `nostrig-4tlr` |
| **notifications-and-inbox**<br>Notifications and inbox — derived deliveries, preferences, read/snooze/dismiss, delivery adapters | linear | **PARTIAL** | `nostrig-8pq` `nostrig-c33` `nostrig-i0z` `nostrig-nu8` | `test/acceptance/team.TestNotificationRetriesNeverDuplicateAnInboxEntry · make acceptance-team`<br>`internal/notificationworker.TestNotificationEndToEnd · make test`<br>`internal/notification.TestNotificationGoldenVectors · make test`<br>`web/src/domain/notification/corpus.test.ts · make web-test`<br>`test/acceptance/replacement/dailyjourney.TestATeamOperatesAWholeWeekWithoutLinear · make acceptance-replacement` | Mentions are structurally deferred: no rule derives a notification from an @mention.<br>Slack channel subscription is a declared omission; Slack delivery is per-recipient preference routing only.<br>Shipped adapters are stdout, HTTPS webhook, and Slack. Push and email gateways — optional in the plan — are not built.<br>fails-if-improved: `internal/notification.TestMentionsAreDeferredStructurally · make test`<br>fails-if-improved: `internal/notification.TestSlackChannelSubscriptionIsAnOmission · make test` |
| **operational-hardening**<br>Operations — canonical-history backup and restore, relay failover, signed abuse budgets, telemetry, indexer resilience | linear | **PARTIAL** | `nostrig-qwd8` `nostrig-yvad` `nostrig-9s6k` `nostrig-s34o` `nostrig-cok7` | `test/acceptance/opshardening.TestJourney1ReconstructionAfterTotalHostedServiceLoss · make acceptance-ops-hardening`<br>`test/acceptance/opshardening.TestJourney2RelayFailoverKeepsEveryWrite · make acceptance-ops-hardening`<br>`test/acceptance/opshardening.TestJourney3SignedAbuseBudgetRefusesAHighCostOperation · make acceptance-ops-hardening`<br>`test/acceptance/opshardening.TestJourney5OneTenantsCatastropheDoesNotTouchAnother · make acceptance-ops-hardening`<br>`internal/backup.TestReconstructionFromArchiveProducesByteIdenticalProjections · make test`<br>`internal/indexer.TestProcessKilledMidFoldRecoversWithoutDrift · make test`<br>`test/acceptance/opshardening.TestJourney1TamperedArchiveIsRefused · make acceptance-ops-hardening` | Multi-region coordinator replication is deferred (nostrig-ntu1) because who wins when two regions diverge is a signed coordination-authority question, not an infrastructure one.<br>Streaming indexer rebuild is deferred (nostrig-gcxv): a rebuild is bounded by pre-flight ceilings that refuse rather than leave a half-index.<br>fails-if-improved: `internal/indexer.TestRebuildExceedingItsCeilingRefusesAndLeavesNoHalfIndex · make test`<br>deferred: `nostrig-ntu1` `nostrig-gcxv` |
| **private-team-data-and-encryption**<br>Private team data — epoch keys, gift-wrapped delivery, private tags, content encryption | linear | **PARTIAL** | `nostrig-2xg` `nostrig-jfn` | `test/acceptance/team.TestRemovedMemberIsExcludedFromTheNextEpoch · make acceptance-team`<br>`test/acceptance/team.TestPrivateTitlesAndLabelsAreAbsentFromPublicTagsButNotEncrypted · make acceptance-team`<br>`internal/teampolicy.TestMembershipChangeRequiresRotation · make test`<br>`internal/notificationworker.TestDeliveryPrivacyBoundaries · make test` | Task, memory, attachment, and search CONTENT is not encrypted. 'Removed members cannot decrypt future private events' means the epoch key itself, plus notification delivery and epoch-key distribution, which really are sealed.<br>Private task titles and labels are absent from public relay tags on the native V3 path — literally true and not confidentiality, because content is plaintext. On the bd compatibility path labels are public `t` tags by design.<br>Private search is client-side after decryption; no server-side encrypted search is offered, and none is claimed to have plaintext semantics.<br>fails-if-improved: `test/acceptance/team.TestPrivateTitlesAndLabelsAreAbsentFromPublicTagsButNotEncrypted · make acceptance-team`<br>deferred: `nostrig-4tlr` |
| **realtime-collaboration-and-presence**<br>Realtime — ephemeral presence, digest-continuous recovery, relay health, optimistic intent overlays | linear | **PARTIAL** | `nostrig-q9r` `nostrig-2st` `nostrig-9hr` `nostrig-95q` | `internal/protocol.TestWebPresenceGoldenVectors · make test`<br>`web/src/domain/relay/presence-registry.test.ts · make web-test`<br>`web/src/app/presence-client.test.ts · make web-test`<br>`web/src/domain/ingest/relay-recovery.test.ts · make web-test`<br>`web/e2e/realtime-collaboration.spec.ts · make web-e2e` | Optimistic intent overlays are PARTIAL by design: a pending intent is displayed as pending and never as confirmed state, and an ephemeral presence hint is never treated as confirmation.<br>fails-if-improved: `web/src/app/pending-intents.test.ts · make web-test` |
| **web-client-product-and-accessibility**<br>Web client — relay-only shell, task workspace and conflicts, boards, roadmap, triage, administration, accessibility, PWA | linear | **PARTIAL** | `nostrig-820` `nostrig-10i` `nostrig-v6q` `nostrig-f39` `nostrig-23w` `nostrig-dfn` `nostrig-l03` `nostrig-btr` `nostrig-7ul` `nostrig-3u1` `nostrig-nu8` `nostrig-k6d` `nostrig-cjz` | `web/src/domain/no-server-dependency.test.ts · make web-test`<br>`web/src/domain/materializer/corpus.test.ts · make web-test`<br>`web/e2e/relay-only.spec.ts :: boots and renders with no backend, API, or daemon reachable · make web-e2e`<br>`web/e2e/complete-product.spec.ts · make web-e2e`<br>`web/e2e/accessibility.spec.ts :: keyboard-only shell journey and explicit reduced motion · make web-e2e`<br>`web/e2e/product-shell.spec.ts :: keyboard navigation skips, restores focus, and announces without reload · make web-e2e`<br>`test/acceptance/replacement/convergence.TestTheCertifiedCorporaAreReadInPlaceRatherThanCopied · make acceptance-cross-language` | Reading is checkpoint-first: a signed kind-30911 checkpoint is decoded rather than folded, so every task honestly reports bounded_incomplete.<br>The TypeScript materializer does not implement the reopen/delete lifecycle subset (nostrig-93l).<br>fails-if-improved: `web/src/domain/no-server-dependency.test.ts · make web-test`<br>deferred: `nostrig-93l` |
| **workflows-states-and-label-groups**<br>Configurable workflows — states and categories, priorities, label groups, transition policy | linear | **PARTIAL** | `nostrig-a93` | `internal/workflow.TestEnforcementTransitionGraph · make test`<br>`internal/workflow.TestEnforcementLabelGroups · make test`<br>`test/acceptance/team.TestTeamConfiguresItselfEntirelyThroughSignedState · make acceptance-team`<br>`test/acceptance/replacement/dailyjourney.TestATeamOperatesAWholeWeekWithoutLinear · make acceptance-replacement` | Label groups ship inside workflow configuration and are enforced there; label propagation (a Beads feature) is implemented nowhere and is a cataloged bd stub, because propagation would create unsigned derived state.<br>fails-if-improved: `cmd/bd.TestDispositionsRemainConsistent · make test` |
| **beads-interchange**<br>Beads interchange — JSONL export/import of issues, dependencies, labels, comments, memories, batches | beads | **PASS** | `nostrig-4po` `nostrig-9ki` | `cmd/bd.TestExportStreamsJSONLWithReportOnStderr · make test`<br>`test/compat/beads.TestBDCompatibilityProcessCorpus · make compat`<br>`test/acceptance.TestCommentsMigrationExportAndRebuildAcceptance · make test`<br>`test/compat/beads.TestBDCompatibilityLiveCorpus · make compat-live` | — |
| **comments-and-notes**<br>Comments and append-only notes — threading, edit history, deletion provenance, JSONL projection | both | **PASS** | `nostrig-ehx` `nostrig-kjq` | `test/acceptance.TestCommentsMigrationExportAndRebuildAcceptance · make test`<br>`internal/materializer.TestCommentCreateThreadNoteAndOuterIdentity · make test`<br>`internal/materializer.TestConcurrentCommentEditsAndDeleteConverge · make test`<br>`test/acceptance/replacement/dailyjourney.TestATeamOperatesAWholeWeekWithoutLinear · make acceptance-replacement` | — |
| **cycles**<br>Cycles — timeboxes, capacity and scope, cooldown, rollover, velocity source facts | linear | **PASS** | `nostrig-zx0` `nostrig-mui` `nostrig-1gf` | `internal/cycle.TestCloseSnapshotMeasuresVelocityFromEvidence · make test`<br>`internal/cycle.TestRolloverIsReconstructibleFromSignedEventsAlone · make test`<br>`internal/cycle.TestStartScopeKeepsWorkThatWasDescopedMidCycle · make test`<br>`test/acceptance/team.TestRolloverAndRollupsAreDeterministicAndReproducible · make acceptance-team`<br>`test/acceptance/replacement/dailyjourney.TestATeamOperatesAWholeWeekWithoutLinear · make acceptance-replacement` | — |
| **development-workflow-automation**<br>Development automation — branch names, PR magic words, CI-driven transitions, parent suggestions | linear | **PASS** | `nostrig-3if` `nostrig-bv2` `nostrig-1g4` `nostrig-xt1` `nostrig-hbg` `nostrig-gal` | `test/acceptance/developmentautomation.TestRelayOnlyDevelopmentAutomationJourneyEndsInOneParentSuggestion · make acceptance-development-automation`<br>`test/acceptance/developmentautomation.TestMergedMagicWordRemainsNonAuthoritativeUntilExactOperationArrives · make acceptance-development-automation`<br>`test/acceptance/developmentautomation.TestCompleteCIRemainsNonAuthoritativeUntilExactOperationArrives · make acceptance-development-automation`<br>`web/src/domain/automation/naming-corpus.test.ts · make web-test`<br>`test/acceptance/replacement/dailyjourney.TestATeamOperatesAWholeWeekWithoutLinear · make acceptance-replacement`<br>`internal/developmentautomation.TestObservationOriginCollisionRollsBackCursor · make test`<br>`internal/developmentautomation.TestObservationPlanningReconsidersChangedRuleRevision · make test` | — |
| **history-query-search-and-diff**<br>History, timeline, field diff, actor audit, full-text search and count | both | **PASS** | `nostrig-cge` | `internal/history.TestTimelineDeterministicConflictAuditAttributionAndPagination · make test`<br>`internal/history.TestDiffActiveWithRelayIsolatedAuthoritativeAndIncompleteModes · make test`<br>`internal/search.TestNormalizeScoreAndSnippetDeterministic · make test` | — |
| **hygiene**<br>Hygiene reports — stale, orphans, lint, doctor, stats, preflight | beads | **PASS** | `nostrig-4r5` | `internal/hygiene.TestDoctorPassesAHealthyRepositoryAndOrdersDiagnostics · make test`<br>`internal/hygiene.TestStaleAppliesFrozenCutoffStatusAndActivityRules · make test`<br>`cmd/bd.TestHygieneReportsProduceContractedExits · make test` | — |
| **indexer-storage-and-completeness**<br>Indexer and storage — signature-verified ingestion, relay cursors, completeness evidence, deterministic rebuild | both | **PASS** | `nostrig-jot` `nostrig-ao2` `nostrig-91k` `nostrig-s34o` | `internal/indexer.TestConcurrentSameTaskMatchesSequentialReplay · make test`<br>`internal/indexer.TestFailureBeforeActivationLeavesThePreviousGenerationServing · make test`<br>`internal/indexer.TestWithheldScanRecordsTheSameGapAnOutageWould · make test`<br>`test/acceptance/team.TestClientsRecoverSubscriptionGapsBeforeClaimingFreshness · make acceptance-team`<br>`test/acceptance/replacement/dailyjourney.TestATeamOperatesAWholeWeekWithoutLinear · make acceptance-replacement` | — |
| **issue-lifecycle-operations**<br>Lifecycle — defer/undefer, reopen, supersede, duplicate, pin/hook, archive, delete/restore, purge marker, TTL | both | **PASS** | `nostrig-39q` `nostrig-cbm` `nostrig-j1c` | `internal/materializer.TestDeferUndeferReopenAndArchiveSemantics · make test`<br>`internal/materializer.TestDeleteRestoreAndPurgeMarkerAreAuditPreserving · make test`<br>`internal/taskfabric.TestBDLifecyclePairsBothResolve · make test`<br>`test/acceptance/replacement/dailyjourney.TestATeamOperatesAWholeWeekWithoutLinear · make acceptance-replacement` | — |
| **issues-and-fields**<br>Issues — model, typed fields, states, priorities, claim and close | both | **PASS** | `nostrig-39q` `nostrig-2mv` `nostrig-4zz` | `cmd/bd.TestBDCompatibilityCorpus · make test`<br>`test/compat/beads.TestBDCompatibilityProcessCorpus · make compat`<br>`internal/materializer.TestNewTaskValidatesImmutableConfiguration · make test`<br>`internal/taskfabric.TestDueDateIsAcceptedInTheFormBDSends · make test`<br>`test/acceptance/replacement/dailyjourney.TestATeamOperatesAWholeWeekWithoutLinear · make acceptance-replacement` | — |
| **multi-agent-coordination-and-claims**<br>Multi-agent coordination — atomic claim grants, queue+claim bundles, collision-free IDs, actor attribution | both | **PASS** | `nostrig-3pq` `nostrig-ncz` `nostrig-uh7` `nostrig-afb` | `test/acceptance.TestThreeAgentAcceptanceContract · make acceptance-contract`<br>`internal/coordination.TestClaimGrantLeaseBoundaries · make test`<br>`internal/coordination.TestEventualWinnerIsDeterministicAndUnsafe · make test`<br>`test/acceptance.TestFinalThreeAgentLiveAcceptance · make acceptance-three-agent` | — |
| **offline-operation-and-convergence**<br>Offline operation — queued signed mutations, refusal of coordinated work, conflict display, convergence | both | **PASS** | `nostrig-dj3` `nostrig-820` `nostrig-4zz` | `internal/mutationqueue.TestOnlineOnlyOperationsAreRefusedBeforeStorage · make test`<br>`internal/mutationqueue.TestFlushLifecycleEndsInMaterialized · make test`<br>`internal/materializer.TestExhaustiveSmallDAGPermutationConvergence · make test`<br>`internal/materializer.TestPartitionMergeConvergence · make test`<br>`web/e2e/offline-shell.spec.ts · make web-e2e`<br>`web/e2e/task-workspace.spec.ts · make web-e2e`<br>`internal/mutationqueue.TestAuthoritativeRefusalsFreezeTheEntry · make test`<br>`internal/mutationqueue.TestIncompleteEvidenceLeavesTheEntryPublished · make test`<br>`cmd/manifest.TestTaskUpdateQueuesOfflineAndIsInspectable · make test`<br>`cmd/manifest.TestQueueFlagRefusesOnlineOnlyOperations · make test`<br>`internal/taskfabric.TestMutationContractExport · make test`<br>`internal/materializer.TestSetElementConflictUsesCausalLWWAndRetainsDifferentLoser · make test`<br>`web/src/domain/mutation/registry.test.ts :: declares only operations the coordinator actually exposes · make web-test`<br>`web/src/domain/mutation/service.test.ts :: refuses a conflict resolution when its observed checkpoint has moved, before signing · make web-test` | — |
| **organization-teams-roles-and-permissions**<br>Organization, teams, roles, grants, delegated keys and the local-overlay ceiling | linear | **PASS** | `nostrig-2xg` `nostrig-xuf` `nostrig-cog` | `internal/teampolicy.TestDelegationChainNarrowsAndNeverBroadens · make test`<br>`internal/teampolicy.TestRevocationIsTerminalAndRegrantNeedsANewGrantID · make test`<br>`test/acceptance/team.TestLocalOverlayCannotExpandOnNostrAuthorization · make acceptance-team`<br>`test/acceptance/team.TestLiveTeamConfigurationSurvivesRealRelays · make acceptance-team-live`<br>`test/acceptance/replacement/dailyjourney.TestATeamOperatesAWholeWeekWithoutLinear · make acceptance-replacement` | — |
| **projects-initiatives-milestones-and-roadmap**<br>Projects, initiatives, milestones, health updates, rollups and roadmap order | linear | **PASS** | `nostrig-ecy` `nostrig-0ww` `nostrig-23w` | `test/acceptance.TestProjectsAcceptanceContract · make test`<br>`internal/project.TestListRoadmapOrdersByScopeRankThenCoordinate · make test`<br>`internal/project.TestRollupDeduplicatesSharedTasksAcrossNesting · make test`<br>`test/acceptance/team.TestRolloverAndRollupsAreDeterministicAndReproducible · make acceptance-team`<br>`web/src/domain/entities/roadmap-corpus.test.ts · make web-test`<br>`test/acceptance/replacement/dailyjourney.TestATeamOperatesAWholeWeekWithoutLinear · make acceptance-replacement` | — |
| **saved-views-search-and-boards**<br>Saved views, filter AST, subscriptions, boards and display configuration | linear | **PASS** | `nostrig-r2y` `nostrig-3u1` `nostrig-f39` | `internal/savedview.TestSavedViewGoldenVectors · make test`<br>`internal/savedview.TestBooleanCompositionIsThreeValued · make test`<br>`internal/viewquery.TestCompiledQueryAgreesWithTheReferenceEvaluator · make test`<br>`web/src/domain/savedview/corpus.test.ts · make web-test`<br>`web/src/domain/mutation/board-move-planner.test.ts · make web-test`<br>`test/acceptance/replacement/dailyjourney.TestATeamOperatesAWholeWeekWithoutLinear · make acceptance-replacement` | — |
| **templates-and-recurrence**<br>Templates and recurring issues — issue/project/intake-form variants, revision-pinned provenance, recurrence | linear | **PASS** | `nostrig-bhx` `nostrig-k6d` | `internal/tasktemplate.TestTaskTemplateGoldenVectors · make test`<br>`internal/tasktemplate.TestEvaluateRecurrenceCatchUpIsOrderedAndIdentified · make test`<br>`internal/tasktemplate.TestEvaluateRecurrenceCrossesADaylightSavingBoundary · make test`<br>`web/src/domain/tasktemplate/corpus.test.ts · make web-test` | — |
| **triage-and-intake**<br>Triage and intake — outside submission, quarantine, accept/decline/merge/snooze/route, forms | linear | **PASS** | `nostrig-n75` `nostrig-wjd` `nostrig-re1` `nostrig-pxu` `nostrig-dfn` | `test/acceptance/team.TestEveryTriageDecisionFoldsToItsOwnObservableOutcome · make acceptance-team`<br>`internal/intake.TestTriageFoldIsPermutationIndependent · make test`<br>`internal/taskfabric.TestIntakeStoryAcceptanceCreatesALinkedTask · make test`<br>`web/src/domain/entities/intake-fold.test.ts · make web-test`<br>`web/e2e/triage.spec.ts · make web-e2e`<br>`test/acceptance/replacement/dailyjourney.TestATeamOperatesAWholeWeekWithoutLinear · make acceptance-replacement` | — |

<!-- END GENERATED: inventory-table -->

## 2. Beads replacement — what "functional workflow replacement" bought

The plan's replacement definition is workflow-level, not protocol-level: scripts
using the inventoried `bd` 1.0.3 issue, graph, history, memory, formula,
lifecycle, hygiene, and interchange workflows move to the Manifest-backed `bd`
binary with documented equivalent results.

Every one of those families is PASS, or PARTIAL with a limit the plan named in
advance, except compaction — which is not in the plan's own list of replaced
workflows and is a GAP anyway, because Beads really does offer it. The
interesting rows are the ones where Manifest declined rather than deferred:

- **`bd dolt` and `bd sync` are N/A, not unimplemented.** The plan puts a Dolt
  clone under what not to build, and the catalog says so in the diagnostic text
  a user actually sees: "dolt is N/A: Manifest state is signed Nostr events on
  relays, not a Dolt database." An assertion holds that wording.
- **Compaction and cleanup is the one true GAP** in the Beads half.
  `bd compact|squash|gc|prune` refuse with exit 9 and name a native alternative,
  because a compatibility shell that deleted durable signed evidence would be
  worse than one that refused. Relay-history GC and index compaction remain
  indexer/storage concerns with no owner. Filed.
- **`bd human` and `bd ship` are outside the plan's Required bd surface.** They
  are cataloged stubs pointing at molecule gates and at formula publish/pour
  respectively. This is recorded rather than scored, because scoring a command
  the plan never committed to would inflate the denominator.
- **Label propagation exists nowhere**, deliberately: propagating a label would
  create derived state nobody signed. Label *groups* do exist, inside workflow
  configuration, and are enforced there.

## 3. Linear replacement — the product surfaces

The Linear half is the larger claim, and it is where the Phase 3 workstreams
landed. Reading the table by area:

- **Planning** — issues, workflows and states, projects/initiatives/milestones,
  roadmap, cycles, templates and recurrence, saved views and boards. All PASS
  except workflows, which is PARTIAL only for label propagation.
- **Intake and response** — triage/intake, notifications/inbox, customer
  requests and SLA. Triage is PASS. Notifications is PARTIAL for two deferrals
  that are each held by an executable assertion: mentions derive no
  notification, and Slack channel subscription is an omission. Customer/SLA is
  PARTIAL because a conversation reference is recorded and never fetched, and
  because reports are derived by the CLI rather than in the browser — both
  deliberate, both asserted.
- **Development flow** — branch names, magic words, CI transitions, forge
  observation and writes, webhooks, Slack. Automation is PASS; the integrations
  platform is PARTIAL because the plan named adapter targets (Sentry,
  Zendesk/Intercom/Front-style intake, two-way Jira sync) that were not built,
  and because outbound webhooks have no replay command. The plan also puts
  "every integration as core code" under what not to build, so the versioned
  adapter SDK may be the right permanent boundary — the bead exists to decide
  that in the open rather than let three named adapters quietly disappear.
- **Insight** — analytics series, velocity, burnup, project trends, dashboards
  as signed state. PARTIAL: no forecasting in v1, and two browser derivations
  remain unported.
- **Interchange** — reversible signed imports and the projected export. PARTIAL,
  and this is the Phase 2 inheritance that *improved*: the projected export now
  carries projects, cycles, saved views and templates, and the acceptance
  assertion was rewritten to fail on the five families still omitted
  (`team_policies`, `notifications`, `intake`, `analytics_results`,
  `project_health`). Canonical state, unlike projected state, has no provider to
  lose.
- **Identity and access** — organizations, teams, roles, grants, guests, private
  teams, OIDC, SCIM. Organization policy is PASS, including the property the
  criterion exists for: a permissive local file cannot outrun an on-Nostr
  revocation. Enterprise identity is PARTIAL for native SAML.
- **Platform** — API/GraphQL/SDK and app installations, realtime and presence,
  offline operation, the web client, and operations. All PARTIAL except offline
  operation, each for a limit stated in its row.
- **Deployment** — the hosted index backend. GAP, see §5.

## 4. PARTIAL rows with no fail-if-improved assertion

Three PARTIAL rows are held by a bead and nothing else. They are listed here
rather than buried, because a limit nothing asserts is a limit that can silently
stop being true:

- `duplicate-detection` — nothing asserts that semantic/embedding detection is
  absent (`nostrig-cs2r`).
- `hierarchy-and-swarm` — nothing asserts that swarm dispatch and patrol
  scheduling are absent (`nostrig-xjlj`).
- `enterprise-identity-oidc-scim-guests-and-private-teams` — nothing asserts
  the absence of a SAML path (`nostrig-tsq1`, `nostrig-gnpu`).

Two more rows are only partly covered: `analytics-insights-and-dashboards`
asserts its frozen vocabularies but not the two unported browser derivations
(`nostrig-3uc`, `nostrig-50k`), and `api-graphql-sdk-and-app-ecosystem` asserts
that the read catalog publishes only methods the schema answers — which is what
makes `nostrig-rvzz` visible — but nothing asserts the absence of a TypeScript
SDK.

`nostrig-x7v.3` (cross-workstream criteria audit) is the right place to decide
whether any of these should gain an assertion.

## 5. Gaps filed by this item

| Gap | Bead | Why it is a gap and not a boundary |
| --- | --- | --- |
| Relay-history GC and semantic compaction | `nostrig-jifg` | The plan defers it to indexer/storage rather than declining it; no owner exists today. |
| Hosted PostgreSQL index store and standalone indexer service | `nostrig-2e0h` | The plan commits `internal/indexstore/postgres`, `migrations/postgres/`, and `cmd/manifest-indexer`. None exist; only SQLite does. |
| Content encryption for task, memory, attachment and search bodies | `nostrig-4tlr` | The Phase 2 inheritance. The epoch key is plumbing; no consumer adopted it, so "removed members cannot decrypt future private events" still means the key itself. |
| Semantic duplicate detection | `nostrig-cs2r` | Named as deferred by the plan's own Phase 1 row, never tracked. |
| Swarm run execution, patrol scheduling, automatic dispatch | `nostrig-xjlj` | Named as outstanding by the plan's own Phase 1 row, never tracked. |
| Support-desk and Jira-sync integration adapters | `nostrig-m58j` | Named as adapter targets in plan §11 and unbuilt; needs an explicit decision, not silence. |

## 6. Regenerating this document

The table in §1 is generated. The narrative is not.

```bash
go test ./test/acceptance/replacement -update   # rewrites the generated region only
go test ./test/acceptance/replacement           # verifies it, and every citation in it
```

`-update` refuses to run when `CI` is set: a job that could rewrite the
expectations it verifies would prove nothing.
