BINARY_NAME := manifest
LEGACY_BINARY_NAME := nostrig
# The Beads compatibility shell. Distributing a binary under this name is
# gated on an unresolved external naming/trademark review; see
# docs/legal/bd-binary-name-review.md. Local and CI builds are unaffected.
COMPAT_BINARY_NAME := bd
# The third-party integration API. It is a separate binary because it is a
# separate trust surface: it holds no signing key, reads a read-only projection,
# and serves nobody the coordinator serves. The web client never talks to it.
API_BINARY_NAME := manifest-api
# The standalone indexer service. It is a separate binary because a hosted
# deployment separates the process that folds relay events into a projection
# from the processes that read it; the CLI embeds an indexer because a single
# operator's workspace is both.
INDEXER_BINARY_NAME := manifest-indexer
CMD_DIR := ./cmd/manifest
COMPAT_CMD_DIR := ./cmd/bd
API_CMD_DIR := ./cmd/manifest-api
INDEXER_CMD_DIR := ./cmd/manifest-indexer
NAME_REVIEW_DOC := docs/legal/bd-binary-name-review.md
BIN_DIR := ./bin
BUILD_DIR ?= ./build

PROTO_DIR := ./proto
GEN_DIR := ./gen

PROTOC ?= protoc
GO ?= go

# The relay-only web client. It is a separate toolchain because it is a
# separate runtime, not because it is a separate product: its semantic core is
# certified against the Go-generated corpora in internal/*/testdata, so a
# divergence between the two implementations fails a build rather than shipping
# a browser that quietly disagrees about what a task is.
WEB_DIR ?= web
NODE ?= node
PNPM ?= pnpm
PNPM_RUN := $(PNPM) --dir $(WEB_DIR)
# The TypeScript SDK is its own pnpm project, deliberately NOT part of the web
# workspace: it must be publishable as a standalone npm package, and it must
# never become a dependency the browser peer could acquire by sharing a
# workspace with it. The browser is a certified Nostr peer and may not depend on
# this API at all.
SDK_TS_DIR ?= sdk/ts/manifest
PNPM_SDK_TS := $(PNPM) --dir $(SDK_TS_DIR)
WEB_E2E_RELAY_IMAGE ?= scsibug/nostr-rs-relay:0.9.0
WEB_E2E_RELAY_NAME ?= manifest-web-e2e-relay
WEB_E2E_RELAY_PORT ?= 18080
GO_TOOLCHAIN ?= go1.25.12
GO_CMD := GOTOOLCHAIN=$(GO_TOOLCHAIN) $(GO)
FUZZ_SMOKE_COUNT ?= 100x

IMAGE_NAME ?= manifest:local
OCI_PLATFORM ?= linux/amd64
OCI_ARCHIVE ?= $(BUILD_DIR)/manifest.oci.tar
IMAGE_METADATA ?= $(BUILD_DIR)/image-metadata.json
IMAGE_DIGEST ?= $(BUILD_DIR)/image-digest.txt
SBOM_GENERATOR ?= docker/buildkit-syft-scanner:stable-1@sha256:79e7b013cbec16bbb436f312819a49a4a57752b2270c1a9332ae1a10fcc82a68

.PHONY: proto build install test vet tidy-check race nostr-fork-verify race-load api-contract api-schema sdk-contract sdk-ts-contract sdk-contract-corpus sdk-ts-install sdk-ts-typecheck sdk-ts-test sdk-ts-check fuzz-smoke acceptance-contract acceptance-team acceptance-development-automation acceptance-api-ecosystem acceptance-ops-hardening acceptance-identity acceptance-replacement acceptance-phase3-criteria acceptance-cross-language acceptance-smoke acceptance-live acceptance-signet-disposable acceptance-three-agent deployment-check test-full check test-binaries compat compat-live compat-live-update compat-coverage compat-update bd-name-review-gate image release-image sbom clean web-install web-typecheck web-test web-build web-e2e web-e2e-live web-check

proto:
	$(GO_CMD) generate ./...

build:
	@mkdir -p $(BIN_DIR)
	$(GO_CMD) build -mod=readonly -trimpath -o $(BIN_DIR)/$(BINARY_NAME) $(CMD_DIR)
	$(GO_CMD) build -mod=readonly -trimpath -o $(BIN_DIR)/$(COMPAT_BINARY_NAME) $(COMPAT_CMD_DIR)
	$(GO_CMD) build -mod=readonly -trimpath -o $(BIN_DIR)/$(API_BINARY_NAME) $(API_CMD_DIR)
	$(GO_CMD) build -mod=readonly -trimpath -o $(BIN_DIR)/$(INDEXER_BINARY_NAME) $(INDEXER_CMD_DIR)
	@ln -sfn $(BINARY_NAME) $(BIN_DIR)/$(LEGACY_BINARY_NAME)

install:
	$(GO_CMD) install -mod=readonly $(CMD_DIR)
	$(GO_CMD) install -mod=readonly $(COMPAT_CMD_DIR)
	$(GO_CMD) install -mod=readonly $(API_CMD_DIR)
	$(GO_CMD) install -mod=readonly $(INDEXER_CMD_DIR)
	@bin_dir="$$(GOTOOLCHAIN=$(GO_TOOLCHAIN) $(GO) env GOBIN)"; \
	if [ -z "$$bin_dir" ]; then bin_dir="$$(GOTOOLCHAIN=$(GO_TOOLCHAIN) $(GO) env GOPATH)/bin"; fi; \
	ln -sfn $(BINARY_NAME) "$$bin_dir/$(LEGACY_BINARY_NAME)"

test:
	$(GO_CMD) test -mod=readonly ./...

vet:
	$(GO_CMD) vet -mod=readonly ./...
# Build-tagged files are invisible to `go build ./...` and to plain
# `go test ./...`, so the live and compat tiers rotted unnoticed: their
# fixtures kept calling Publisher.Publish with its old single-error signature
# and nothing reported it until someone tried to run them. Type-check them on
# every `vet` so a signature change cannot silently kill a tier again.
	$(GO_CMD) vet -mod=readonly -tags 'manifest_acceptance nostrig_acceptance manifest_compat_live' ./...

# Fail if `go mod tidy` would move go.mod or go.sum.
#
# Tidiness is a gate rather than a habit because it demonstrably does not hold
# on its own. Two separate drifts accumulated unnoticed: the SAML dependencies
# (beevik/etree, russellhaering/goxmldsig) sat misfiled as indirect while being
# imported directly by internal/identitydaemon/saml, and the vendored fork's
# `replace` left two dead fiatjaf.com/nostr hashes in go.sum. Neither broke a
# build, so nothing ever objected.
#
# This tidies the real tree and restores the originals from a trap, rather than
# tidying a throwaway copy. A copy cannot work. `go mod tidy` decides what is
# required by reading the main module's packages, so a temp directory holding
# only go.mod/go.sum -- even with third_party symlinked in so the `replace`
# resolves -- matches no packages and strips every requirement, and the gate
# reports total drift every time. Symlinking the source directories in does not
# rescue it either: the module walker does not descend symlinked package
# directories, so `go list ./...` there matches zero packages and tidy would
# silently under-report imports. Only tidying in place asks about this tree.
#
# GOFLAGS is pinned to -mod=mod so an ambient -mod=readonly cannot turn the
# gate into an error, and the trap restores on interrupt or tidy failure as
# well as on success. Do not run this under `make -j`: it mutates go.mod for
# the duration, and a concurrent -mod=readonly compile would see it.
tidy-check:
	@backup="$$(mktemp -d)"; \
	cp go.mod go.sum "$$backup/"; \
	trap 'cp "$$backup/go.mod" go.mod; cp "$$backup/go.sum" go.sum; rm -rf "$$backup"' EXIT INT TERM; \
	if ! GOFLAGS=-mod=mod $(GO_CMD) mod tidy; then \
		echo "FAIL: go mod tidy did not run cleanly"; \
		exit 1; \
	fi; \
	rc=0; \
	diff -u "$$backup/go.mod" go.mod > "$$backup/delta.mod" || rc=1; \
	diff -u "$$backup/go.sum" go.sum > "$$backup/delta.sum" || rc=1; \
	if [ "$$rc" -eq 0 ]; then \
		echo "PASS: go.mod and go.sum are tidy"; \
	else \
		echo "FAIL: go mod tidy would change go.mod/go.sum."; \
		echo "      Run 'go mod tidy' and commit the result. Delta:"; \
		cat "$$backup/delta.mod" "$$backup/delta.sum"; \
	fi; \
	exit $$rc

race:
	# fiatjaf.com/nostr's pinned optimized serializer trips checkptr under -race.
	# Keep race instrumentation enabled while disabling only that incompatible check.
	$(GO_CMD) test -mod=readonly -race -gcflags=all=-d=checkptr=0 ./...

# The vendored, patched copy of fiatjaf.com/nostr under third_party/ must be
# upstream's pinned release plus exactly our one race patch. This proves it, by
# reconstructing the expected tree and diffing. It is not part of `check` because
# it may need the network to re-fetch the pristine release, and `check` should
# stay offline-capable; run it when touching the fork or before a release.
nostr-fork-verify:
	./scripts/verify-nostr-fork.sh

# Load-test the race window the fork closes: `make race-load` runs the affected
# tests at high count under -race (override with RACE_LOAD_COUNT). Separately,
# `./scripts/race-load-test.sh --prove-necessary` re-checks that stock upstream
# still races, which is the check to run before anyone deletes the fork.
# See docs/designs/gonostr-subscription-race.md.
RACE_LOAD_COUNT ?= 50
race-load:
	./scripts/race-load-test.sh $(RACE_LOAD_COUNT)

# The published API contract gate. The schema document and the two generated
# catalogs are what an integrator writes a client against, so a change to either
# has to be acknowledged rather than merely compile.
# The published Go SDK lives here. It is a path a future release can turn into
# its own module by adding a go.mod beside it, which is why nothing in it may
# import this module's internal packages.
SDK_GO_DIR ?= sdk/go/manifest

api-contract:
	$(GO_CMD) test -mod=readonly -run='^(TestSchemaCompilesAgainstTheResolver|TestSchemaDocumentPublishesTheV1Contract|TestMutationCatalogMatchesTheCheckedInContract|TestReadCatalogPublishesOnlyAnsweredMethods|TestSchemaContractBytesAreFrozen|TestCurrentSchemaIsCompatibleWithTheFrozenV1Floor|TestMethodManifestMatchesTheCheckedInContract|TestMethodManifestDescribesExactlyTheRegisteredMethods)$$' ./internal/api/graphql
	$(GO_CMD) test -mod=readonly -run='^TestPublishedSchemaArtifactsAreCurrent$$' ./cmd/manifest-api
	$(GO_CMD) test -mod=readonly ./$(SDK_GO_DIR)/... ./test/sdkcontract

# Refresh the published v1 contract under docs/api/v1. It is local-only for the
# same reason compat-update is: a job that rewrote the contract it verifies
# would prove nothing.
api-schema:
	@if [ -n "$$CI" ]; then \
	  echo "api-schema is local-only: CI must never rewrite the contract it verifies" >&2; \
	  exit 1; \
	fi
	$(GO_CMD) run -mod=readonly $(API_CMD_DIR) export-schema --write-all docs/api/v1

# Refresh the published Go SDK's generated contract from docs/api/v1. Local-only
# for the same reason api-schema is.
sdk-contract:
	@if [ -n "$$CI" ]; then \
	  echo "sdk-contract is local-only: CI must never rewrite the contract it verifies" >&2; \
	  exit 1; \
	fi
	cp -f docs/api/v1/method-manifest.json $(SDK_GO_DIR)/contract/method-manifest.json
	cp -f docs/api/v1/schema-contract.json $(SDK_GO_DIR)/contract/schema-contract.json
	$(GO_CMD) generate ./$(SDK_GO_DIR)/...

# Refresh the published TypeScript SDK's generated contract. Local-only for the
# same reason sdk-contract is: a job that rewrote the contract it verifies would
# prove nothing.
#
# It is a GO command because the generator is Go. That is the point: a contract
# change made by somebody with no Node installed still regenerates and still
# fails `go test ./...` if it is not committed, so the TypeScript client cannot
# go stale in the gap between two toolchains.
sdk-ts-contract:
	@if [ -n "$$CI" ]; then \
	  echo "sdk-ts-contract is local-only: CI must never rewrite the contract it verifies" >&2; \
	  exit 1; \
	fi
	cp -f docs/api/v1/method-manifest.json $(SDK_TS_DIR)/contract/method-manifest.json
	cp -f docs/api/v1/schema-contract.json $(SDK_TS_DIR)/contract/schema-contract.json
	$(GO_CMD) run -mod=readonly ./$(SDK_TS_DIR)/internal/gen/cmd/gents $(SDK_TS_DIR)

# Refresh the certified SDK contract corpus: the frozen artifact BOTH SDKs are
# held to. Local-only for the same reason.
#
# Regenerating it without re-running `make sdk-ts-test` is exactly the drift the
# corpus exists to prevent, which is why the failure message says so.
sdk-contract-corpus:
	@if [ -n "$$CI" ]; then \
	  echo "sdk-contract-corpus is local-only: CI must never rewrite the corpus it verifies" >&2; \
	  exit 1; \
	fi
	$(GO_CMD) test -mod=readonly -count=1 -run '^TestSDKContractCorpusIsCurrent$$' ./test/sdkcontract -update-corpus

fuzz-smoke:
	$(GO_CMD) test -mod=readonly -run='^$$' -fuzz='^FuzzContextVMIntentEventJSON$$' -fuzztime=$(FUZZ_SMOKE_COUNT) -parallel=1 ./internal/taskfabric
	$(GO_CMD) test -mod=readonly -run='^$$' -fuzz='^FuzzContextVMResponseEventJSON$$' -fuzztime=$(FUZZ_SMOKE_COUNT) -parallel=1 ./internal/taskfabric

acceptance-contract:
	$(GO_CMD) test -mod=readonly -run='^TestThreeAgentAcceptanceContract$$' ./test/acceptance

# The Phase 2 team collaboration acceptance walk, hermetic tier.
#
# It needs no Docker, no relay operator, and no network: the criteria run
# against real signed events, the real indexer, the real resolvers, and an
# in-process websocket relay. It is therefore part of the ordinary gate rather
# than an optional extra, which is the whole point of a phase gate.
acceptance-team:
	$(GO_CMD) test -mod=readonly -count=1 ./test/acceptance/team

# Hermetic relay-only development automation journey; no hosted CI service or
# forge credentials are required.
acceptance-development-automation:
	$(GO_CMD) test -mod=readonly -count=1 ./test/acceptance/developmentautomation

# The Phase 3 API-ecosystem acceptance walk. It proves the criterion "API
# applications cannot exceed their referenced grant scopes" end to end, from
# signed events through the coordinator to the published Go SDK over NIP-98.
# Hermetic: no Docker, no relay, no network.
acceptance-api-ecosystem:
	$(GO_CMD) test -mod=readonly -count=1 ./test/acceptance/apiecosystem

# The Phase 3 operational-hardening acceptance walk. It proves the criterion
# "Hosted service loss does not prevent reconstruction from team-selected relays
# and backups" end to end -- total loss, then reconstruction from one archive
# plus a fresh relay -- and the four resilience mechanisms alongside it: relay
# failover, abuse budgets, corruption recovery, multi-tenant isolation.
# Hermetic: in-process relays, no Docker, no network.
acceptance-ops-hardening:
	$(GO_CMD) test -mod=readonly -count=1 ./test/acceptance/opshardening

# The Phase 3 replacement-acceptance walk: one team, one compressed week,
# proving the criterion the whole plan is judged on -- "a team can operate daily
# without Linear for issues, projects, cycles, views, triage, notifications,
# integrations, analytics, and administration".
#
# It runs inside `make check` for the reason the Phase 2 gate does: a gate that
# only ran on demand would not be a gate.
# It depends on the two narrower groups rather than repeating them: the criteria
# audit runs the union of the tests the plan's eight acceptance criteria rest on,
# and the cross-language group runs every Go end of the thirteen certified
# corpora. Running this one target therefore runs the whole x7v suite -- the
# inventory and certification rules, the criteria audit, the cross-language
# convergence walk, and the compressed week -- as one gate.
acceptance-replacement: acceptance-phase3-criteria acceptance-cross-language
	$(GO_CMD) test -mod=readonly -count=1 ./test/acceptance/replacement/...

# The enterprise identity lifecycle journey.
#
# It is its own target rather than folded into acceptance-replacement because it
# answers a different question: not "do the two languages agree" nor "do the
# eight criteria hold", but "does one employee's whole lifecycle -- provisioned,
# proven, granted, admitted, revoked, excluded -- compose end to end through the
# real indexer and the real coordinator".
#
# Every claim it makes is asserted against PROJECTED state. The sub-journeys are
# proven at unit level in internal/identitydaemon; this is the tie-together, and
# the thing it adds is that nothing in it is answered by a hand-built snapshot.
acceptance-identity:
	$(GO_CMD) test -mod=readonly -count=1 ./test/acceptance/identity

# The Phase 3 acceptance criteria, run as one group.
#
# The plan states eight criteria and the workstreams that proved them are
# spread across the tree, so "do the criteria still hold" is a question no
# single package answers. This target asks it in one run: the union of every
# Go test the criteria audit cites, and nothing else.
#
# The union is NOT maintained by hand. TestTheGroupTargetRunsEveryCitedGoTest
# parses this recipe and refuses if a cited test is not covered by it, so a
# criterion that gains evidence gains it here too or the audit fails.
#
# Web evidence -- the accessibility baseline, the browser's offline queue and
# the wipe-and-resync dashboard rebuild -- cannot run here: it needs pnpm and a
# browser. It is gated through `make check` (which folds in `web-check`, and
# so covers `make web-test`, `make web-build`, and `make web-e2e`) and the
# separately required CI web job (`make web-e2e-live`, live-relay tier). It is
# recorded in the audit with the gate that runs it, rather than folded in and
# quietly not run.
acceptance-phase3-criteria:
	$(GO_CMD) test -mod=readonly -count=1 -run '^(TestATeamOperatesAWholeWeekWithoutLinear|TestAnalyticsSeriesCoverageGapIsBoundedIncompleteAndNamed|TestAnalyticsSeriesIsPermutationIndependent|TestAppRevocationRendersTheInstallationInert|TestAuthoritativeRefusalsFreezeTheEntry|TestDeclaringAProfileIsNotConsentToIt|TestDeriveManifestPinsBatchPurelyFromHistory|TestFlushLifecycleEndsInMaterialized|TestForgeWriteEchoDoesNotCreateUpdateLoop|TestGitHubSourceSuppressesManifestStatusEcho|TestGitHubWebhookMergeLifecycleAndEchoSuppressionJourney|TestGitLabSourceSuppressesReservedManifestStatusEcho|TestGiteaSourceSuppressesManifestStatusEcho|TestIncompleteEvidenceLeavesTheEntryPublished|TestInstalledAppIsAdmittedForExactlyItsProfileMethods|TestJourney1ReconstructionAfterTotalHostedServiceLoss|TestJourney1TamperedArchiveIsRefused|TestJourney2RelayFailoverKeepsEveryWrite|TestJourney5OneTenantsCatastropheDoesNotTouchAnother|TestLinearFixtureJourneyUsesSignedReversalAndNamesInterference|TestLinearJSONFixtureMapsNestedCatalogsNotesAliasesAndAttachments|TestMutationContractExport|TestObservationOriginCollisionRollsBackCursor|TestObservationPlanningReconsidersChangedRuleRevision|TestOnlineOnlyOperationsAreRefusedBeforeStorage|TestPartitionMergeConvergence|TestPrivateTagsHoldAndOnlyMemoryContentIsEncrypted|TestProjectTrendDeclaresCoverageGapsOutsideTheDigest|TestProjectTrendIsPermutationIndependent|TestProviderForgeWritersConformance|TestQueueFlagRefusesOnlineOnlyOperations|TestRebuildPreservesTheInstallationAndTheAppProjection|TestReconstructionFromArchiveProducesByteIdenticalProjections|TestReversalTombstonesInReverseDependencyOrder|TestRotatingAnInstallationRetiresTheOldGrantAndAdmitsTheNew|TestSetElementConflictUsesCausalLWWAndRetainsDifferentLoser|TestTaskUpdateQueuesOfflineAndIsInspectable|TestTeamExportsItsStateWithNoHostedProvider|TestThirdPartyEditIsRefusedItemWiseWithCitedEvents|TestVelocityAndBurnupArePermutationIndependent|TestVelocityAndBurnupDeclareCoverageGaps|TestVerifyAnalyticsSeriesRefusesTampering)$$' \
	  ./cmd/manifest \
	  ./internal/analytics \
	  ./internal/backup \
	  ./internal/developmentautomation \
	  ./internal/forgewriter \
	  ./internal/importbatch \
	  ./internal/importinterchange \
	  ./internal/materializer \
	  ./internal/mutationqueue \
	  ./internal/taskfabric \
	  ./test/acceptance/apiecosystem \
	  ./test/acceptance/developmentautomation \
	  ./test/acceptance/opshardening \
	  ./test/acceptance/replacement/dailyjourney \
	  ./test/acceptance/team

# The cross-language certification group.
#
# Thirteen corpora hold the Go and TypeScript semantic cores together, and
# each has two ends: the Go generator that owns the semantics and the browser
# port that reads the corpus in place. This target runs every Go end at once,
# plus the convergence walk that checks the corpora are self-contained and the
# Go-only boundaries are still boundaries.
#
# The union is derived, not hand-kept: TestTheCrossLanguageGroupTargetRunsEveryCitedGoTest
# parses this recipe in both directions -- nothing cited is missing, nothing
# uncited is run.
#
# The TypeScript ends cannot run here; they need pnpm. They are gated by the
# required CI web job (make web-test) and recorded in the ledger with that
# gate, rather than folded in and quietly not run.
acceptance-cross-language:
	$(GO_CMD) test -mod=readonly -count=1 -run '^(TestAnalyticsSeriesVectorsAreReproducibleFromTheCorpusOwnEvents|TestBurnupVectorsAreReproducibleFromTheCorpusOwnEvents|TestCompiledQueryAgreesWithTheReferenceEvaluator|TestCustomerReportDerivesRevisionPinnedAttainment|TestCustomerReportIsPermutationIndependent|TestCustomerReportsAreDeliberatelyGoOnly|TestEntityQueryPlanWebVectorMatchesTheLivePlan|TestMaterializerGoldenVectors|TestMutationContractExport|TestNamingMagicCorpus|TestNotificationEndToEnd|TestNotificationGoldenVectors|TestPadmeBucketSharedVectors|TestProjectTrendVectorsAreReproducibleFromTheCorpusOwnEvents|TestSDKContractCorpusIsCurrent|TestSavedViewGoldenVectors|TestTaskTemplateGoldenVectors|TestTheAnalyticsCorpusCarriesTheFrontierItsVectorsWereTakenAt|TestTheAnalyticsCorpusIsSelfContainedExceptForItsCoverageQualifier|TestTheAppInstallCorpusWordsAreTheCoordinatorsOwn|TestTheCertifiedCorporaAreReadInPlaceRatherThanCopied|TestVerifyCustomerReportFactsRefusesTampering|TestWebAnalyticsBurnupGoldenVectors|TestWebAnalyticsProjectTrendGoldenVectors|TestWebAnalyticsSeriesGoldenVectors|TestWebAppInstallGoldenVectors|TestWebConversationGoldenVectors|TestWebCustomerEntityGoldenVectors|TestWebDashboardEntityGoldenVectors|TestWebIntakeGoldenVectors|TestWebPresenceGoldenVectors|TestWebRoadmapGoldenVectors)$$' \
	  ./internal/analytics \
	  ./internal/customerreport \
	  ./internal/developmentautomation \
	  ./internal/indexer \
	  ./internal/intake \
	  ./internal/materializer \
	  ./internal/notification \
	  ./internal/notificationworker \
	  ./internal/project \
	  ./internal/protocol \
	  ./internal/savedview \
	  ./internal/taskfabric \
	  ./internal/tasktemplate \
	  ./internal/viewquery \
	  ./test/acceptance/replacement/convergence \
	  ./test/sdkcontract

# The same walk against disposable Docker relays. It is deliberately outside
# check and test-full, exactly like compat-live: it fails rather than skips, and
# a gate that required Docker would stop being runnable on a laptop.
.PHONY: acceptance-team-live
acceptance-team-live:
	./scripts/run-team-acceptance-live.sh

# The hermetic bd compatibility gate: the whole cmd/bd suite (which contains the
# in-process workflow corpus and the catalog coverage gate), the corpus package
# itself, and the process tier against the freshly built binary.
#
# It never invokes Docker and never passes -update: a job that could rewrite the
# expectations it verifies would prove nothing. The live relay tier is a
# separate, explicit target and is not part of this one.
compat: test-binaries
	$(GO_CMD) test -mod=readonly ./cmd/bd
	MANIFEST_COMPAT_BD_BINARY="$(abspath $(BIN_DIR)/$(COMPAT_BINARY_NAME))" \
	  MANIFEST_COMPAT_REQUIRE_PROCESS=1 \
	  $(GO_CMD) test -mod=readonly ./test/compat/beads

# The bd compatibility live relay tier.
#
# It is deliberately outside check, test-full, compat, and every release
# prerequisite: it needs Docker and takes minutes, so it runs on demand and on
# a schedule rather than on every change. It fails rather than skips when
# Docker, the relays, or the binary are missing, because a live tier that
# skipped would report success for a run that certified nothing.
compat-live: test-binaries
	./scripts/run-bd-compat-live.sh

# Local-only live fixture refresh, the live tier's counterpart to
# compat-update. It runs the same relays and the same scenarios; it only
# authors what they produced instead of comparing against it.
compat-live-update: test-binaries
	@if [ -n "$$CI" ]; then \
	  echo "compat-live-update is local-only: CI must never rewrite the expectations it verifies" >&2; \
	  exit 1; \
	fi
	MANIFEST_COMPAT_LIVE_UPDATE=1 ./scripts/run-bd-compat-live.sh

# A compact, machine-readable record of what the corpus covers, for CI to retain
# alongside the run.
compat-coverage:
	@mkdir -p $(BUILD_DIR)
	$(GO_CMD) test -mod=readonly -run='^TestCatalogCoverageSummary$$' -v ./cmd/bd \
	  > $(BUILD_DIR)/compat-coverage.txt 2>&1 || (cat $(BUILD_DIR)/compat-coverage.txt; exit 1)
	@printf 'wrote %s\n' "$(BUILD_DIR)/compat-coverage.txt"

# Local-only fixture refresh. CI must never reach this target, so it refuses
# outright rather than relying on the in-test guard alone.
compat-update: test-binaries
	@if [ -n "$$CI" ]; then \
	  echo "compat-update is local-only: CI must never rewrite the expectations it verifies" >&2; \
	  exit 1; \
	fi
	$(GO_CMD) test -mod=readonly -run='^TestBDCompatibilityCorpus$$' ./cmd/bd -update
	MANIFEST_COMPAT_BD_BINARY="$(abspath $(BIN_DIR)/$(COMPAT_BINARY_NAME))" \
	  MANIFEST_COMPAT_REQUIRE_PROCESS=1 \
	  $(GO_CMD) test -mod=readonly -run='^TestBDCompatibilityProcessCorpus$$' ./test/compat/beads -update-process

# Compile and execute the tagged package; live tests skip unless their explicit
# environment is present. This is not a live acceptance result.
acceptance-smoke: deployment-check
	$(GO_CMD) test -mod=readonly -tags=manifest_acceptance -run='^TestLive' ./test/acceptance

acceptance-live:
	@test -n "$${MANIFEST_ACCEPTANCE_RELAYS:-$${NOSTRIG_ACCEPTANCE_RELAYS:-}}" || (echo "MANIFEST_ACCEPTANCE_RELAYS is required" >&2; exit 2)
	@test -n "$${MANIFEST_ACCEPTANCE_BUNKER_URL:-$${NOSTRIG_ACCEPTANCE_BUNKER_URL:-}}" || (echo "MANIFEST_ACCEPTANCE_BUNKER_URL is required" >&2; exit 2)
	@test -n "$${MANIFEST_ACCEPTANCE_CLIENT_SECRET:-$${NOSTRIG_ACCEPTANCE_CLIENT_SECRET:-}}" || (echo "MANIFEST_ACCEPTANCE_CLIENT_SECRET is required" >&2; exit 2)
	$(GO_CMD) test -mod=readonly -tags=manifest_acceptance -run='^TestLive' -v ./test/acceptance

acceptance-signet-disposable:
	./scripts/run-disposable-signet-acceptance.sh

deployment-check:
	./scripts/validate-deployment.sh

# Owns a clean three-relay lifecycle and captures the verbose ceremony log.
# Signet is intentionally not started: all four identities are ephemeral local
# test signers, which keeps the final scenario unattended and disposable.
acceptance-three-agent:
	@set -eu; \
	if [ -z "$${MANIFEST_ACCEPTANCE_COMPOSE_FILE:-}" ] && [ -n "$${NOSTRIG_ACCEPTANCE_COMPOSE_FILE:-}" ]; then echo "warning: NOSTRIG_ACCEPTANCE_COMPOSE_FILE is deprecated; use MANIFEST_ACCEPTANCE_COMPOSE_FILE instead" >&2; fi; \
	if [ -z "$${MANIFEST_ACCEPTANCE_LOG:-}" ] && [ -n "$${NOSTRIG_ACCEPTANCE_LOG:-}" ]; then echo "warning: NOSTRIG_ACCEPTANCE_LOG is deprecated; use MANIFEST_ACCEPTANCE_LOG instead" >&2; fi; \
	compose="$${MANIFEST_ACCEPTANCE_COMPOSE_FILE:-$${NOSTRIG_ACCEPTANCE_COMPOSE_FILE:-$(CURDIR)/test/acceptance/compose.yaml}}"; \
	log="$${MANIFEST_ACCEPTANCE_LOG:-$${NOSTRIG_ACCEPTANCE_LOG:-$(CURDIR)/build/manifest-crm-acceptance.log}}"; \
	export SIGNET_DB_KEY="$${SIGNET_DB_KEY:-0000000000000000000000000000000000000000000000000000000000000000}"; \
	export SIGNET_BUNKER_NSEC="$${SIGNET_BUNKER_NSEC:-unused-by-three-agent-acceptance}"; \
	mkdir -p "$$(dirname "$$log")"; \
	docker compose -f "$$compose" down -v --remove-orphans >/dev/null 2>&1 || true; \
	cleanup() { docker compose -f "$$compose" down -v --remove-orphans >/dev/null 2>&1 || true; }; \
	trap cleanup EXIT INT TERM; \
	docker compose -f "$$compose" up -d relay-1 relay-2 relay-3; \
	if MANIFEST_ACCEPTANCE_CONTROL_DOCKER=1 \
		MANIFEST_ACCEPTANCE_RELAYS="ws://127.0.0.1:17001,ws://127.0.0.1:17002,ws://127.0.0.1:17003" \
		MANIFEST_ACCEPTANCE_COMPOSE_FILE="$$compose" \
		$(GO_CMD) test -mod=readonly -count=1 -tags=manifest_acceptance \
			-run='^TestFinalThreeAgentLiveAcceptance$$' -v ./test/acceptance >"$$log" 2>&1; then \
		cat "$$log"; \
	else \
		status=$$?; cat "$$log"; exit $$status; \
	fi

# Compile all three invocation names and smoke-test that each responds. It
# proves the binaries link and dispatch; it is not a distribution approval.
test-binaries: build
	@$(BIN_DIR)/$(BINARY_NAME) --help >/dev/null
	@$(BIN_DIR)/$(LEGACY_BINARY_NAME) --help >/dev/null
	@$(BIN_DIR)/$(COMPAT_BINARY_NAME) --help >/dev/null
	# The API binary must refuse an empty configuration rather than start with
	# one: a service that came up serving nothing safely is one an operator
	# discovers is misconfigured from a caller's error report.
	@if $(BIN_DIR)/$(API_BINARY_NAME) -check >/dev/null 2>&1; then \
	  echo "manifest-api accepted an empty configuration" >&2; \
	  exit 1; \
	fi
	# The indexer binary must refuse one too, for the same reason: an indexer
	# following no repository would report itself healthy while indexing nothing.
	@if $(BIN_DIR)/$(INDEXER_BINARY_NAME) -check >/dev/null 2>&1; then \
	  echo "manifest-indexer accepted an empty configuration" >&2; \
	  exit 1; \
	fi
	@$(BIN_DIR)/$(COMPAT_BINARY_NAME) dolt >/dev/null 2>&1; \
	  status=$$?; \
	  if [ "$$status" -ne 9 ]; then \
	    echo "bd dolt exited $$status, want the documented not-implemented code 9" >&2; \
	    exit 1; \
	  fi
	@printf 'built %s, %s, %s, %s, and %s\n' "$(BINARY_NAME)" "$(LEGACY_BINARY_NAME)" "$(COMPAT_BINARY_NAME)" "$(API_BINARY_NAME)" "$(INDEXER_BINARY_NAME)"

# Release packaging is blocked until the bd naming/trademark review is
# externally approved. Approving it is a legal and product decision, not an
# engineering one, so this gate reads the review document rather than a flag.
bd-name-review-gate:
	@scripts/validate-bd-name-release.sh $(NAME_REVIEW_DOC)

# --- Hosted PostgreSQL index store -----------------------------------------
# Provisions a disposable PostgreSQL and runs the coverage that needs a real
# one: the backend-neutral store conformance suite, and the cross-backend proofs
# that SQLite and PostgreSQL fold one canonical event stream to byte-identical
# projections -- including a streaming rebuild of a corpus an order of magnitude
# above the local advisory ceiling, paged differently on each backend.
#
# It is a separate target rather than part of `test` because it needs Docker,
# and `go test ./...` must stay runnable on a machine without it -- the tests
# skip when MANIFEST_POSTGRES_DSN is unset rather than failing.
POSTGRES_IMAGE ?= postgres:16-alpine
POSTGRES_CONTAINER ?= manifest-acceptance-postgres
POSTGRES_PORT ?= 55433
# The database is created with C collation. This store's projections are
# ordered data and SQLite compares text bytewise; a glibc locale would order the
# same columns differently. The migrations pin COLLATE "C" per column so this is
# belt and braces, and it keeps the acceptance database honest about it.
acceptance-postgres:
	@set -eu; \
	cleanup() { docker rm -f $(POSTGRES_CONTAINER) >/dev/null 2>&1 || true; }; \
	trap cleanup EXIT INT TERM; \
	cleanup; \
	docker run -d --name $(POSTGRES_CONTAINER) \
		-e POSTGRES_PASSWORD=manifest -e POSTGRES_USER=manifest -e POSTGRES_DB=manifest \
		-e POSTGRES_INITDB_ARGS="--lc-collate=C --lc-ctype=C" \
		-p $(POSTGRES_PORT):5432 $(POSTGRES_IMAGE) >/dev/null; \
	ready=0; \
	for attempt in $$(seq 1 60); do \
		if docker exec $(POSTGRES_CONTAINER) pg_isready -U manifest >/dev/null 2>&1; then ready=1; break; fi; \
		sleep 2; \
	done; \
	if [ "$$ready" -ne 1 ]; then echo "postgres did not become ready" >&2; docker logs $(POSTGRES_CONTAINER) >&2; exit 1; fi; \
	MANIFEST_POSTGRES_DSN="postgres://manifest:manifest@127.0.0.1:$(POSTGRES_PORT)/manifest" \
		$(GO_CMD) test -mod=readonly -count=1 \
			./internal/indexstore/postgres/... \
			-run 'TestStoreConformance|TestSchemaVersionParity|TestRequireFTS5IsSatisfiedByTheTsvectorAccelerator|TestForcedFallbackDisablesTheAccelerator|TestAcceleratorStoresOneLexemePerTerm|TestSearchIsByteIdenticalAcrossBackendsAndSearchModes|TestRejectsNonByteOrderedText'; \
	MANIFEST_POSTGRES_DSN="postgres://manifest:manifest@127.0.0.1:$(POSTGRES_PORT)/manifest" \
		$(GO_CMD) test -mod=readonly -count=1 \
			./internal/indexer/ -run 'TestSQLiteAndPostgresProjectByteIdentically|TestStreamingRebuildIsByteIdenticalOnPostgres'

# `web-check` is last because it is the slowest and the most likely to fail for
# a reason a Go change did not cause; the Go gates still report first.
check: tidy-check nostr-fork-verify test vet race api-contract acceptance-team acceptance-development-automation acceptance-api-ecosystem acceptance-ops-hardening acceptance-identity acceptance-replacement acceptance-postgres web-check

test-full: check fuzz-smoke acceptance-contract acceptance-smoke deployment-check

# --- Relay-only web client -------------------------------------------------
#
# These targets do not appear in `test`, `race`, `api-contract`, `compat`, or
# `test-binaries`: those Go gates keep meaning exactly what they meant.
#
# `check` is the exception, and it is a deliberate reversal (nostrig-umte).
# The web gate used to be "required alongside" the Go gates rather than folded
# into them, and in CI that meant a separate `web` job with `needs: quality`.
# The consequence was discovered rather than predicted: when `quality` failed
# for an unrelated reason the `web` job was SKIPPED, so three e2e failures rode
# main without ever being reported by anything. A gate that a sibling failure
# can silently switch off is not a gate.
#
# The cost is real and is accepted knowingly: `make check` now needs pnpm and a
# Playwright chromium, so a Go-only contributor pays for a browser download.

web-install:
	$(PNPM_RUN) install --frozen-lockfile

web-typecheck: web-install
	$(PNPM_RUN) run typecheck

# The vector certification. It reads the Go-owned corpora in
# internal/*/testdata directly -- never a copy -- so regenerating a corpus
# without updating the port fails here.
web-test: web-typecheck
	$(PNPM_RUN) run test

web-build: web-install
	$(PNPM_RUN) run build

# Proves the one property the unit tests cannot: the built application boots
# and runs with every non-application origin blocked.
web-e2e: web-build
	$(PNPM_RUN) exec playwright install --with-deps chromium
	$(PNPM_RUN) run e2e

# The live tier. It runs the browser against a real relay with real signatures
# and a real NIP-59 envelope. It is opt-in and it skips loudly without a relay,
# because a skipped live tier reported as a pass is worse than no live tier at
# all. It is emphatically not a substitute for `make acceptance-live`, which
# owns the coordinator's own handler semantics.
#
# It installs its own browser, as `web-e2e` does: CI's `web` job runs this
# target without running `web-e2e` first, and failed for want of a chromium.
web-e2e-live:
	$(PNPM_RUN) exec playwright install --with-deps chromium
	@echo "starting a disposable relay on 127.0.0.1:$(WEB_E2E_RELAY_PORT)"
	@docker run -d --rm --name $(WEB_E2E_RELAY_NAME) -p $(WEB_E2E_RELAY_PORT):8080 $(WEB_E2E_RELAY_IMAGE) >/dev/null
	@sleep 4
	@MANIFEST_WEB_E2E_LIVE=1 $(PNPM_RUN) exec playwright test live-relay; 	  status=$$?; 	  docker stop $(WEB_E2E_RELAY_NAME) >/dev/null 2>&1 || true; 	  exit $$status

# The web gate. `web-e2e` belongs here rather than only in CI: it is the only
# target that proves the built application actually boots and runs, and while
# it sat outside every aggregate the three specs it covers were free to rot.
web-check: web-test web-build web-e2e

# --- TypeScript SDK ---------------------------------------------------------
#
# Additive, exactly like the web targets: they do not appear in `check`, `test`,
# `race`, `api-contract`, `compat`, or `test-binaries`. The Go gates keep
# meaning what they meant.
#
# The Go half of this SDK's certification -- the generated contract is current,
# the embedded artifacts match the published ones, the sources import nothing
# outside the package, and the corpus is current -- runs in the ordinary Go
# gate with no Node at all. Only the corpus REPRODUCTION needs pnpm.

sdk-ts-install:
	$(PNPM_SDK_TS) install --frozen-lockfile

sdk-ts-typecheck: sdk-ts-install
	$(PNPM_SDK_TS) run typecheck

# The certification. It reads the Go-owned corpus in
# test/sdkcontract/testdata/v1 directly -- never a copy -- so regenerating the
# corpus without updating this port fails here.
sdk-ts-test: sdk-ts-typecheck
	$(PNPM_SDK_TS) run test

sdk-ts-check: sdk-ts-test

image:
	docker build --pull --tag $(IMAGE_NAME) .

# Produces an OCI archive with BuildKit SBOM and provenance attestations. The
# digest file is the immutable OCI manifest digest recorded by BuildKit.
release-image: bd-name-review-gate
	@mkdir -p $(BUILD_DIR)
	docker buildx build --pull \
		--platform $(OCI_PLATFORM) \
		--tag $(IMAGE_NAME) \
		--sbom=generator=$(SBOM_GENERATOR) \
		--provenance=mode=max \
		--output type=oci,dest=$(OCI_ARCHIVE) \
		--metadata-file $(IMAGE_METADATA) \
		.
	@grep -Eo '"containerimage.digest"[[:space:]]*:[[:space:]]*"sha256:[0-9a-f]{64}"' $(IMAGE_METADATA) \
		| head -n 1 | cut -d '"' -f 4 > $(IMAGE_DIGEST)
	@test -s $(IMAGE_DIGEST)
	@printf 'image digest: %s\n' "$$(cat $(IMAGE_DIGEST))"
	@printf 'OCI archive (includes SBOM): %s\n' "$(OCI_ARCHIVE)"

sbom: release-image

clean:
	@rm -rf $(BIN_DIR) $(BUILD_DIR)
