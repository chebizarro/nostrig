package taskfabric

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	gonostr "fiatjaf.com/nostr"
	cascontextvm "git.sharegap.net/cascadia/cascadia-go/contextvm"
	beadspb "github.com/chebizarro/nostrig/gen/beads"
	"github.com/chebizarro/nostrig/internal/dependency"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	memoryreducer "github.com/chebizarro/nostrig/internal/memory"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskmodel"
)

const reconciliationRequiredCode = "reconciliation_required"

// DualWriteMode selects the V2/V3 runtime authority for a served instance. The
// four modes are the ordered rollout stages of the cutover contract
// (docs/designs/dual-write-runtime-contract.md):
//
//   - legacy: V2-only. No V3 bundle is prepared or published. This is the
//     default a deployment boots into and the state shadow rolls back to.
//   - shadow: prepare every mutation's full V3 bundle and assert strict V2/V3
//     equivalence, but publish nothing and mutate no authoritative state. A
//     non-publishing canary; disabling it leaves V2 exactly as it was.
//   - dual-write: publish the durable V3/V2 bundle. V2 remains the client
//     compatibility authority, but every ACK proves the complete bundle.
//   - v3-authoritative: like dual-write for publication, but refuses to read or
//     write against a V2 base when no V3 checkpoint exists (fail-closed).
type DualWriteMode string

const (
	ModeLegacy          DualWriteMode = "legacy"
	ModeShadow          DualWriteMode = "shadow"
	ModeDualWrite       DualWriteMode = "dual-write"
	ModeV3Authoritative DualWriteMode = "v3-authoritative"
)

// orderedDualWriteModes is the rollout order. Adjacency here defines the legal
// one-step transitions the rollback matrix permits.
var orderedDualWriteModes = []DualWriteMode{ModeLegacy, ModeShadow, ModeDualWrite, ModeV3Authoritative}

// ValidDualWriteMode reports whether s names one of the four runtime modes.
func ValidDualWriteMode(s DualWriteMode) bool {
	return dualWriteModeIndex(s) >= 0
}

func dualWriteModeIndex(m DualWriteMode) int {
	for i, candidate := range orderedDualWriteModes {
		if candidate == m {
			return i
		}
	}
	return -1
}

// ModeTransitionAllowed reports whether an operator may boot in mode `to` after
// last serving in mode `from`. The rollback matrix permits moving at most one
// rollout stage per restart in either direction --
// legacy<->shadow<->dual-write<->v3-authoritative -- because the durable state
// files (outbox.json, commands.json, materializer-state.json) are preserved
// across a mode change and a single step never strands quorate V3 history. An
// empty `from` is a fresh deployment with no prior mode and may boot any valid
// mode.
func ModeTransitionAllowed(from, to DualWriteMode) bool {
	if !ValidDualWriteMode(to) {
		return false
	}
	if strings.TrimSpace(string(from)) == "" {
		return true
	}
	fi, ti := dualWriteModeIndex(from), dualWriteModeIndex(to)
	if fi < 0 {
		return false
	}
	delta := fi - ti
	if delta < 0 {
		delta = -delta
	}
	return delta <= 1
}

// DualWriteConfig contains immutable V3 planner inputs and durable state.
type DualWriteConfig struct {
	// Mode selects the runtime authority. The zero value is legacy (V2-only), so
	// an unconfigured handler behaves exactly as it did before dual-write.
	Mode                   DualWriteMode
	MaterializerStatePath  string
	ProtocolVersion        string
	MaterializerVersion    string
	PolicyReferences       map[string]PolicyReference
	MigrationAuthorization materializer.AuthorizationDecision
}

// engaged reports whether the instance prepares V3 bundles at all. It is false
// only for legacy (V2-only) or a nil/zero config.
func (c *DualWriteConfig) engaged() bool {
	return c != nil && c.Mode != ModeLegacy && strings.TrimSpace(string(c.Mode)) != ""
}

// publishes reports whether the instance publishes the durable V3/V2 bundle.
// Shadow prepares and compares but publishes nothing, so only dual-write and
// v3-authoritative return true.
func (c *DualWriteConfig) publishes() bool {
	return c != nil && (c.Mode == ModeDualWrite || c.Mode == ModeV3Authoritative)
}

// shadow reports the non-publishing observation mode.
func (c *DualWriteConfig) shadow() bool {
	return c != nil && c.Mode == ModeShadow
}

// v3Authoritative reports the mode that refuses a V2 read/write fallback when no
// V3 checkpoint exists for a task.
func (c *DualWriteConfig) v3Authoritative() bool {
	return c != nil && c.Mode == ModeV3Authoritative
}

func (c DualWriteConfig) materializerConfig() materializer.Config {
	return materializer.Config{ProtocolVersion: strings.TrimSpace(c.ProtocolVersion), MaterializerVersion: strings.TrimSpace(c.MaterializerVersion)}
}

func (c DualWriteConfig) Validate(repositories []string, outboxPath, journalPath string) error {
	if !c.engaged() {
		return nil
	}
	if !ValidDualWriteMode(c.Mode) {
		return fmt.Errorf("unknown dual-write mode %q", c.Mode)
	}
	// Every engaged mode prepares real V3 bundles, so it needs the materializer
	// state it reads the current checkpoint from. Only the publishing modes touch
	// the durable outbox and command journal; shadow observes without either.
	if strings.TrimSpace(c.MaterializerStatePath) == "" {
		return fmt.Errorf("%s mode requires a materializer-state path", c.Mode)
	}
	if c.publishes() && (strings.TrimSpace(outboxPath) == "" || strings.TrimSpace(journalPath) == "") {
		return fmt.Errorf("%s mode requires outbox and command journal paths", c.Mode)
	}
	if strings.TrimSpace(c.ProtocolVersion) == "" || strings.TrimSpace(c.MaterializerVersion) == "" {
		return fmt.Errorf("dual-write protocol and materializer versions are required")
	}
	if c.MigrationAuthorization.Outcome != materializer.AuthorizationAllow {
		return fmt.Errorf("dual-write migration authorization must allow mutations")
	}
	// The capabilities must arrive sorted and unique. A single pass over the
	// configured slice enforces that shape -- an adjacent descending pair is
	// unsorted, an adjacent equal pair is a duplicate -- and confirms mutation is
	// present, without sorting a second copy to compare against.
	capabilities := c.MigrationAuthorization.Capabilities
	hasMutationCapability := false
	for i, capability := range capabilities {
		if !validMigrationCapability(capability) {
			return fmt.Errorf("dual-write migration capability %q is invalid", capability)
		}
		if i > 0 && capabilities[i-1] > capability {
			return fmt.Errorf("dual-write migration capabilities must be sorted")
		}
		if i > 0 && capabilities[i-1] == capability {
			return fmt.Errorf("dual-write migration capabilities must be unique")
		}
		if capability == materializer.CapabilityMutation {
			hasMutationCapability = true
		}
	}
	if !hasMutationCapability {
		return fmt.Errorf("dual-write migration authorization requires mutation capability")
	}
	for _, repository := range cleanStrings(repositories) {
		policy := c.PolicyReferences[repository]
		if strings.TrimSpace(policy.Coordinate) == "" || strings.TrimSpace(policy.EventID) == "" {
			return fmt.Errorf("dual-write policy reference is required for repository %s", repository)
		}
		if _, err := gonostr.IDFromHex(policy.EventID); err != nil {
			return fmt.Errorf("dual-write policy event ID for %s is invalid", repository)
		}
	}
	return nil
}

func validMigrationCapability(capability materializer.AuthorityCapability) bool {
	switch capability {
	case materializer.CapabilityMutation, materializer.CapabilityCoordination,
		materializer.CapabilityProtectedTransition, materializer.CapabilityReview,
		materializer.CapabilityGate, materializer.CapabilityPurge:
		return true
	default:
		return false
	}
}

// PreparedIntent is the immutable bridge between existing handler semantics and
// the durable executor. LegacyResult is persisted inside Bundle before publish.
type PreparedIntent struct {
	Command          gonostr.Event
	Request          cascontextvm.Request
	Mutation         MutationKind
	Bundle           *MutationBundle
	Bundles          []*MutationBundle
	Group            *MutationGroup
	IntakeConversion *IntakeConversionReservation
	LegacyResult     json.RawMessage
}

type preparationLedger struct {
	PreparingLedger
	ctx          context.Context
	taskRequest  TaskMutationRequest
	queueRequest QueueMutationRequest
	bundle       *MutationBundle
}

func (l *preparationLedger) MutateTask(ctx context.Context, id string, mutate TaskMutation) (*TaskRecord, error) {
	var current *TaskRecord
	var decision TaskMutationResult
	bundle, err := l.PrepareTaskMutation(ctx, l.taskRequest, func(value *TaskRecord) (TaskMutationResult, error) {
		current = cloneTaskRecord(value)
		result, err := mutate(value)
		decision = result
		return result, err
	})
	if err != nil {
		return nil, err
	}
	l.bundle = cloneMutationBundle(bundle)
	if bundle != nil && bundle.Unchanged && bundle.DependencyValidation == nil {
		return cloneTaskRecord(current), nil
	}
	if decision.Delete {
		return &TaskRecord{EventID: auxiliaryEventID(bundle, BundleStageLegacyDelete)}, nil
	}
	eventID := ""
	if bundle.CompatibilityEvent != nil {
		eventID = bundle.CompatibilityEvent.ID.Hex()
	}
	return &TaskRecord{Issue: cloneIssue(bundle.ResultIssue), EventID: eventID, event: cloneBundleEventPointer(bundle.CompatibilityEvent)}, nil
}

func (l *preparationLedger) DuplicateTaskState(ctx context.Context, repository, taskID string) (protocol.TaskStateV3, bool, error) {
	reader, ok := l.PreparingLedger.(duplicateTaskStateReader)
	if !ok {
		return protocol.TaskStateV3{}, false, fmt.Errorf("handler ledger does not support duplicate task state reads")
	}
	return reader.DuplicateTaskState(ctx, repository, taskID)
}

func (l *preparationLedger) MutateQueue(ctx context.Context, repoAddr, queue string, mutate QueueMutation) (*QueueRecord, error) {
	var current *QueueRecord
	var decision QueueMutationResult
	bundle, err := l.PrepareQueueMutation(ctx, l.queueRequest, func(value *QueueRecord) (QueueMutationResult, error) {
		current = cloneQueueRecord(value)
		result, err := mutate(value)
		decision = result
		return result, err
	})
	if err != nil {
		return nil, err
	}
	l.bundle = cloneMutationBundle(bundle)
	if decision.Unchanged {
		return cloneQueueRecord(current), nil
	}
	out := cloneQueueRecord(decision.Queue)
	if out != nil && len(bundle.AuxiliaryEvents) > 0 {
		out.EventID = bundle.AuxiliaryEvents[0].Event.ID.Hex()
		out.CreatedAt = time.Unix(int64(bundle.AuxiliaryEvents[0].Event.CreatedAt), 0).UTC()
	}
	return out, nil
}

func auxiliaryEventID(bundle *MutationBundle, stage BundleStage) string {
	if bundle == nil {
		return ""
	}
	for _, event := range bundle.AuxiliaryEvents {
		if event.Stage == stage {
			return event.Event.ID.Hex()
		}
	}
	return ""
}

// PrepareIntent decodes a signed mutation intent and prepares its durable
// bundle without publishing it. Only a couple of resource families delegate to
// the registry handler through a preparation adapter, which preserves their
// callback validation and legacy result fields; the rest dispatch by resource
// family below and re-derive the request prologue -- unmarshal, method-tag
// fallback, descriptor lookup, param decode, and authorization -- that serve.go
// runs for the live path.
func (h *Handler) PrepareIntent(ctx context.Context, event *gonostr.Event, now time.Time) (*PreparedIntent, error) {
	if h == nil || h.Ledger == nil || event == nil {
		return nil, fmt.Errorf("handler, ledger, and intent are required")
	}
	// A prepared mutation is stamped at the resolution the protocol carries.
	// Both destinations of a dual-write -- the replaceable event's created_at
	// and the V3 scalar registry -- hold whole seconds, so a legacy document
	// stamped with sub-second precision could never equal its own projection
	// and would fail strict shadow equivalence for every mutation.
	now = now.UTC().Truncate(time.Second)
	var request cascontextvm.Request
	if err := json.Unmarshal([]byte(event.Content), &request); err != nil {
		return nil, err
	}
	if strings.TrimSpace(request.Method) == "" {
		request.Method, _ = nip34.TagFirst(event, "method")
	}
	descriptor, ok := methodDescriptor(request.Method)
	if !ok || descriptor.Mutation == MutationNone {
		return nil, fmt.Errorf("method %s is not a mutation", request.Method)
	}
	params, err := decodeParamObject(request.Params)
	if err != nil {
		return nil, err
	}
	if descriptor.Handler == handleBeadsImport {
		caller := event.PubKey.Hex()
		if err := h.authorize(ctx, event, request.Method, params, caller, now.UTC()); err != nil {
			return nil, err
		}
		bundle, preview, kind, err := h.prepareBeadsImportMutation(ctx, params, caller)
		if err != nil {
			return nil, err
		}
		legacyJSON, err := json.Marshal(preview)
		if err != nil {
			return nil, err
		}
		bundle.LegacyResult = append(json.RawMessage(nil), legacyJSON...)
		return &PreparedIntent{Command: cloneNostrEvent(*event), Request: request, Mutation: kind,
			Bundle: cloneMutationBundle(bundle), LegacyResult: append(json.RawMessage(nil), legacyJSON...)}, nil
	}
	if descriptor.Handler == handleBeadsRevert {
		caller := event.PubKey.Hex()
		if err := h.authorize(ctx, event, request.Method, params, caller, now.UTC()); err != nil {
			return nil, err
		}
		bundle, preview, kind, err := h.prepareBeadsRevertMutation(ctx, params, caller)
		if err != nil {
			return nil, err
		}
		legacyJSON, err := json.Marshal(preview)
		if err != nil {
			return nil, err
		}
		bundle.LegacyResult = append(json.RawMessage(nil), legacyJSON...)
		return &PreparedIntent{Command: cloneNostrEvent(*event), Request: request, Mutation: kind,
			Bundle: cloneMutationBundle(bundle), LegacyResult: append(json.RawMessage(nil), legacyJSON...)}, nil
	}
	if descriptor.Handler == handleEpicCloseEligible {
		return h.prepareEpicCloseIntent(ctx, event, request, params, now.UTC())
	}
	if descriptor.Handler == handleTaskSupersede {
		caller := event.PubKey.Hex()
		if err := h.authorize(ctx, event, request.Method, params, caller, now.UTC()); err != nil {
			return nil, err
		}
		if err := h.authorizeRepo(ctx, ResourceTask, stringParam(params, "task_id"), stringParam(params, "repo_addr")); err != nil {
			return nil, err
		}
		repository, _, err := h.resolveAuthorizationRepo(ctx, request.Method, params)
		if err != nil {
			return nil, err
		}
		policy := PolicyReference{}
		if h.DualWrite != nil {
			policy = h.DualWrite.PolicyReferences[repository]
		}
		linked, err := h.ExecuteLinkedTaskMutation(ctx, LinkedTaskMutationRequest{
			CommandID: event.ID.Hex(), Repository: repository,
			OldTaskID: stringParam(params, "task_id"), OldBaseEventID: stringParam(params, "base_event_id"),
			ReplacementTaskID: stringParam(params, "replacement_task_id"), ReplacementBaseEventID: stringParam(params, "replacement_base_event_id"),
			// The two strict-V3 bases, one per linked task. Read as a pair and
			// refused as a pair by ExecuteLinkedTaskMutation: a supersede
			// carrying one of them is a supersede that protects one task and
			// leaves the other exposed (nostrig-jarc).
			ExpectedPrimaryFrontierDigest:     stringParam(params, "expected_primary_frontier_digest"),
			ExpectedReplacementFrontierDigest: stringParam(params, "expected_replacement_frontier_digest"),
			Reason:                            stringParam(params, "reason"), At: now.UTC(), Policy: policy,
		})
		if err != nil {
			return nil, err
		}
		if linked == nil || len(linked.Bundles) != 2 {
			return nil, fmt.Errorf("supersede did not prepare both linked bundles")
		}
		primary := linked.Bundles[len(linked.Bundles)-1]
		return &PreparedIntent{
			Command: cloneNostrEvent(*event), Request: request, Mutation: descriptor.Mutation,
			Bundle: cloneMutationBundle(primary), Bundles: cloneMutationBundles(linked.Bundles),
			LegacyResult: append(json.RawMessage(nil), primary.LegacyResult...),
		}, nil
	}
	var explicitDependencyDelta *dependency.EdgeDelta
	if descriptor.Mutation == MutationTask {
		delta, present, parseErr := protocolDependencyDelta(params, stringParam(params, "task_id"), event.ID.Hex())
		if parseErr != nil {
			return nil, parseErr
		}
		if present {
			if !h.DualWrite.engaged() {
				return nil, fmt.Errorf("add_edges and remove_edge_ids require dual-write dependency validation")
			}
			explicitDependencyDelta = &delta
		}
	}
	if descriptor.Handler == handleTaskAssign && h.Coordinator != nil {
		// Coordinated task/assign prepares the soft grant and its execution-attempt
		// operations as one durable bundle. With no coordinator this branch is
		// skipped and assign falls through to the generic path below, which records
		// dispatch on the issue via recordDispatch exactly as before.
		caller := event.PubKey.Hex()
		if err := h.authorize(ctx, event, request.Method, params, caller, now.UTC()); err != nil {
			return nil, err
		}
		if descriptor.Resource == ResourceTask {
			if err := h.authorizeRepo(ctx, descriptor.Resource, stringParam(params, "task_id"), stringParam(params, "repo_addr")); err != nil {
				return nil, err
			}
		}
		plan, err := h.prepareAssignPlan(ctx, event, descriptor, params, caller)
		if err != nil {
			return nil, err
		}
		result, err := h.claimResult(ctx, plan, stringParam(params, "repo_addr"), "", now.UTC())
		if err != nil {
			return nil, err
		}
		legacyJSON, err := json.Marshal(result)
		if err != nil {
			return nil, fmt.Errorf("encode coordinated assign result: %w", err)
		}
		plan.Bundle.LegacyResult = append(json.RawMessage(nil), legacyJSON...)
		return &PreparedIntent{
			Command: cloneNostrEvent(*event), Request: request, Mutation: descriptor.Mutation,
			Bundle: cloneMutationBundle(plan.Bundle), LegacyResult: append(json.RawMessage(nil), legacyJSON...),
		}, nil
	}
	if descriptor.Handler == handleClaim || descriptor.Handler == handleTaskRelease {
		caller := event.PubKey.Hex()
		if err := h.authorize(ctx, event, request.Method, params, caller, now.UTC()); err != nil {
			return nil, err
		}
		if descriptor.Resource == ResourceTask {
			if err := h.authorizeRepo(ctx, descriptor.Resource, stringParam(params, "task_id"), stringParam(params, "repo_addr")); err != nil {
				return nil, err
			}
		}
		plan, err := h.prepareClaimPlan(ctx, event, descriptor, params, caller)
		if err != nil {
			return nil, err
		}
		claimQueue := stringParam(params, "queue")
		if descriptor.Name == "queue/claim-next" {
			claimQueue = queueName(claimQueue)
		}
		result, err := h.claimResult(ctx, plan, stringParam(params, "repo_addr"), claimQueue, now.UTC())
		if err != nil {
			return nil, err
		}
		legacyJSON, err := json.Marshal(result)
		if err != nil {
			return nil, fmt.Errorf("encode coordinated handler result: %w", err)
		}
		plan.Bundle.LegacyResult = append(json.RawMessage(nil), legacyJSON...)
		return &PreparedIntent{
			Command: cloneNostrEvent(*event), Request: request, Mutation: descriptor.Mutation,
			Bundle: cloneMutationBundle(plan.Bundle), LegacyResult: append(json.RawMessage(nil), legacyJSON...),
		}, nil
	}
	if descriptor.Mutation == MutationMolecule {
		caller := event.PubKey.Hex()
		if err := h.authorize(ctx, event, request.Method, params, caller, now.UTC()); err != nil {
			return nil, err
		}
		if !h.DualWrite.engaged() {
			return nil, fmt.Errorf("molecule mutation requires durable dual-write execution")
		}
		var group *MutationGroup
		var err error
		if descriptor.Handler == handleMoleculePour {
			pour, decodeErr := decodeMoleculePourRequest(params, event.ID.Hex())
			if decodeErr != nil {
				return nil, decodeErr
			}
			if h.DualWrite.PolicyReferences[pour.Repository] != pour.Policy {
				return nil, fmt.Errorf("molecule policy evidence does not match configured repository policy")
			}
			preparer := h.MoleculeMutations
			if preparer == nil {
				return nil, fmt.Errorf("handler does not support molecule pour preparation")
			}
			group, err = preparer.PrepareMoleculePour(ctx, pour)
		} else {
			lifecycle, decodeErr := decodeMoleculeLifecycleRequest(params, event.ID.Hex())
			if decodeErr != nil {
				return nil, decodeErr
			}
			if h.DualWrite.PolicyReferences[lifecycle.Repository] != lifecycle.Policy {
				return nil, fmt.Errorf("molecule policy evidence does not match configured repository policy")
			}
			preparer := h.MoleculeLifecycle
			if preparer == nil {
				preparer, _ = h.MoleculeMutations.(MoleculeLifecyclePreparingLedger)
			}
			if preparer == nil {
				return nil, fmt.Errorf("handler does not support molecule lifecycle preparation")
			}
			if descriptor.Handler == handleMoleculePromote {
				group, err = preparer.PrepareMoleculePromote(ctx, lifecycle)
			} else {
				group, err = preparer.PrepareMoleculeBurn(ctx, lifecycle)
			}
		}
		if err != nil {
			return nil, err
		}
		if group == nil || len(group.Bundles) == 0 {
			return nil, fmt.Errorf("method %s did not prepare a molecule mutation group", request.Method)
		}
		primary := group.Bundles[len(group.Bundles)-1]
		return &PreparedIntent{Command: cloneNostrEvent(*event), Request: request, Mutation: descriptor.Mutation,
			Bundle: cloneMutationBundle(primary), Bundles: cloneMutationBundles(group.Bundles), Group: cloneMutationGroup(group),
			LegacyResult: append(json.RawMessage(nil), primary.LegacyResult...)}, nil
	}
	if descriptor.Mutation == MutationGate {
		caller := event.PubKey.Hex()
		if err := h.authorize(ctx, event, request.Method, params, caller, now.UTC()); err != nil {
			return nil, err
		}
		operation, err := decodeGateOperationParam(params)
		if err != nil {
			return nil, err
		}
		preparer := h.GateMutations
		if preparer == nil {
			return nil, fmt.Errorf("handler does not support gate response preparation")
		}
		bundle, err := preparer.PrepareGateResponse(ctx, GateResponseMutationRequest{CommandID: event.ID.Hex(), CommandSigner: caller,
			Repository: stringParam(params, "repo_addr"), SignedOperation: cloneNostrEvent(*operation)})
		if err != nil {
			return nil, err
		}
		return &PreparedIntent{Command: cloneNostrEvent(*event), Request: request, Mutation: descriptor.Mutation,
			Bundle: cloneMutationBundle(bundle), LegacyResult: append(json.RawMessage(nil), bundle.LegacyResult...)}, nil
	}
	if descriptor.Mutation == MutationTeamPolicy {
		caller := event.PubKey.Hex()
		if err := h.authorize(ctx, event, request.Method, params, caller, now.UTC()); err != nil {
			return nil, err
		}
		if !h.DualWrite.engaged() {
			return nil, fmt.Errorf("team policy mutation requires durable dual-write execution")
		}
		preparer := h.TeamPolicyMutations
		if preparer == nil {
			return nil, fmt.Errorf("handler does not support team policy preparation")
		}
		switch descriptor.Handler {
		case handleOrganizationPublish, handleTeamPublish:
			entityParam := "organization_event"
			expected := protocol.EntityOrganization
			if descriptor.Handler == handleTeamPublish {
				entityParam, expected = "team_event", protocol.EntityTeam
			}
			entityEvent, err := decodeSignedEventParam(params, entityParam)
			if err != nil {
				return nil, err
			}
			if entityEvent.PubKey.Hex() != caller {
				return nil, fmt.Errorf("command signer must equal %s entity signer", expected)
			}
			entityRequest := EntityPublishRequest{
				Repository: stringParam(params, "repo_addr"), ExpectedEventID: stringParam(params, "expected_event_id"),
				SignedEntity: cloneNostrEvent(*entityEvent), CommandID: event.ID.Hex(), CommandSigner: caller,
			}
			var bundle *MutationBundle
			if expected == protocol.EntityOrganization {
				bundle, err = preparer.PrepareOrganizationPublish(ctx, entityRequest)
			} else {
				bundle, err = preparer.PrepareTeamPublish(ctx, entityRequest)
			}
			if err != nil {
				return nil, err
			}
			if bundle == nil || bundle.EntityEvent == nil {
				return nil, fmt.Errorf("method %s did not prepare a team policy publication bundle", request.Method)
			}
			return &PreparedIntent{Command: cloneNostrEvent(*event), Request: request, Mutation: descriptor.Mutation,
				Bundle: cloneMutationBundle(bundle), LegacyResult: append(json.RawMessage(nil), bundle.LegacyResult...)}, nil
		default:
			grantRequest, err := decodeGrantMutationRequest(params, event.ID.Hex(), caller)
			if err != nil {
				return nil, err
			}
			var group *MutationGroup
			switch descriptor.Handler {
			case handleAppInstall:
				// Both halves of the Phase 3 criterion run before anything is
				// prepared: the consent challenge proves a human approved this
				// exact binding, and the scope check proves the installer holds
				// every method the referenced profile admits.
				installation, _, challengeErr := verifyAppInstallChallenge(grantRequest, now)
				if challengeErr != nil {
					return nil, challengeErr
				}
				if scopeErr := h.admitInstallAgainstInstallerAuthority(ctx, grantRequest.Repository, grantRequest.Team, caller, installation, now); scopeErr != nil {
					return nil, scopeErr
				}
				group, err = preparer.PrepareAppInstall(ctx, grantRequest)
			case handleGrantIssue:
				group, err = preparer.PrepareGrantIssue(ctx, grantRequest)
			case handleGrantDelegate:
				group, err = preparer.PrepareGrantDelegate(ctx, grantRequest)
			case handleGrantRevoke:
				group, err = preparer.PrepareGrantRevoke(ctx, grantRequest)
			case handleGrantRotateKey:
				group, err = preparer.PrepareGrantRotateKey(ctx, grantRequest)
			default:
				return nil, fmt.Errorf("method %s has no team policy handler", request.Method)
			}
			if err != nil {
				return nil, err
			}
			if group == nil || len(group.Bundles) == 0 {
				return nil, fmt.Errorf("method %s did not prepare a team policy mutation group", request.Method)
			}
			primary := group.Bundles[len(group.Bundles)-1]
			return &PreparedIntent{Command: cloneNostrEvent(*event), Request: request, Mutation: descriptor.Mutation,
				Bundle: cloneMutationBundle(primary), Bundles: cloneMutationBundles(group.Bundles), Group: cloneMutationGroup(group),
				LegacyResult: append(json.RawMessage(nil), primary.LegacyResult...)}, nil
		}
	}
	if descriptor.Mutation == MutationWorkflowConfiguration {
		caller := event.PubKey.Hex()
		if err := h.authorize(ctx, event, request.Method, params, caller, now.UTC()); err != nil {
			return nil, err
		}
		if !h.DualWrite.engaged() {
			return nil, fmt.Errorf("workflow configuration publication requires durable dual-write execution")
		}
		preparer := h.WorkflowMutations
		if preparer == nil {
			return nil, fmt.Errorf("handler does not support workflow configuration preparation")
		}
		workflowEvent, err := decodeSignedEventParam(params, "workflow_event")
		if err != nil {
			return nil, err
		}
		if workflowEvent.PubKey.Hex() != caller {
			return nil, fmt.Errorf("command signer must equal workflow configuration signer")
		}
		bundle, err := preparer.PrepareWorkflowPublish(ctx, WorkflowEntityPublishRequest{
			Repository: stringParam(params, "repo_addr"), ExpectedEventID: stringParam(params, "expected_event_id"),
			SignedEntity: cloneNostrEvent(*workflowEvent), CommandID: event.ID.Hex(), CommandSigner: caller,
		})
		if err != nil {
			return nil, err
		}
		if bundle == nil || bundle.EntityEvent == nil {
			return nil, fmt.Errorf("method %s did not prepare a workflow configuration bundle", request.Method)
		}
		return &PreparedIntent{Command: cloneNostrEvent(*event), Request: request, Mutation: descriptor.Mutation,
			Bundle: cloneMutationBundle(bundle), LegacyResult: append(json.RawMessage(nil), bundle.LegacyResult...)}, nil
	}
	if descriptor.Mutation == MutationTemplate {
		caller := event.PubKey.Hex()
		if err := h.authorize(ctx, event, request.Method, params, caller, now.UTC()); err != nil {
			return nil, err
		}
		if !h.DualWrite.engaged() {
			return nil, fmt.Errorf("template publication requires durable dual-write execution")
		}
		preparer := h.TemplateMutations
		if preparer == nil {
			return nil, fmt.Errorf("handler does not support template preparation")
		}
		templateEvent, err := decodeSignedEventParam(params, "template_event")
		if err != nil {
			return nil, err
		}
		if templateEvent.PubKey.Hex() != caller {
			return nil, fmt.Errorf("command signer must equal template signer")
		}
		bundle, err := preparer.PrepareTemplatePublish(ctx, TemplateEntityPublishRequest{
			Repository: stringParam(params, "repo_addr"), ExpectedEventID: stringParam(params, "expected_event_id"),
			SignedEntity: cloneNostrEvent(*templateEvent), CommandID: event.ID.Hex(), CommandSigner: caller,
		})
		if err != nil {
			return nil, err
		}
		if bundle == nil || bundle.EntityEvent == nil {
			return nil, fmt.Errorf("method %s did not prepare a template bundle", request.Method)
		}
		return &PreparedIntent{Command: cloneNostrEvent(*event), Request: request, Mutation: descriptor.Mutation,
			Bundle: cloneMutationBundle(bundle), LegacyResult: append(json.RawMessage(nil), bundle.LegacyResult...)}, nil
	}
	if descriptor.Mutation == MutationTriageAccept {
		return h.prepareTriageAcceptIntent(ctx, event, request, descriptor, params, now.UTC())
	}
	if descriptor.Mutation == MutationTriage {
		caller := event.PubKey.Hex()
		if err := h.authorize(ctx, event, request.Method, params, caller, now.UTC()); err != nil {
			return nil, err
		}
		if !h.DualWrite.engaged() {
			return nil, fmt.Errorf("triage publication requires durable dual-write execution")
		}
		preparer := h.TriageMutations
		if preparer == nil {
			return nil, fmt.Errorf("handler does not support triage preparation")
		}
		decisionEvent, err := decodeSignedEventParam(params, "decision_event")
		if err != nil {
			return nil, err
		}
		if decisionEvent.PubKey.Hex() != caller {
			return nil, fmt.Errorf("command signer must equal triage decision signer")
		}
		operation, err := protocol.ValidateOperationEvent(decisionEvent)
		if err != nil {
			return nil, err
		}
		// The method and the signed operation must agree about which decision
		// is being made. Accepting a mismatch would let a grant scoped to
		// `triage/snooze` publish a decline.
		expected, ok := triageOperationForMethod(request.Method)
		if !ok || operation.Op != expected {
			return nil, fmt.Errorf("method %s requires a %s operation, got %s", request.Method, expected, operation.Op)
		}
		bundle, err := preparer.PrepareTriageDecision(ctx, TriageDecisionPublishRequest{
			Repository:             stringParam(params, "repo_addr"),
			ExpectedFrontierDigest: stringParam(params, "expected_frontier_digest"),
			SignedOperation:        cloneNostrEvent(*decisionEvent),
			CommandID:              event.ID.Hex(), CommandSigner: caller, Now: now.UTC(),
		})
		if err != nil {
			return nil, err
		}
		if bundle == nil || len(bundle.Operations) == 0 {
			return nil, fmt.Errorf("method %s did not prepare a triage bundle", request.Method)
		}
		return &PreparedIntent{Command: cloneNostrEvent(*event), Request: request, Mutation: descriptor.Mutation,
			Bundle: cloneMutationBundle(bundle), LegacyResult: append(json.RawMessage(nil), bundle.LegacyResult...)}, nil
	}
	if descriptor.Mutation == MutationProjectHealth {
		caller := event.PubKey.Hex()
		if err := h.authorize(ctx, event, request.Method, params, caller, now.UTC()); err != nil {
			return nil, err
		}
		if !h.DualWrite.engaged() {
			return nil, fmt.Errorf("project health publication requires durable dual-write execution")
		}
		preparer := h.ProjectHealthMutations
		if preparer == nil {
			return nil, fmt.Errorf("handler does not support project health preparation")
		}
		healthEvent, err := decodeSignedEventParam(params, "health_event")
		if err != nil {
			return nil, err
		}
		if healthEvent.PubKey.Hex() != caller {
			return nil, fmt.Errorf("command signer must equal project health signer")
		}
		bundle, err := preparer.PrepareProjectHealthAppend(ctx, ProjectHealthPublishRequest{
			Repository:             stringParam(params, "repo_addr"),
			ExpectedFrontierDigest: stringParam(params, "expected_frontier_digest"),
			SignedOperation:        cloneNostrEvent(*healthEvent),
			CommandID:              event.ID.Hex(), CommandSigner: caller, Now: now.UTC(),
		})
		if err != nil {
			return nil, err
		}
		if bundle == nil || len(bundle.Operations) == 0 {
			return nil, fmt.Errorf("method %s did not prepare a project health bundle", request.Method)
		}
		return &PreparedIntent{Command: cloneNostrEvent(*event), Request: request, Mutation: descriptor.Mutation,
			Bundle: cloneMutationBundle(bundle), LegacyResult: append(json.RawMessage(nil), bundle.LegacyResult...)}, nil
	}
	if descriptor.Mutation == MutationCustomer {
		caller := event.PubKey.Hex()
		if err := h.authorize(ctx, event, request.Method, params, caller, now.UTC()); err != nil {
			return nil, err
		}
		if !h.DualWrite.engaged() {
			return nil, fmt.Errorf("customer publication requires durable dual-write execution")
		}
		preparer := h.CustomerMutations
		if preparer == nil {
			return nil, fmt.Errorf("handler does not support customer preparation")
		}
		customerEvent, err := decodeSignedEventParam(params, "customer_event")
		if err != nil {
			return nil, err
		}
		if customerEvent.PubKey.Hex() != caller {
			return nil, fmt.Errorf("command signer must equal customer signer")
		}
		publish := CustomerEntityPublishRequest{Repository: stringParam(params, "repo_addr"), ExpectedEventID: stringParam(params, "expected_event_id"), SignedEntity: cloneNostrEvent(*customerEvent), CommandID: event.ID.Hex(), CommandSigner: caller}
		var bundle *MutationBundle
		switch request.Method {
		case "customer/create":
			bundle, err = preparer.PrepareCustomerCreate(ctx, publish)
		case "customer/update":
			bundle, err = preparer.PrepareCustomerUpdate(ctx, publish)
		case "customer/archive":
			bundle, err = preparer.PrepareCustomerArchive(ctx, publish)
		case "customer/link-request":
			bundle, err = preparer.PrepareCustomerLinkRequest(ctx, publish)
		case "customer/unlink-request":
			bundle, err = preparer.PrepareCustomerUnlinkRequest(ctx, publish)
		default:
			return nil, fmt.Errorf("method %s has no customer handler", request.Method)
		}
		if err != nil {
			return nil, err
		}
		if bundle == nil || bundle.EntityEvent == nil {
			return nil, fmt.Errorf("method %s did not prepare a customer bundle", request.Method)
		}
		return &PreparedIntent{Command: cloneNostrEvent(*event), Request: request, Mutation: descriptor.Mutation, Bundle: cloneMutationBundle(bundle), LegacyResult: append(json.RawMessage(nil), bundle.LegacyResult...)}, nil
	}
	if descriptor.Mutation == MutationConversation || descriptor.Mutation == MutationConversationOrigins {
		caller := event.PubKey.Hex()
		if err := h.authorize(ctx, event, request.Method, params, caller, now.UTC()); err != nil {
			return nil, err
		}
		if !h.DualWrite.engaged() {
			return nil, fmt.Errorf("conversation publication requires durable dual-write execution")
		}
		preparer := h.ConversationMutations
		if preparer == nil {
			return nil, fmt.Errorf("handler does not support conversation preparation")
		}
		var bundle *MutationBundle
		var err error
		if descriptor.Mutation == MutationConversationOrigins {
			originsEvent, decodeErr := decodeSignedEventParam(params, "origins_event")
			if decodeErr != nil {
				return nil, decodeErr
			}
			bundle, err = preparer.PrepareConversationOriginsSet(ctx, ConversationOriginsPublishRequest{Repository: stringParam(params, "repo_addr"), ExpectedEventID: stringParam(params, "expected_event_id"), SignedEntity: cloneNostrEvent(*originsEvent), CommandID: event.ID.Hex(), CommandSigner: caller})
		} else {
			conversationEvent, decodeErr := decodeSignedEventParam(params, "conversation_event")
			if decodeErr != nil {
				return nil, decodeErr
			}
			publish := ConversationMutationRequest{Repository: stringParam(params, "repo_addr"), ExpectedFrontierDigest: stringParam(params, "expected_frontier_digest"), SignedOperation: cloneNostrEvent(*conversationEvent), CommandID: event.ID.Hex(), CommandSigner: caller}
			if request.Method == "conversation/link" {
				bundle, err = preparer.PrepareConversationLink(ctx, publish)
			} else if request.Method == "conversation/unlink" {
				bundle, err = preparer.PrepareConversationUnlink(ctx, publish)
			} else {
				return nil, fmt.Errorf("method %s has no conversation handler", request.Method)
			}
		}
		if err != nil {
			return nil, err
		}
		if bundle == nil || (bundle.EntityEvent == nil && len(bundle.Operations) == 0) {
			return nil, fmt.Errorf("method %s did not prepare a conversation bundle", request.Method)
		}
		return &PreparedIntent{Command: cloneNostrEvent(*event), Request: request, Mutation: descriptor.Mutation, Bundle: cloneMutationBundle(bundle), LegacyResult: append(json.RawMessage(nil), bundle.LegacyResult...)}, nil
	}
	if descriptor.Mutation == MutationSLAPolicy {
		caller := event.PubKey.Hex()
		if err := h.authorize(ctx, event, request.Method, params, caller, now.UTC()); err != nil {
			return nil, err
		}
		if !h.DualWrite.engaged() {
			return nil, fmt.Errorf("sla policy publication requires durable dual-write execution")
		}
		preparer := h.SLAPolicyMutations
		if preparer == nil {
			return nil, fmt.Errorf("handler does not support sla policy preparation")
		}
		entityEvent, decodeErr := decodeSignedEventParam(params, "sla_policy_event")
		if decodeErr != nil {
			return nil, decodeErr
		}
		bundle, err := preparer.PrepareSLAPolicySet(ctx, SLAPolicyPublishRequest{Repository: stringParam(params, "repo_addr"), ExpectedEventID: stringParam(params, "expected_event_id"), SignedEntity: cloneNostrEvent(*entityEvent), CommandID: event.ID.Hex(), CommandSigner: caller})
		if err != nil {
			return nil, err
		}
		if bundle == nil || bundle.EntityEvent == nil {
			return nil, fmt.Errorf("method %s did not prepare an sla policy bundle", request.Method)
		}
		return &PreparedIntent{Command: cloneNostrEvent(*event), Request: request, Mutation: descriptor.Mutation, Bundle: cloneMutationBundle(bundle), LegacyResult: append(json.RawMessage(nil), bundle.LegacyResult...)}, nil
	}
	if descriptor.Mutation == MutationAbuseBudget {
		caller := event.PubKey.Hex()
		if err := h.authorize(ctx, event, request.Method, params, caller, now.UTC()); err != nil {
			return nil, err
		}
		if !h.DualWrite.engaged() {
			return nil, fmt.Errorf("abuse budget publication requires durable dual-write execution")
		}
		preparer := h.AbuseBudgetMutations
		if preparer == nil {
			return nil, fmt.Errorf("handler does not support abuse budget preparation")
		}
		entityEvent, decodeErr := decodeSignedEventParam(params, "abuse_budget_event")
		if decodeErr != nil {
			return nil, decodeErr
		}
		bundle, err := preparer.PrepareAbuseBudgetSet(ctx, AbuseBudgetPublishRequest{Repository: stringParam(params, "repo_addr"), ExpectedEventID: stringParam(params, "expected_event_id"), SignedEntity: cloneNostrEvent(*entityEvent), CommandID: event.ID.Hex(), CommandSigner: caller})
		if err != nil {
			return nil, err
		}
		if bundle == nil || bundle.EntityEvent == nil {
			return nil, fmt.Errorf("method %s did not prepare an abuse budget bundle", request.Method)
		}
		return &PreparedIntent{Command: cloneNostrEvent(*event), Request: request, Mutation: descriptor.Mutation, Bundle: cloneMutationBundle(bundle), LegacyResult: append(json.RawMessage(nil), bundle.LegacyResult...)}, nil
	}
	if descriptor.Mutation == MutationRetentionPolicy {
		caller := event.PubKey.Hex()
		if err := h.authorize(ctx, event, request.Method, params, caller, now.UTC()); err != nil {
			return nil, err
		}
		if !h.DualWrite.engaged() {
			return nil, fmt.Errorf("retention policy publication requires durable dual-write execution")
		}
		preparer := h.RetentionMutations
		if preparer == nil {
			return nil, fmt.Errorf("handler does not support retention preparation")
		}
		entityEvent, decodeErr := decodeSignedEventParam(params, "retention_policy_event")
		if decodeErr != nil {
			return nil, decodeErr
		}
		bundle, err := preparer.PrepareRetentionPolicySet(ctx, RetentionPolicyPublishRequest{Repository: stringParam(params, "repo_addr"), ExpectedEventID: stringParam(params, "expected_event_id"), SignedEntity: cloneNostrEvent(*entityEvent), CommandID: event.ID.Hex(), CommandSigner: caller})
		if err != nil {
			return nil, err
		}
		if bundle == nil || bundle.EntityEvent == nil {
			return nil, fmt.Errorf("method %s did not prepare a retention policy bundle", request.Method)
		}
		return &PreparedIntent{Command: cloneNostrEvent(*event), Request: request, Mutation: descriptor.Mutation, Bundle: cloneMutationBundle(bundle), LegacyResult: append(json.RawMessage(nil), bundle.LegacyResult...)}, nil
	}
	if descriptor.Mutation == MutationCompaction {
		caller := event.PubKey.Hex()
		if err := h.authorize(ctx, event, request.Method, params, caller, now.UTC()); err != nil {
			return nil, err
		}
		if !h.DualWrite.engaged() {
			return nil, fmt.Errorf("compaction record publication requires durable dual-write execution")
		}
		preparer := h.RetentionMutations
		if preparer == nil {
			return nil, fmt.Errorf("handler does not support retention preparation")
		}
		operationEvent, decodeErr := decodeSignedEventParam(params, "compaction_event")
		if decodeErr != nil {
			return nil, decodeErr
		}
		bundle, err := preparer.PrepareCompactionRecord(ctx, CompactionRecordPublishRequest{Repository: stringParam(params, "repo_addr"), ExpectedFrontierDigest: stringParam(params, "expected_frontier_digest"), SignedOperation: cloneNostrEvent(*operationEvent), CommandID: event.ID.Hex(), CommandSigner: caller})
		if err != nil {
			return nil, err
		}
		if bundle == nil || len(bundle.Operations) == 0 {
			return nil, fmt.Errorf("method %s did not prepare a compaction bundle", request.Method)
		}
		return &PreparedIntent{Command: cloneNostrEvent(*event), Request: request, Mutation: descriptor.Mutation, Bundle: cloneMutationBundle(bundle), LegacyResult: append(json.RawMessage(nil), bundle.LegacyResult...)}, nil
	}
	if descriptor.Mutation == MutationIdentityAuthority || descriptor.Mutation == MutationIdentityBinding {
		caller := event.PubKey.Hex()
		// Normal signed-grant authorization remains mandatory; the preparer then
		// narrows the caller to the owner or configured identity authority.
		// Neither step consults a binding projection.
		if err := h.authorize(ctx, event, request.Method, params, caller, now.UTC()); err != nil {
			return nil, err
		}
		if !h.DualWrite.engaged() {
			return nil, fmt.Errorf("identity publication requires durable dual-write execution")
		}
		preparer := h.IdentityMutations
		if preparer == nil {
			return nil, fmt.Errorf("handler does not support identity preparation")
		}
		param := "identity_binding_event"
		if descriptor.Mutation == MutationIdentityAuthority {
			param = "identity_authority_event"
		}
		entityEvent, decodeErr := decodeSignedEventParam(params, param)
		if decodeErr != nil {
			return nil, decodeErr
		}
		publish := IdentityPublishRequest{Repository: stringParam(params, "repo_addr"), ExpectedEventID: stringParam(params, "expected_event_id"), SignedEntity: cloneNostrEvent(*entityEvent), CommandID: event.ID.Hex(), CommandSigner: caller}
		var bundle *MutationBundle
		var err error
		if descriptor.Mutation == MutationIdentityAuthority {
			bundle, err = preparer.PrepareIdentityAuthoritySet(ctx, publish)
		} else {
			bundle, err = preparer.PrepareIdentityBinding(ctx, publish)
		}
		if err != nil {
			return nil, err
		}
		if bundle == nil || bundle.EntityEvent == nil {
			return nil, fmt.Errorf("method %s did not prepare an identity bundle", request.Method)
		}
		return &PreparedIntent{Command: cloneNostrEvent(*event), Request: request, Mutation: descriptor.Mutation, Bundle: cloneMutationBundle(bundle), LegacyResult: append(json.RawMessage(nil), bundle.LegacyResult...)}, nil
	}
	if descriptor.Mutation == MutationRoutingRules {
		caller := event.PubKey.Hex()
		if err := h.authorize(ctx, event, request.Method, params, caller, now.UTC()); err != nil {
			return nil, err
		}
		if !h.DualWrite.engaged() {
			return nil, fmt.Errorf("routing rules publication requires durable dual-write execution")
		}
		preparer := h.RoutingRulesMutations
		if preparer == nil {
			return nil, fmt.Errorf("handler does not support routing rules preparation")
		}
		entityEvent, decodeErr := decodeSignedEventParam(params, "routing_rules_event")
		if decodeErr != nil {
			return nil, decodeErr
		}
		bundle, err := preparer.PrepareRoutingRulesSet(ctx, RoutingRulesPublishRequest{Repository: stringParam(params, "repo_addr"), ExpectedEventID: stringParam(params, "expected_event_id"), SignedEntity: cloneNostrEvent(*entityEvent), CommandID: event.ID.Hex(), CommandSigner: caller})
		if err != nil {
			return nil, err
		}
		if bundle == nil || bundle.EntityEvent == nil {
			return nil, fmt.Errorf("method %s did not prepare a routing rules bundle", request.Method)
		}
		return &PreparedIntent{Command: cloneNostrEvent(*event), Request: request, Mutation: descriptor.Mutation, Bundle: cloneMutationBundle(bundle), LegacyResult: append(json.RawMessage(nil), bundle.LegacyResult...)}, nil
	}
	if descriptor.Mutation == MutationProject {
		caller := event.PubKey.Hex()
		if err := h.authorize(ctx, event, request.Method, params, caller, now.UTC()); err != nil {
			return nil, err
		}
		if !h.DualWrite.engaged() {
			return nil, fmt.Errorf("project publication requires durable dual-write execution")
		}
		preparer := h.ProjectMutations
		if preparer == nil {
			return nil, fmt.Errorf("handler does not support project preparation")
		}
		projectEvent, err := decodeSignedEventParam(params, "project_event")
		if err != nil {
			return nil, err
		}
		if projectEvent.PubKey.Hex() != caller {
			return nil, fmt.Errorf("command signer must equal project signer")
		}
		projectRequest := ProjectEntityPublishRequest{
			Repository: stringParam(params, "repo_addr"), ExpectedEventID: stringParam(params, "expected_event_id"),
			SignedEntity: cloneNostrEvent(*projectEvent), CommandID: event.ID.Hex(), CommandSigner: caller,
		}
		var bundle *MutationBundle
		// The command chooses the preparation, not the payload: an update that
		// happens to set archived_at is still an update, and archiving must be
		// asked for by name so the owner-only narrowing applies to it.
		switch request.Method {
		case "project/create", "initiative/create":
			bundle, err = preparer.PrepareProjectCreate(ctx, projectRequest)
		case "project/update", "initiative/update":
			bundle, err = preparer.PrepareProjectUpdate(ctx, projectRequest)
		case "project/archive":
			bundle, err = preparer.PrepareProjectArchive(ctx, projectRequest)
		default:
			return nil, fmt.Errorf("method %s has no project handler", request.Method)
		}
		if err != nil {
			return nil, err
		}
		if bundle == nil || bundle.EntityEvent == nil {
			return nil, fmt.Errorf("method %s did not prepare a project bundle", request.Method)
		}
		return &PreparedIntent{Command: cloneNostrEvent(*event), Request: request, Mutation: descriptor.Mutation,
			Bundle: cloneMutationBundle(bundle), LegacyResult: append(json.RawMessage(nil), bundle.LegacyResult...)}, nil
	}
	if descriptor.Mutation == MutationCycle {
		caller := event.PubKey.Hex()
		if err := h.authorize(ctx, event, request.Method, params, caller, now.UTC()); err != nil {
			return nil, err
		}
		if !h.DualWrite.engaged() {
			return nil, fmt.Errorf("cycle publication requires durable dual-write execution")
		}
		preparer := h.CycleMutations
		if preparer == nil {
			return nil, fmt.Errorf("handler does not support cycle preparation")
		}
		cycleEvent, err := decodeSignedEventParam(params, "cycle_event")
		if err != nil {
			return nil, err
		}
		if cycleEvent.PubKey.Hex() != caller {
			return nil, fmt.Errorf("command signer must equal cycle signer")
		}
		cycleRequest := CycleEntityPublishRequest{
			Repository: stringParam(params, "repo_addr"), ExpectedEventID: stringParam(params, "expected_event_id"),
			SignedEntity: cloneNostrEvent(*cycleEvent), CommandID: event.ID.Hex(), CommandSigner: caller,
		}
		var bundle *MutationBundle
		// The command chooses the preparation, not the payload: the signed action
		// is checked against the command it arrived under, so an update cannot be
		// published with create authority or the other way round.
		switch request.Method {
		case "cycle/create":
			bundle, err = preparer.PrepareCycleCreate(ctx, cycleRequest)
		case "cycle/update":
			bundle, err = preparer.PrepareCycleUpdate(ctx, cycleRequest)
		case "cycle/close":
			if h.CycleClose == nil {
				return nil, fmt.Errorf("cycle close evidence is unavailable")
			}
			bundle, err = h.CycleClose.PrepareClose(ctx, CycleClosePublishRequest{
				Repository: cycleRequest.Repository, ExpectedEventID: cycleRequest.ExpectedEventID,
				SignedEntity: cycleRequest.SignedEntity, CommandID: cycleRequest.CommandID,
				CommandSigner: cycleRequest.CommandSigner, At: now.UTC(),
			})
		default:
			return nil, fmt.Errorf("method %s has no cycle handler", request.Method)
		}
		if err != nil {
			return nil, err
		}
		if bundle == nil || bundle.EntityEvent == nil {
			return nil, fmt.Errorf("method %s did not prepare a cycle bundle", request.Method)
		}
		return &PreparedIntent{Command: cloneNostrEvent(*event), Request: request, Mutation: descriptor.Mutation,
			Bundle: cloneMutationBundle(bundle), LegacyResult: append(json.RawMessage(nil), bundle.LegacyResult...)}, nil
	}
	if descriptor.Mutation == MutationSavedView {
		caller := event.PubKey.Hex()
		if err := h.authorize(ctx, event, request.Method, params, caller, now.UTC()); err != nil {
			return nil, err
		}
		if !h.DualWrite.engaged() {
			return nil, fmt.Errorf("saved view publication requires durable dual-write execution")
		}
		preparer := h.SavedViewMutations
		if preparer == nil {
			return nil, fmt.Errorf("handler does not support saved view preparation")
		}
		viewEvent, err := decodeSignedEventParam(params, "view_event")
		if err != nil {
			return nil, err
		}
		if viewEvent.PubKey.Hex() != caller {
			return nil, fmt.Errorf("command signer must equal saved view signer")
		}
		viewRequest := SavedViewEntityPublishRequest{
			Repository: stringParam(params, "repo_addr"), ExpectedEventID: stringParam(params, "expected_event_id"),
			SignedEntity: cloneNostrEvent(*viewEvent), CommandID: event.ID.Hex(), CommandSigner: caller,
		}
		var bundle *MutationBundle
		// The command chooses the preparation, not the payload: the signed action
		// is checked against the command it arrived under, so a share cannot be
		// published with create authority or the other way round.
		switch request.Method {
		case "view/create":
			bundle, err = preparer.PrepareSavedViewCreate(ctx, viewRequest)
		case "view/share":
			bundle, err = preparer.PrepareSavedViewShare(ctx, viewRequest)
		case "view/update":
			bundle, err = preparer.PrepareSavedViewUpdate(ctx, viewRequest)
		case "view/delete":
			bundle, err = preparer.PrepareSavedViewDelete(ctx, viewRequest)
		default:
			return nil, fmt.Errorf("method %s has no saved view handler", request.Method)
		}
		if err != nil {
			return nil, err
		}
		if bundle == nil || bundle.EntityEvent == nil {
			return nil, fmt.Errorf("method %s did not prepare a saved view bundle", request.Method)
		}
		return &PreparedIntent{Command: cloneNostrEvent(*event), Request: request, Mutation: descriptor.Mutation,
			Bundle: cloneMutationBundle(bundle), LegacyResult: append(json.RawMessage(nil), bundle.LegacyResult...)}, nil
	}
	if descriptor.Mutation == MutationDashboard {
		caller := event.PubKey.Hex()
		if err := h.authorize(ctx, event, request.Method, params, caller, now.UTC()); err != nil {
			return nil, err
		}
		if !h.DualWrite.engaged() {
			return nil, fmt.Errorf("dashboard publication requires durable dual-write execution")
		}
		preparer := h.DashboardMutations
		if preparer == nil {
			return nil, fmt.Errorf("handler does not support dashboard preparation")
		}
		dashboardEvent, err := decodeSignedEventParam(params, "dashboard_event")
		if err != nil {
			return nil, err
		}
		if dashboardEvent.PubKey.Hex() != caller {
			return nil, fmt.Errorf("command signer must equal dashboard signer")
		}
		dashboardRequest := DashboardEntityPublishRequest{
			Repository: stringParam(params, "repo_addr"), ExpectedEventID: stringParam(params, "expected_event_id"),
			SignedEntity: cloneNostrEvent(*dashboardEvent), CommandID: event.ID.Hex(), CommandSigner: caller,
		}
		var bundle *MutationBundle
		// The command chooses the preparation, not the payload: the signed
		// action is checked against the command it arrived under.
		switch request.Method {
		case "dashboard/create":
			bundle, err = preparer.PrepareDashboardCreate(ctx, dashboardRequest)
		case "dashboard/update":
			bundle, err = preparer.PrepareDashboardUpdate(ctx, dashboardRequest)
		case "dashboard/delete":
			bundle, err = preparer.PrepareDashboardDelete(ctx, dashboardRequest)
		default:
			return nil, fmt.Errorf("method %s has no dashboard handler", request.Method)
		}
		if err != nil {
			return nil, err
		}
		if bundle == nil || bundle.EntityEvent == nil {
			return nil, fmt.Errorf("method %s did not prepare a dashboard bundle", request.Method)
		}
		return &PreparedIntent{Command: cloneNostrEvent(*event), Request: request, Mutation: descriptor.Mutation,
			Bundle: cloneMutationBundle(bundle), LegacyResult: append(json.RawMessage(nil), bundle.LegacyResult...)}, nil
	}
	if descriptor.Mutation == MutationAppRegistration {
		caller := event.PubKey.Hex()
		if err := h.authorize(ctx, event, request.Method, params, caller, now.UTC()); err != nil {
			return nil, err
		}
		if !h.DualWrite.engaged() {
			return nil, fmt.Errorf("app registration publication requires durable dual-write execution")
		}
		preparer := h.AppRegistrationMutations
		if preparer == nil {
			return nil, fmt.Errorf("handler does not support app registration preparation")
		}
		appEvent, err := decodeSignedEventParam(params, "app_event")
		if err != nil {
			return nil, err
		}
		if appEvent.PubKey.Hex() != caller {
			return nil, fmt.Errorf("command signer must equal app registration signer")
		}
		appRequest := AppRegistrationPublishRequest{
			Repository: stringParam(params, "repo_addr"), ExpectedEventID: stringParam(params, "expected_event_id"),
			SignedEntity: cloneNostrEvent(*appEvent), CommandID: event.ID.Hex(), CommandSigner: caller,
		}
		var bundle *MutationBundle
		// The command chooses the preparation, not the payload: the signed
		// action is checked against the command it arrived under.
		switch request.Method {
		case "app/register":
			bundle, err = preparer.PrepareAppRegister(ctx, appRequest)
		case "app/update":
			bundle, err = preparer.PrepareAppUpdate(ctx, appRequest)
		case "app/revoke":
			bundle, err = preparer.PrepareAppRevoke(ctx, appRequest)
		default:
			return nil, fmt.Errorf("method %s has no app registration handler", request.Method)
		}
		if err != nil {
			return nil, err
		}
		if bundle == nil || bundle.EntityEvent == nil {
			return nil, fmt.Errorf("method %s did not prepare an app registration bundle", request.Method)
		}
		return &PreparedIntent{Command: cloneNostrEvent(*event), Request: request, Mutation: descriptor.Mutation,
			Bundle: cloneMutationBundle(bundle), LegacyResult: append(json.RawMessage(nil), bundle.LegacyResult...)}, nil
	}
	if descriptor.Mutation == MutationViewIntent {
		caller := event.PubKey.Hex()
		if err := h.authorize(ctx, event, request.Method, params, caller, now.UTC()); err != nil {
			return nil, err
		}
		if !h.DualWrite.engaged() {
			return nil, fmt.Errorf("view intent publication requires durable dual-write execution")
		}
		preparer := h.ViewIntentMutations
		if preparer == nil {
			return nil, fmt.Errorf("handler does not support view intent preparation")
		}
		intentEvent, err := decodeSignedEventParam(params, "intent_event")
		if err != nil {
			return nil, err
		}
		if intentEvent.PubKey.Hex() != caller {
			return nil, fmt.Errorf("command signer must equal view intent signer")
		}
		bundle, err := preparer.PrepareViewUserIntent(ctx, ViewUserIntentPublishRequest{
			Repository: stringParam(params, "repo_addr"), ExpectedEventID: stringParam(params, "expected_event_id"),
			SignedEntity: cloneNostrEvent(*intentEvent), CommandID: event.ID.Hex(), CommandSigner: caller,
		})
		if err != nil {
			return nil, err
		}
		if bundle == nil || bundle.EntityEvent == nil {
			return nil, fmt.Errorf("method %s did not prepare a view intent bundle", request.Method)
		}
		return &PreparedIntent{Command: cloneNostrEvent(*event), Request: request, Mutation: descriptor.Mutation,
			Bundle: cloneMutationBundle(bundle), LegacyResult: append(json.RawMessage(nil), bundle.LegacyResult...)}, nil
	}
	if descriptor.Mutation == MutationNotificationPreferences || descriptor.Mutation == MutationInboxState {
		caller := event.PubKey.Hex()
		if err := h.authorize(ctx, event, request.Method, params, caller, now.UTC()); err != nil {
			return nil, err
		}
		if !h.DualWrite.engaged() {
			return nil, fmt.Errorf("notification state publication requires durable dual-write execution")
		}
		preparer := h.NotificationStateMutations
		if preparer == nil {
			return nil, fmt.Errorf("handler does not support notification state preparation")
		}
		parameter := "preference_event"
		if descriptor.Mutation == MutationInboxState {
			parameter = "inbox_event"
		}
		stateEvent, err := decodeSignedEventParam(params, parameter)
		if err != nil {
			return nil, err
		}
		if stateEvent.PubKey.Hex() != caller {
			return nil, fmt.Errorf("command signer must equal notification state signer")
		}
		repository, expected := stringParam(params, "repo_addr"), stringParam(params, "expected_event_id")
		var bundle *MutationBundle
		if descriptor.Mutation == MutationNotificationPreferences {
			bundle, err = preparer.PrepareNotificationPreferences(ctx, NotificationPreferencesPublishRequest{
				Repository: repository, ExpectedEventID: expected,
				SignedEntity: cloneNostrEvent(*stateEvent), CommandID: event.ID.Hex(), CommandSigner: caller,
			})
		} else {
			bundle, err = preparer.PrepareInboxState(ctx, InboxStatePublishRequest{
				Repository: repository, ExpectedEventID: expected,
				SignedEntity: cloneNostrEvent(*stateEvent), CommandID: event.ID.Hex(), CommandSigner: caller,
			})
		}
		if err != nil {
			return nil, err
		}
		if bundle == nil || bundle.EntityEvent == nil {
			return nil, fmt.Errorf("method %s did not prepare a notification state bundle", request.Method)
		}
		return &PreparedIntent{Command: cloneNostrEvent(*event), Request: request, Mutation: descriptor.Mutation,
			Bundle: cloneMutationBundle(bundle), LegacyResult: append(json.RawMessage(nil), bundle.LegacyResult...)}, nil
	}
	if descriptor.Mutation == MutationNotificationDelivery {
		caller := event.PubKey.Hex()
		if err := h.authorize(ctx, event, request.Method, params, caller, now.UTC()); err != nil {
			return nil, err
		}
		if !h.DualWrite.engaged() {
			return nil, fmt.Errorf("notification delivery requires durable dual-write execution")
		}
		preparer := h.NotificationDeliveries
		if preparer == nil {
			return nil, fmt.Errorf("handler does not support notification delivery preparation")
		}
		inner, err := decodeSignedEventParam(params, "delivery_event")
		if err != nil {
			return nil, err
		}
		wrap, err := decodeSignedEventParam(params, "gift_wrap")
		if err != nil {
			return nil, err
		}
		bundle, err := preparer.PrepareNotificationDelivery(ctx, NotificationDeliveryPublishRequest{
			Repository: stringParam(params, "repo_addr"), SignedInner: cloneNostrEvent(*inner),
			GiftWrap: cloneNostrEvent(*wrap), CommandID: event.ID.Hex(), CommandSigner: caller,
		})
		if err != nil {
			return nil, err
		}
		if bundle == nil || bundle.EntityEvent == nil {
			return nil, fmt.Errorf("method %s did not prepare a notification delivery bundle", request.Method)
		}
		return &PreparedIntent{Command: cloneNostrEvent(*event), Request: request, Mutation: descriptor.Mutation,
			Bundle: cloneMutationBundle(bundle), LegacyResult: append(json.RawMessage(nil), bundle.LegacyResult...)}, nil
	}
	if descriptor.Mutation == MutationCycleRollover {
		caller := event.PubKey.Hex()
		if err := h.authorize(ctx, event, request.Method, params, caller, now.UTC()); err != nil {
			return nil, err
		}
		if !h.DualWrite.engaged() {
			return nil, fmt.Errorf("cycle rollover requires durable dual-write execution")
		}
		if h.CycleRollover == nil {
			return nil, fmt.Errorf("cycle rollover evidence is unavailable")
		}
		successorEvent, err := decodeSignedEventParam(params, "successor_event")
		if err != nil {
			return nil, err
		}
		closeEvent, err := decodeSignedEventParam(params, "close_event")
		if err != nil {
			return nil, err
		}
		if successorEvent.PubKey.Hex() != caller || closeEvent.PubKey.Hex() != caller {
			return nil, fmt.Errorf("command signer must equal both cycle signers")
		}
		policy := PolicyReference{}
		if h.DualWrite != nil {
			policy = h.DualWrite.PolicyReferences[stringParam(params, "repo_addr")]
		}
		group, err := h.CycleRollover.PrepareRollover(ctx, CycleRolloverRequest{
			Repository: stringParam(params, "repo_addr"), ExpectedEventID: stringParam(params, "expected_event_id"),
			SuccessorEntity: cloneNostrEvent(*successorEvent), ClosingEntity: cloneNostrEvent(*closeEvent),
			CommandID: event.ID.Hex(), CommandSigner: caller, Policy: policy, At: now.UTC(),
		})
		if err != nil {
			return nil, err
		}
		primary := group.Bundles[len(group.Bundles)-1]
		return &PreparedIntent{Command: cloneNostrEvent(*event), Request: request, Mutation: descriptor.Mutation,
			Bundle: cloneMutationBundle(primary), Bundles: cloneMutationBundles(group.Bundles),
			Group: cloneMutationGroup(group), LegacyResult: append(json.RawMessage(nil), primary.LegacyResult...)}, nil
	}
	if descriptor.Mutation == MutationFormula {
		caller := event.PubKey.Hex()
		if err := h.authorize(ctx, event, request.Method, params, caller, now.UTC()); err != nil {
			return nil, err
		}
		formulaEvent, entity, formula, err := decodeFormulaEntityParam(params)
		if err != nil {
			return nil, err
		}
		if formulaEvent.PubKey.Hex() != caller {
			return nil, fmt.Errorf("command signer must equal formula entity signer")
		}
		preparer := h.FormulaMutations
		if preparer == nil {
			return nil, fmt.Errorf("handler does not support formula publication preparation")
		}
		bundle, err := preparer.PrepareFormulaPublish(ctx, FormulaPublishRequest{Repository: entity.Scope, ExpectedEventID: stringParam(params, "expected_event_id"), SignedEntity: cloneNostrEvent(*formulaEvent), CommandID: event.ID.Hex(), CommandSigner: caller})
		if err != nil {
			return nil, err
		}
		if bundle == nil || bundle.EntityEvent == nil || bundle.ResultFormula == nil {
			return nil, fmt.Errorf("method %s did not prepare a formula publication bundle", request.Method)
		}
		result := map[string]any{"formula_id": formula.FormulaID, "formula_revision": formula.Revision, "formula_event_id": formulaEvent.ID.Hex()}
		legacyJSON, err := json.Marshal(result)
		if err != nil {
			return nil, err
		}
		bundle.LegacyResult = append(json.RawMessage(nil), legacyJSON...)
		return &PreparedIntent{Command: cloneNostrEvent(*event), Request: request, Mutation: descriptor.Mutation, Bundle: cloneMutationBundle(bundle), LegacyResult: append(json.RawMessage(nil), legacyJSON...)}, nil
	}
	if descriptor.Mutation == MutationMemory {
		caller := event.PubKey.Hex()
		if err := h.authorize(ctx, event, request.Method, params, caller, now.UTC()); err != nil {
			return nil, err
		}
		operationEvent, operation, _, err := decodeMemoryOperationParam(params)
		if err != nil {
			return nil, err
		}
		preparer := h.MemoryMutations
		if preparer == nil {
			return nil, fmt.Errorf("handler does not support memory mutation preparation")
		}
		policy := PolicyReference{}
		if h.DualWrite != nil {
			policy = h.DualWrite.PolicyReferences[operation.Repository]
		}
		bundle, err := preparer.PrepareMemoryMutation(ctx, MemoryMutationRequest{
			CommandID: event.ID.Hex(), CommandSigner: caller, Repository: operation.Repository,
			SignedOperation: cloneNostrEvent(*operationEvent), Policy: policy,
		})
		if err != nil {
			return nil, err
		}
		if bundle == nil || bundle.ResultMemory == nil {
			return nil, fmt.Errorf("method %s did not prepare a memory mutation bundle", request.Method)
		}
		result := memoryMutationResult(bundle)
		legacyJSON, err := json.Marshal(result)
		if err != nil {
			return nil, err
		}
		bundle.LegacyResult = append(json.RawMessage(nil), legacyJSON...)
		return &PreparedIntent{Command: cloneNostrEvent(*event), Request: request, Mutation: descriptor.Mutation,
			Bundle: cloneMutationBundle(bundle), LegacyResult: append(json.RawMessage(nil), legacyJSON...)}, nil
	}
	if descriptor.Mutation == MutationComment {
		preparer, ok := h.Ledger.(CommentPreparingLedger)
		if !ok {
			return nil, fmt.Errorf("handler ledger does not support comment mutation preparation")
		}
		repository, _, err := h.resolveAuthorizationRepo(ctx, request.Method, params)
		if err != nil {
			return nil, err
		}
		policy := PolicyReference{}
		if h.DualWrite != nil {
			policy = h.DualWrite.PolicyReferences[repository]
		}
		actor := h.requestWorkflowActor(ctx, event, request.Method, params, event.PubKey.Hex(), now.UTC())
		adapter := &commentPreparationLedger{
			Ledger: h.Ledger, preparer: preparer, ctx: ctx,
			request: CommentMutationRequest{CommandID: event.ID.Hex(), Repository: repository, At: now.UTC(), Policy: policy, GrantReference: actor.GrantReference},
		}
		preparedHandler := *h
		preparedHandler.Ledger = adapter
		result, err := preparedHandler.dispatch(ctx, event, request.Method, request.Params, event.PubKey.Hex(), now.UTC())
		if err != nil {
			return nil, err
		}
		if adapter.bundle == nil {
			return nil, fmt.Errorf("method %s did not prepare a comment mutation bundle", request.Method)
		}
		legacyJSON, err := json.Marshal(result)
		if err != nil {
			return nil, fmt.Errorf("encode comment handler result: %w", err)
		}
		adapter.bundle.LegacyResult = append(json.RawMessage(nil), legacyJSON...)
		return &PreparedIntent{
			Command: cloneNostrEvent(*event), Request: request, Mutation: descriptor.Mutation,
			Bundle: cloneMutationBundle(adapter.bundle), LegacyResult: append(json.RawMessage(nil), legacyJSON...),
		}, nil
	}
	preparer, ok := h.Ledger.(PreparingLedger)
	if !ok {
		return nil, fmt.Errorf("handler ledger does not support mutation preparation")
	}
	repository, _, err := h.resolveAuthorizationRepo(ctx, request.Method, params)
	if err != nil {
		return nil, err
	}
	policy := PolicyReference{}
	if h.DualWrite != nil {
		policy = h.DualWrite.PolicyReferences[repository]
	}
	adapter := &preparationLedger{PreparingLedger: preparer, ctx: ctx}
	actor := h.requestWorkflowActor(ctx, event, request.Method, params, event.PubKey.Hex(), now.UTC())
	adapter.taskRequest = TaskMutationRequest{
		CommandID: event.ID.Hex(), Repository: repository, TaskID: stringParam(params, "task_id"),
		At: now.UTC(), Policy: policy, DeleteReason: "task/delete", ExplicitDependencyDelta: explicitDependencyDelta,
		// The optional strict-V3 base travels with the request. It is empty for
		// every caller that does not send it, and an empty value is not checked.
		ExpectedFrontierDigest: stringParam(params, "expected_frontier_digest"),
		// The authority the request already proved travels with it. Workflow
		// enforcement intersects configured actor requirements with this; it
		// never resolves authority a second time, so the two can never disagree.
		Actor: actor, GrantReference: actor.GrantReference,
	}
	adapter.queueRequest = QueueMutationRequest{
		CommandID: event.ID.Hex(), Repository: repository, Queue: queueName(stringParam(params, "queue")), At: now.UTC(),
	}
	preparedHandler := *h
	preparedHandler.Ledger = adapter
	result, err := preparedHandler.dispatch(ctx, event, request.Method, request.Params, event.PubKey.Hex(), now.UTC())
	if err != nil {
		return nil, err
	}
	if adapter.bundle == nil {
		return nil, fmt.Errorf("method %s did not prepare a mutation bundle", request.Method)
	}
	legacyJSON, err := json.Marshal(result)
	if err != nil {
		return nil, fmt.Errorf("encode legacy handler result: %w", err)
	}
	adapter.bundle.LegacyResult = append(json.RawMessage(nil), legacyJSON...)
	return &PreparedIntent{
		Command: cloneNostrEvent(*event), Request: request, Mutation: descriptor.Mutation,
		Bundle: cloneMutationBundle(adapter.bundle), LegacyResult: append(json.RawMessage(nil), legacyJSON...),
	}, nil
}

func memoryMutationResult(bundle *MutationBundle) map[string]any {
	if bundle == nil || bundle.ResultMemory == nil {
		return map[string]any{}
	}
	result := bundle.ResultMemory
	return map[string]any{
		"memory_id": result.MemoryID, "key": result.Key, "current_operation_id": result.WinnerEventID,
		"snapshot_event_id": eventID(bundle.EntityEvent), "projection_digest": bundle.ExpectedSnapshotDigest, "deleted": result.Deleted,
	}
}

// ResponseFor constructs an ACK solely from the durable receipt. Existing V2
// result fields are preserved and V3 proof metadata is additive.
func (h *Handler) ResponseFor(prepared *PreparedIntent, receipt *MutationReceipt, now time.Time) (*gonostr.Event, error) {
	if prepared == nil || receipt == nil {
		return nil, fmt.Errorf("prepared intent and mutation receipt are required")
	}
	var result any
	if len(receipt.ResultJSON) > 0 {
		if err := json.Unmarshal(receipt.ResultJSON, &result); err != nil {
			return nil, fmt.Errorf("decode durable mutation result: %w", err)
		}
	}
	if object, ok := result.(map[string]any); ok && receipt.ProjectionEventID != "" {
		if (prepared.Mutation == MutationTask || prepared.Mutation == MutationComment) && prepared.Bundle != nil && prepared.Bundle.ResultCheckpoint.Task.ID != "" {
			// The bundle is journaled before publication and restored on restart;
			// task_v3 therefore comes from durable completed state, not handler memory.
			object["task_v3"] = prepared.Bundle.ResultCheckpoint.Task
		}
		if len(receipt.OperationEventIDs) > 0 {
			object["operation_id"] = receipt.OperationEventIDs[0]
			object["operation_ids"] = append([]string(nil), receipt.OperationEventIDs...)
		}
		if receipt.ResourceKind == ResourceKindMemory {
			object["snapshot_event_id"] = receipt.ProjectionEventID
			object["projection_digest"] = receipt.SnapshotDigest
			object["memory_id"] = receipt.ResourceID
		} else if receipt.ResourceKind == ResourceKindFormula {
			object["formula_event_id"] = receipt.ProjectionEventID
			object["formula_id"] = receipt.ResourceID
			object["formula_digest"] = receipt.SnapshotDigest
		} else if receipt.ResourceKind == ResourceKindMoleculeRun {
			object["molecule_event_id"] = receipt.ProjectionEventID
			object["run_id"] = receipt.ResourceID
			object["projection_digest"] = receipt.SnapshotDigest
		} else if receipt.ResourceKind == ResourceKindWorkflowConfiguration {
			object["workflow_event_id"] = receipt.ProjectionEventID
			object["entity_event_id"] = receipt.ProjectionEventID
			object["scope"] = receipt.ResourceID
			object["projection_digest"] = receipt.SnapshotDigest
		} else if receipt.ResourceKind == ResourceKindTemplate {
			object["template_event_id"] = receipt.ProjectionEventID
			object["entity_event_id"] = receipt.ProjectionEventID
			object["coordinate"] = receipt.ResourceID
			object["projection_digest"] = receipt.SnapshotDigest
		} else if teamPolicyResourceKind(receipt.ResourceKind) {
			object["resource_kind"] = string(receipt.ResourceKind)
			object["coordinate"] = receipt.ResourceID
			if receipt.ProjectionEventID != "" {
				object["entity_event_id"] = receipt.ProjectionEventID
				object["projection_digest"] = receipt.SnapshotDigest
			}
		} else {
			object["v3_revision"] = receipt.CheckpointEventID
			object["compatibility_revision"] = receipt.CompatibilityRevision
			object["frontier"] = append([]string(nil), receipt.Frontier...)
		}
		result = object
	}
	response := cascontextvm.NewResponse(prepared.Request.ID, result)
	return newContextVMResponseEvent(&prepared.Command, prepared.Request, response, now.UTC())
}

// ResponseForGroup preserves the singular old-task ACK and adds per-task proof
// objects only after every ordered child has reached auxiliary quorum.
func (h *Handler) ResponseForGroup(prepared *PreparedIntent, receipts []*MutationReceipt, now time.Time) (*gonostr.Event, error) {
	if prepared == nil {
		return nil, fmt.Errorf("prepared intent is required")
	}
	if prepared.Group != nil {
		if len(receipts) != len(prepared.Bundles) || len(receipts) == 0 {
			return nil, fmt.Errorf("mutation group receipts do not match durable bundles")
		}
		return h.ResponseFor(prepared, receipts[len(receipts)-1], now)
	}
	if len(prepared.Bundles) <= 1 {
		if len(receipts) == 0 {
			return nil, fmt.Errorf("mutation receipt is required")
		}
		return h.ResponseFor(prepared, receipts[0], now)
	}
	if len(receipts) != len(prepared.Bundles) {
		return nil, fmt.Errorf("linked mutation receipts do not match durable bundles")
	}
	primary := len(receipts) - 1
	response, err := h.ResponseFor(prepared, receipts[primary], now)
	if err != nil {
		return nil, err
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(response.Content), &payload); err != nil {
		return nil, err
	}
	result, ok := payload["result"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("linked mutation response result is not an object")
	}
	linked := make(map[string]any, len(receipts))
	for i, receipt := range receipts {
		if receipt == nil || receipt.TaskID == "" {
			return nil, fmt.Errorf("linked mutation receipt %d is missing", i)
		}
		proof := map[string]any{
			"operation_ids":          append([]string(nil), receipt.OperationEventIDs...),
			"v3_revision":            receipt.CheckpointEventID,
			"compatibility_revision": receipt.CompatibilityRevision,
			"frontier":               append([]string(nil), receipt.Frontier...),
		}
		if i < len(prepared.Bundles) && prepared.Bundles[i] != nil && prepared.Bundles[i].ResultCheckpoint.Task.ID != "" {
			proof["task_v3"] = prepared.Bundles[i].ResultCheckpoint.Task
		}
		linked[receipt.TaskID] = proof
	}
	result["linked_tasks"] = linked
	content, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	response.Content = string(content)
	return response, nil
}

// ShadowAcknowledge runs a mutation through full V3 preparation -- which asserts
// strict V2/V3 shadow equivalence for every class that carries an equivalence
// check -- and returns the acknowledgement derived from the prepared, signed
// bundle WITHOUT publishing any event or mutating authoritative state. It is the
// non-publishing shadow canary: a preparation or equivalence failure surfaces as
// the command's error for an operator to observe, and a success proves the exact
// bundle a promotion to dual-write would publish. Nothing here reaches a relay or
// the materializer state, so disabling shadow leaves V2 exactly as it was.
func (h *Handler) ShadowAcknowledge(ctx context.Context, event *gonostr.Event, now time.Time) (*gonostr.Event, error) {
	if h == nil || event == nil {
		return nil, fmt.Errorf("handler and intent are required")
	}
	prepared, err := h.PrepareIntent(ctx, event, now)
	if err != nil {
		return nil, err
	}
	bundles := prepared.Bundles
	if len(bundles) == 0 {
		bundles = []*MutationBundle{prepared.Bundle}
	}
	receipts := make([]*MutationReceipt, 0, len(bundles))
	for _, bundle := range bundles {
		if bundle == nil {
			return nil, fmt.Errorf("shadow preparation produced no bundle")
		}
		receipts = append(receipts, receiptForBundle(bundle))
	}
	return h.ResponseForGroup(prepared, receipts, now.UTC())
}

// OrderedBundlePublisher is the A2 durable publication boundary.
type OrderedBundlePublisher interface {
	EnqueueSignedBundle(context.Context, nip34.SignedPublicationBundle) (*nip34.BundleReport, error)
	AdvanceBundle(context.Context, string) (*nip34.BundleReport, error)
	BundleStatus(string) (*nip34.BundleReport, error)
	ReleaseBundle(string) error
}

// MutationExecutor drives one journaled mutation through publication,
// materialization, compatibility projection, and ACK readiness.
type MutationExecutor struct {
	Journal             *CommandJournal
	Publisher           OrderedBundlePublisher
	State               MaterializerStateRepository
	MemoryState         MemoryStateRepository
	Handler             *Handler
	Config              materializer.Config
	Authorization       materializer.AuthorizationDecision
	Now                 func() time.Time
	PhaseHook           func(CommandPhase)
	DependencyValidator *dependency.Validator
}

// V3AuthorityFallbackError is returned in v3-authoritative mode when a mutation
// (or the authoritative current-state read it performs) would fall back to a V2
// source because the task has no V3 checkpoint. It is fail-closed and a distinct
// type so a caller -- and a later routing handler -- can tell "V3 refused to read
// or write V2" apart from a not-found or a generic failure.
type V3AuthorityFallbackError struct {
	Resource string
	Reason   string
}

func (e *V3AuthorityFallbackError) Error() string {
	return fmt.Sprintf("v3-authoritative mode refuses V2 fallback for %s: %s", e.Resource, e.Reason)
}

type ReconciliationRequiredError struct{ Reason string }

func (e *ReconciliationRequiredError) Error() string {
	return reconciliationRequiredCode + ": " + e.Reason
}

func dependencyConflict(err error) error {
	var cycle *dependency.CycleError
	if errors.As(err, &cycle) {
		return &ConflictError{Resource: "dependency", Reason: "dependency_cycle", EdgeID: cycle.EdgeID, Relation: string(cycle.Relation), Path: append([]string(nil), cycle.Path...)}
	}
	switch {
	case errors.Is(err, dependency.ErrGraphIncomplete):
		return &ConflictError{Resource: "dependency", Reason: "dependency_graph_incomplete"}
	case errors.Is(err, dependency.ErrPolicyUnresolved), errors.Is(err, dependency.ErrPolicyChanged):
		return &ConflictError{Resource: "dependency", Reason: "dependency_policy_unresolved"}
	case errors.Is(err, dependency.ErrSnapshotChanged), errors.Is(err, dependency.ErrFrontierMismatch):
		return &ConflictError{Resource: "dependency", Reason: "dependency_graph_stale"}
	default:
		return err
	}
}

func (e *MutationExecutor) hook(phase CommandPhase) {
	if e.PhaseHook != nil {
		e.PhaseHook(phase)
	}
}

var dependencyMutationGates sync.Map

func dependencyMutationGate(repository string) *sync.Mutex {
	lock, _ := dependencyMutationGates.LoadOrStore(repository, &sync.Mutex{})
	return lock.(*sync.Mutex)
}

func (e *MutationExecutor) now() time.Time {
	if e.Now != nil {
		return e.Now().UTC()
	}
	return time.Now().UTC()
}

func (e *MutationExecutor) prepareAndPersist(ctx context.Context, current *CommandRecord) (*CommandRecord, error) {
	repository, dependencyRequest, hierarchyRequest, err := e.dependencyRequestRepository(ctx, &current.Command)
	if err != nil {
		return nil, err
	}
	if dependencyRequest || hierarchyRequest {
		gate := dependencyMutationGate(repository)
		gate.Lock()
		defer gate.Unlock()
	}
	if dependencyRequest {
		if e.DependencyValidator == nil {
			return nil, &ConflictError{Resource: "dependency", Reason: "dependency_policy_unresolved"}
		}
		barrier, barrierErr := e.Journal.LatestDependencyBundle(repository, current.EventID)
		if barrierErr != nil {
			return nil, barrierErr
		}
		if barrier != nil {
			if barrier.Phase != CommandComplete {
				return nil, &ConflictError{Resource: "dependency", Reason: "dependency_graph_stale"}
			}
			snapshot, loadErr := e.DependencyValidator.LoadSnapshot(ctx, repository)
			if loadErr != nil {
				return nil, dependencyConflict(loadErr)
			}
			if !dependencyBundleIndexed(snapshot, barrier.Bundle) {
				return nil, &ConflictError{Resource: "dependency", Reason: "dependency_graph_stale"}
			}
		}
	}
	prepared, err := e.Handler.PrepareIntent(ctx, &current.Command, e.now())
	if err != nil {
		return nil, err
	}
	bundles := prepared.Bundles
	if len(bundles) == 0 {
		bundles = []*MutationBundle{prepared.Bundle}
	}
	for _, bundle := range bundles {
		if bundle.DependencyValidation != nil {
			if e.DependencyValidator == nil {
				return nil, &ConflictError{Resource: "dependency", Reason: "dependency_policy_unresolved"}
			}
			if err := e.DependencyValidator.Revalidate(ctx, *bundle.DependencyValidation); err != nil {
				return nil, dependencyConflict(err)
			}
		}
	}
	if prepared.Group != nil {
		if prepared.Group.Kind == MutationGroupMoleculePour {
			if e.DependencyValidator == nil {
				return nil, &ConflictError{Resource: "dependency", Reason: "dependency_policy_unresolved"}
			}
			if err := e.DependencyValidator.RevalidateGroup(ctx, prepared.Group.Proof); err != nil {
				return nil, dependencyConflict(err)
			}
		}
		return e.Journal.SaveMutationGroup(current.EventID, prepared.Group, e.now())
	}
	if prepared.IntakeConversion != nil {
		return e.Journal.SaveIntakeConversionGroup(current.EventID, bundles, *prepared.IntakeConversion, e.now())
	}
	return e.Journal.SaveBundleGroup(current.EventID, bundles, e.now())
}

func (e *MutationExecutor) dependencyRequestRepository(ctx context.Context, event *gonostr.Event) (string, bool, bool, error) {
	if event == nil {
		return "", false, false, fmt.Errorf("command event is required")
	}
	var request cascontextvm.Request
	if err := json.Unmarshal([]byte(event.Content), &request); err != nil {
		return "", false, false, err
	}
	if strings.TrimSpace(request.Method) == "" {
		request.Method, _ = nip34.TagFirst(event, "method")
	}
	descriptor, ok := methodDescriptor(request.Method)
	if !ok {
		return "", false, false, nil
	}
	params, err := decodeParamObject(request.Params)
	if err != nil {
		return "", false, false, err
	}
	if descriptor.Mutation == MutationMolecule {
		repository, _, err := e.Handler.resolveAuthorizationRepo(ctx, request.Method, params)
		return repository, true, true, err
	}
	if descriptor.Mutation != MutationTask {
		return "", false, false, nil
	}
	dependencyRequest := descriptor.Handler == handleTaskSupersede
	for _, key := range []string{
		"add_edges", "remove_edge_ids", "add_dependencies", "remove_dependencies",
		"add_typed_dependencies", "remove_typed_dependencies", "dependencies", "depends_on",
	} {
		if _, present := params[key]; present {
			dependencyRequest = true
			break
		}
	}
	hierarchyRequest := descriptor.Handler == handleEpicCloseEligible
	for _, key := range []string{"parent", "epic", "alias", "provisional_alias", "display_prefix", "allocation_id", "allocate_display_id"} {
		if _, present := params[key]; present {
			hierarchyRequest = true
			break
		}
	}
	if !dependencyRequest && !hierarchyRequest {
		return "", false, false, nil
	}
	repository, _, err := e.Handler.resolveAuthorizationRepo(ctx, request.Method, params)
	return repository, dependencyRequest, hierarchyRequest, err
}

func dependencyBundleIndexed(snapshot dependency.GraphSnapshot, bundle *MutationBundle) bool {
	if bundle == nil || bundle.ResultCheckpoint.FrontierDigest == "" {
		return false
	}
	for _, task := range snapshot.Tasks {
		if task.TaskID == bundle.TaskID && task.FrontierDigest == bundle.ResultCheckpoint.FrontierDigest {
			return true
		}
	}
	return false
}

// Run advances until the response can be signed and persisted by the command
// processor. Each loop iteration starts from the journal's durable phase.
func (e *MutationExecutor) Run(ctx context.Context, record *CommandRecord) (*CommandRecord, *gonostr.Event, error) {
	if e == nil || e.Journal == nil || e.Publisher == nil || e.Handler == nil {
		return nil, nil, fmt.Errorf("mutation executor is not fully configured")
	}
	current := cloneCommandRecord(record)
	for {
		switch current.Phase {
		case CommandReceived:
			preparedRecord, err := e.prepareAndPersist(ctx, current)
			if err != nil {
				return current, nil, err
			}
			current = preparedRecord
			e.hook(CommandBundlePrepared)
		case CommandBundlePrepared:
			progress := current.BundleProgress
			if current.MutationBundle.Unchanged {
				progress.OperationsQuorum = progress.OperationsTotal
				var err error
				current, err = e.Journal.AdvanceMutation(current.EventID, CommandBundlePrepared, CommandOperationsQuorum, progress, e.now())
				if err != nil {
					return current, nil, err
				}
				e.hook(CommandOperationsQuorum)
				continue
			}
			if len(current.MutationBundle.Operations) == 0 {
				report, err := e.Publisher.EnqueueSignedBundle(ctx, signedPublicationBundle(current.MutationBundle))
				if err != nil {
					return current, nil, err
				}
				progress = progressFromReport(current.MutationBundle, report)
				progress.OperationsQuorum = progress.OperationsTotal
				current, err = e.Journal.AdvanceMutation(current.EventID, CommandBundlePrepared, CommandOperationsQuorum, progress, e.now())
				if err != nil {
					return current, nil, err
				}
				e.hook(CommandOperationsQuorum)
				continue
			}
			report, err := e.Publisher.EnqueueSignedBundle(ctx, signedPublicationBundle(current.MutationBundle))
			if err != nil {
				return current, nil, err
			}
			progress = progressFromReport(current.MutationBundle, report)
			if !report.OperationsQuorum {
				return current, nil, fmt.Errorf("operation publication quorum pending for bundle %s", current.MutationBundle.BundleID)
			}
			current, err = e.Journal.AdvanceMutation(current.EventID, CommandBundlePrepared, CommandOperationsQuorum, progress, e.now())
			if err != nil {
				return current, nil, err
			}
			e.hook(CommandOperationsQuorum)
		case CommandOperationsQuorum:
			// Gate responses are caller-signed non-task operations. Their canonical
			// projection is reduced by the indexer after relay publication; unlike
			// task and memory bundles there is no authoritative local fold to edit.
			if len(current.MutationBundle.Operations) > 0 && current.MutationBundle.ResourceKind != ResourceKindGate &&
				!teamPolicyResourceKind(current.MutationBundle.ResourceKind) {
				if err := e.materialize(ctx, current.MutationBundle); err != nil {
					var reconcile *ReconciliationRequiredError
					if errors.As(err, &reconcile) {
						if _, saveErr := e.Journal.SaveWorkflowError(current.EventID, CommandOperationsQuorum, MutationWorkflowError{Code: reconciliationRequiredCode, Message: reconcile.Reason}, e.now()); saveErr != nil {
							return current, nil, errors.Join(err, saveErr)
						}
					}
					return current, nil, err
				}
			}
			var err error
			current, err = e.Journal.AdvanceMutation(current.EventID, CommandOperationsQuorum, CommandMaterialized, current.BundleProgress, e.now())
			if err != nil {
				return current, nil, err
			}
			e.hook(CommandMaterialized)
		case CommandMaterialized:
			if current.MutationReceipt == nil {
				receipt := receiptForBundle(current.MutationBundle)
				var err error
				current, err = e.Journal.SaveMutationReceipt(current.EventID, receipt, e.now())
				if err != nil {
					return current, nil, err
				}
			}
			progress := current.BundleProgress
			projectionRequired := (current.MutationBundle.CheckpointEvent != nil || current.MutationBundle.EntityEvent != nil) && !current.MutationBundle.Unchanged
			if projectionRequired {
				report, err := e.Publisher.BundleStatus(current.MutationBundle.BundleID)
				if err != nil {
					return current, nil, err
				}
				projectionQuorum := report.CheckpointQuorum
				if current.MutationBundle.EntityEvent != nil {
					projectionQuorum = report.EntityQuorum
				}
				if !projectionQuorum {
					report, err = e.Publisher.AdvanceBundle(ctx, current.MutationBundle.BundleID)
					if err != nil {
						return current, nil, err
					}
				}
				progress = progressFromReport(current.MutationBundle, report)
				if !progress.ProjectionQuorum {
					return current, nil, fmt.Errorf("projection publication quorum pending for bundle %s", current.MutationBundle.BundleID)
				}
			} else {
				progress.CheckpointQuorum, progress.ProjectionQuorum = true, true
			}
			var err error
			current, err = e.Journal.AdvanceMutation(current.EventID, CommandMaterialized, CommandCheckpointQuorum, progress, e.now())
			if err != nil {
				return current, nil, err
			}
			e.hook(CommandCheckpointQuorum)
		case CommandCheckpointQuorum:
			progress := current.BundleProgress
			if current.MutationBundle.CompatibilityEvent != nil && !current.MutationBundle.Unchanged {
				report, err := e.Publisher.BundleStatus(current.MutationBundle.BundleID)
				if err != nil {
					return current, nil, err
				}
				if !report.CompatibilityQuorum {
					report, err = e.Publisher.AdvanceBundle(ctx, current.MutationBundle.BundleID)
					if err != nil {
						return current, nil, err
					}
				}
				progress = progressFromReport(current.MutationBundle, report)
				if !report.CompatibilityQuorum {
					return current, nil, fmt.Errorf("compatibility publication quorum pending for bundle %s", current.MutationBundle.BundleID)
				}
			} else {
				progress.CompatibilityQuorum = true
			}
			var err error
			current, err = e.Journal.AdvanceMutation(current.EventID, CommandCheckpointQuorum, CommandCompatibilityQuorum, progress, e.now())
			if err != nil {
				return current, nil, err
			}
			e.hook(CommandCompatibilityQuorum)
		case CommandCompatibilityQuorum:
			progress := current.BundleProgress
			if len(current.MutationBundle.AuxiliaryEvents) > 0 && !current.MutationBundle.Unchanged {
				var report *nip34.BundleReport
				var err error
				if len(current.MutationBundle.Operations) > 0 {
					report, err = e.Publisher.BundleStatus(current.MutationBundle.BundleID)
					if err == nil && !report.AuxiliaryQuorum {
						report, err = e.Publisher.AdvanceBundle(ctx, current.MutationBundle.BundleID)
					}
				} else {
					report, err = e.Publisher.EnqueueSignedBundle(ctx, signedPublicationBundle(current.MutationBundle))
				}
				if err != nil {
					return current, nil, err
				}
				progress = progressFromReport(current.MutationBundle, report)
				if !report.AuxiliaryQuorum {
					return current, nil, fmt.Errorf("auxiliary publication quorum pending for bundle %s", current.MutationBundle.BundleID)
				}
			} else {
				progress.AuxiliaryQuorum = progress.AuxiliaryTotal
			}
			var err error
			current, err = e.Journal.AdvanceMutation(current.EventID, CommandCompatibilityQuorum, CommandAuxiliaryQuorum, progress, e.now())
			if err != nil {
				return current, nil, err
			}
			e.hook(CommandAuxiliaryQuorum)
		case CommandAuxiliaryQuorum:
			if current.ActiveBundleIndex+1 < len(current.MutationBundles) {
				next, err := e.Journal.ActivateNextBundle(current.EventID, e.now())
				if err != nil {
					return current, nil, err
				}
				current = next
				e.hook(CommandBundlePrepared)
				continue
			}
			prepared, err := preparedFromRecord(current)
			if err != nil {
				return current, nil, err
			}
			response, err := e.Handler.ResponseForGroup(prepared, current.MutationReceipts, e.now())
			return current, response, err
		default:
			return current, nil, fmt.Errorf("mutation executor cannot run phase %s", current.Phase)
		}
	}
}

func preparedFromRecord(record *CommandRecord) (*PreparedIntent, error) {
	var request cascontextvm.Request
	if err := json.Unmarshal([]byte(record.Command.Content), &request); err != nil {
		return nil, err
	}
	descriptor, _ := methodDescriptor(request.Method)
	prepared := &PreparedIntent{Command: cloneNostrEvent(record.Command), Request: request, Mutation: descriptor.Mutation, Bundle: cloneMutationBundle(record.MutationBundle), Bundles: cloneMutationBundles(record.MutationBundles), LegacyResult: append(json.RawMessage(nil), record.MutationBundle.LegacyResult...)}
	if record.GroupKind != "" {
		group := &MutationGroup{GroupID: record.GroupID, Kind: record.GroupKind, Repository: record.MutationBundles[0].Repository, ResourceID: record.MutationBundles[0].ResourceID, PlanDigest: record.GroupPlanDigest, BundleIDs: append([]string(nil), record.OrderedBundleIDs...), Bundles: cloneMutationBundles(record.MutationBundles)}
		if record.GroupProof != nil {
			group.Proof = *record.GroupProof
			group.SnapshotToken, group.PolicyRevision = group.Proof.SnapshotToken, group.Proof.PolicyRevision
		}
		prepared.Group = group
	}
	return prepared, nil
}

func cloneMutationBundles(bundles []*MutationBundle) []*MutationBundle {
	out := make([]*MutationBundle, 0, len(bundles))
	for _, bundle := range bundles {
		out = append(out, cloneMutationBundle(bundle))
	}
	return out
}

func signedPublicationBundle(bundle *MutationBundle) nip34.SignedPublicationBundle {
	out := nip34.SignedPublicationBundle{BundleID: bundle.BundleID}
	for _, operation := range bundle.Operations {
		// An epoch-key distribution exists only inside NIP-59 delivery. Refusing
		// it here means no bundle, however it was assembled or reloaded from the
		// journal, can put one on a relay as a public operation.
		if isPublishedKeyDistribution(operation.Event) {
			continue
		}
		out.Events = append(out.Events, nip34.SignedPublication{Stage: nip34.PublicationStageOperation, Ordinal: operation.LogicalOrdinal, Event: cloneBundleEvent(operation.Event)})
	}
	if bundle.CheckpointEvent != nil {
		out.Events = append(out.Events, nip34.SignedPublication{Stage: nip34.PublicationStageCheckpoint, Ordinal: 0, DependsOnStage: nip34.PublicationStageOperation, Event: cloneBundleEvent(*bundle.CheckpointEvent)})
	}
	if bundle.EntityEvent != nil {
		dependency := nip34.PublicationStageOperation
		if len(bundle.Operations) == 0 {
			dependency = ""
		}
		out.Events = append(out.Events, nip34.SignedPublication{Stage: nip34.PublicationStageEntity, Ordinal: 0, DependsOnStage: dependency, Event: cloneBundleEvent(*bundle.EntityEvent)})
	}
	if bundle.CompatibilityEvent != nil {
		out.Events = append(out.Events, nip34.SignedPublication{Stage: nip34.PublicationStageCompatibility, Ordinal: 0, DependsOnStage: nip34.PublicationStageCheckpoint, Event: cloneBundleEvent(*bundle.CompatibilityEvent)})
	}
	for ordinal, event := range bundle.AuxiliaryEvents {
		dependency := nip34.PublicationStageCompatibility
		if bundle.EntityEvent != nil {
			dependency = nip34.PublicationStageEntity
		} else if len(bundle.Operations) == 0 && bundle.CheckpointEvent == nil && bundle.CompatibilityEvent == nil {
			dependency = ""
		}
		out.Events = append(out.Events, nip34.SignedPublication{Stage: nip34.PublicationStageAuxiliary, Ordinal: ordinal, DependsOnStage: dependency, Event: cloneBundleEvent(event.Event)})
	}
	return out
}

// isPublishedKeyDistribution reports whether a signed operation is an epoch-key
// distribution rumor. It is the last line before publication: the preparer
// already refuses one, and this refuses it again for any path that did not go
// through the preparer.
func isPublishedKeyDistribution(event gonostr.Event) bool {
	operation, err := protocol.ValidateOperationEvent(&event)
	if err != nil {
		return false
	}
	return operation.Domain == protocol.DomainSecurity && operation.Op == protocol.OpSecurityKeyDistribute
}

func progressFromReport(bundle *MutationBundle, report *nip34.BundleReport) BundleProgress {
	progress := initialBundleProgress(bundle)
	if report == nil {
		return progress
	}
	for _, slot := range report.Slots {
		if !slot.QuorumReached {
			continue
		}
		switch slot.Stage {
		case nip34.PublicationStageOperation:
			progress.OperationsQuorum++
		case nip34.PublicationStageCheckpoint:
			progress.CheckpointQuorum = true
			progress.ProjectionQuorum = true
		case nip34.PublicationStageEntity:
			progress.EntityQuorum = true
			progress.ProjectionQuorum = true
		case nip34.PublicationStageCompatibility:
			progress.CompatibilityQuorum = true
		case nip34.PublicationStageAuxiliary:
			progress.AuxiliaryQuorum++
		}
	}
	return progress
}

func receiptForBundle(bundle *MutationBundle) *MutationReceipt {
	receipt := &MutationReceipt{
		BundleID: bundle.BundleID, Repository: bundle.Repository, ResourceKind: bundle.ResourceKind, ResourceID: bundle.ResourceID, TaskID: bundle.TaskID,
		SnapshotDigest: bundle.ExpectedSnapshotDigest, CompatibilityRevision: bundle.CompatibilityRevision,
		Frontier: append([]string(nil), bundle.ExpectedFrontier...), ResultJSON: append(json.RawMessage(nil), bundle.LegacyResult...),
	}
	for _, operation := range bundle.Operations {
		receipt.OperationEventIDs = append(receipt.OperationEventIDs, operation.Event.ID.Hex())
	}
	if bundle.CheckpointEvent != nil {
		receipt.CheckpointEventID = bundle.CheckpointEvent.ID.Hex()
		receipt.ProjectionEventID = receipt.CheckpointEventID
	}
	if bundle.EntityEvent != nil {
		receipt.EntityEventID = bundle.EntityEvent.ID.Hex()
		receipt.ProjectionEventID = receipt.EntityEventID
	}
	if bundle.CompatibilityEvent != nil {
		receipt.CompatibilityEventID = bundle.CompatibilityEvent.ID.Hex()
	}
	for _, event := range bundle.AuxiliaryEvents {
		receipt.AuxiliaryEventIDs = append(receipt.AuxiliaryEventIDs, event.Event.ID.Hex())
	}
	return receipt
}

func (e *MutationExecutor) materialize(ctx context.Context, bundle *MutationBundle) error {
	if bundle == nil {
		return &ReconciliationRequiredError{Reason: "prepared mutation bundle is missing"}
	}
	kind := bundle.ResourceKind
	if kind == "" && bundle.TaskID != "" {
		kind = ResourceKindTask
	}
	switch kind {
	case ResourceKindTask:
		return e.materializeTask(ctx, bundle)
	case ResourceKindMemory:
		return e.materializeMemory(ctx, bundle)
	default:
		return &ReconciliationRequiredError{Reason: "prepared mutation resource kind is invalid"}
	}
}

func (e *MutationExecutor) materializeMemory(ctx context.Context, bundle *MutationBundle) error {
	if e.MemoryState == nil || bundle.EntityEvent == nil || bundle.ResultMemory == nil || len(bundle.MemoryReplayBasis) == 0 || len(bundle.Operations) != 1 {
		return &ReconciliationRequiredError{Reason: "prepared memory bundle is incomplete"}
	}
	entity, err := protocol.ValidateCollaborationEntityEvent(bundle.EntityEvent)
	if err != nil {
		return &ReconciliationRequiredError{Reason: "prepared memory entity is invalid"}
	}
	entitySnapshot, err := protocol.DecodeMemorySnapshot(*entity)
	if err != nil || !sameMemoryPlan(entitySnapshot, *bundle.ResultMemory, bundle.MemoryReplayBasis, bundle.MemoryReplayBasis) {
		return &ReconciliationRequiredError{Reason: "prepared memory entity differs from reducer result"}
	}
	key := indexstore.MemoryKey{Repository: bundle.Repository, MemoryID: bundle.ResourceID}
	stored, err := e.MemoryState.LoadMemory(ctx, key)
	if err != nil {
		return err
	}
	if stored != nil && stored.ProjectionDigest == bundle.ExpectedSnapshotDigest {
		if !sameMemoryPlan(stored.Snapshot, *bundle.ResultMemory, stored.ReplayBasisJSON, bundle.MemoryReplayBasis) {
			return &ReconciliationRequiredError{Reason: "stored memory bytes differ from prepared projection"}
		}
		return nil
	}
	actualPrevious := ""
	var reducer *memoryreducer.Reducer
	if stored == nil {
		reducer, err = memoryreducer.New(key.Repository, key.MemoryID)
	} else {
		actualPrevious = stored.ProjectionDigest
		if stored.Completeness != indexstore.CompletenessComplete && stored.Completeness != indexstore.CompletenessPendingParents || stored.MissingSeedProvenance || len(stored.ReplayBasisJSON) == 0 {
			return &ReconciliationRequiredError{Reason: "stored memory has no exact replay basis"}
		}
		var basis memoryreducer.ReplayBasis
		if err = json.Unmarshal(stored.ReplayBasisJSON, &basis); err == nil {
			reducer, err = memoryreducer.Restore(stored.Snapshot, &basis)
		}
	}
	if err != nil {
		return err
	}
	if actualPrevious != bundle.MemoryPreviousDigest {
		return &ReconciliationRequiredError{Reason: "stored memory projection changed after planning"}
	}
	result := reducer.Apply(&bundle.Operations[0].Event)
	if result.Status == memoryreducer.ApplyRejected {
		return &ReconciliationRequiredError{Reason: "journaled memory operation was rejected during materialization"}
	}
	snapshot, err := reducer.Snapshot(bundle.ResultMemory.Policy, bundle.ResultMemory.PolicyEventID)
	if err != nil {
		return err
	}
	basis, err := reducer.ExportReplayBasis()
	if err != nil {
		return err
	}
	basisJSON, err := json.Marshal(basis)
	if err != nil {
		return err
	}
	if !sameMemoryPlan(snapshot, *bundle.ResultMemory, basisJSON, bundle.MemoryReplayBasis) || memoryProjectionDigest(snapshot, basisJSON) != bundle.ExpectedSnapshotDigest {
		return &ReconciliationRequiredError{Reason: "materialized memory snapshot or replay basis differs from prepared plan"}
	}
	stored, err = e.MemoryState.CompareAndSwapMemory(ctx, key, bundle.MemoryPreviousDigest, snapshot, basisJSON)
	if err != nil {
		return err
	}
	if stored == nil || stored.ProjectionDigest != bundle.ExpectedSnapshotDigest {
		return &ReconciliationRequiredError{Reason: "memory state CAS returned a different projection"}
	}
	return nil
}

func (e *MutationExecutor) materializeTask(ctx context.Context, bundle *MutationBundle) error {
	if e.State == nil || bundle == nil || bundle.CheckpointEvent == nil {
		return &ReconciliationRequiredError{Reason: "prepared task bundle has no checkpoint"}
	}
	stored, err := e.State.Load(ctx, bundle.Repository, bundle.TaskID)
	if err != nil && !errors.Is(err, ErrMaterializerStateNotFound) {
		return err
	}
	if stored != nil && stored.CheckpointID == bundle.CheckpointEvent.ID.Hex() {
		if string(stored.CheckpointJSON) != bundle.CheckpointEvent.Content {
			return &ReconciliationRequiredError{Reason: "stored checkpoint bytes differ from prepared checkpoint"}
		}
		return nil
	}
	previousID := ""
	var fold *materializer.TaskMaterializer
	if errors.Is(err, ErrMaterializerStateNotFound) || stored == nil {
		fold, err = materializer.NewTask(materializer.TaskCoordinate{Repository: bundle.Repository, TaskID: bundle.TaskID}, e.Config)
	} else {
		previousID = stored.CheckpointID
		fold, err = stored.Restore()
	}
	if err != nil {
		return err
	}
	for ordinal, operation := range bundle.Operations {
		result := fold.Apply(&operation.Event, operation.Authorization)
		if result.Status != materializer.StatusApplied && !result.Duplicate {
			return &ReconciliationRequiredError{Reason: fmt.Sprintf("operation %d applied as %s", ordinal, result.Status)}
		}
	}
	checkpoint, err := fold.Snapshot()
	if err != nil {
		return err
	}
	basis, err := fold.ExportReplayBasis()
	if err != nil {
		return err
	}
	actualCheckpoint, _ := json.Marshal(checkpoint)
	expectedCheckpoint, _ := json.Marshal(bundle.ResultCheckpoint)
	actualBasis, _ := json.Marshal(basis)
	expectedBasis, _ := json.Marshal(bundle.ResultReplayBasis)
	digest := sha256.Sum256(actualCheckpoint)
	if string(actualCheckpoint) != string(expectedCheckpoint) || string(actualBasis) != string(expectedBasis) || hex.EncodeToString(digest[:]) != bundle.ExpectedSnapshotDigest {
		return &ReconciliationRequiredError{Reason: "materialized checkpoint or replay basis differs from prepared plan"}
	}
	next, err := NewStoredMaterializerState(bundle.CheckpointEvent, basis, e.Authorization, eventID(bundle.CompatibilityEvent), "")
	if err != nil {
		return err
	}
	if err := e.State.Store(ctx, previousID, next); err != nil {
		var conflict *MaterializerStateConflictError
		if errors.As(err, &conflict) && conflict.ActualCheckpointID == next.CheckpointID {
			return nil
		}
		return err
	}
	return nil
}

// documentFieldDifferences names the V2 fields two encoded documents disagree
// on. It reports field names only.
func documentFieldDifferences(expected, projected []byte) []string {
	var left, right map[string]json.RawMessage
	if json.Unmarshal(expected, &left) != nil || json.Unmarshal(projected, &right) != nil {
		return []string{"undecodable document"}
	}
	names := map[string]struct{}{}
	for field := range left {
		names[field] = struct{}{}
	}
	for field := range right {
		names[field] = struct{}{}
	}
	differences := make([]string, 0, len(names))
	for field := range names {
		if string(left[field]) != string(right[field]) {
			differences = append(differences, field)
		}
	}
	sort.Strings(differences)
	if len(differences) == 0 {
		return []string{"field order or encoding"}
	}
	return differences
}

func assertV2ShadowEquivalent(expected *beadspb.Issue, bundle *MutationBundle) error {
	if expected == nil || bundle == nil || bundle.ResultIssue == nil || bundle.CompatibilityEvent == nil {
		return fmt.Errorf("shadow equivalence requires expected, projected, and compatibility task state")
	}
	expectedNormalized, err := normalizeTaskIssue(expected)
	if err != nil {
		return err
	}
	projectedNormalized, err := normalizeTaskIssue(bundle.ResultIssue)
	if err != nil {
		return err
	}
	expectedDocument, err := taskmodel.FromProto(expectedNormalized)
	if err != nil {
		return err
	}
	projectedDocument, err := taskmodel.FromProto(projectedNormalized)
	if err != nil {
		return err
	}
	expectedJSON, _ := json.Marshal(expectedDocument)
	projectedJSON, _ := json.Marshal(projectedDocument)
	if string(expectedJSON) != string(projectedJSON) {
		// Naming the fields costs nothing and is the whole diagnosis: a bare
		// mismatch says only that dual-write refuses every mutation, and the
		// field names say which projection to repair. Values are never
		// reported, so no task content reaches a log or a caller.
		return fmt.Errorf("V2 shadow mismatch between legacy callback and V3 projection: %s",
			strings.Join(documentFieldDifferences(expectedJSON, projectedJSON), ", "))
	}
	if taskmodel.MaterialRevision(projectedDocument) != bundle.CompatibilityRevision {
		return fmt.Errorf("V2 projected material revision differs from checkpoint compatibility revision")
	}
	parsed, err := nip34.ParseTaskStateEvent(bundle.CompatibilityEvent)
	if err != nil {
		return fmt.Errorf("parse V2 compatibility event: %w", err)
	}
	parsedNormalized, err := normalizeTaskIssue(parsed)
	if err != nil {
		return err
	}
	parsedDocument, err := taskmodel.FromProto(parsedNormalized)
	if err != nil {
		return err
	}
	parsedJSON, _ := json.Marshal(parsedDocument)
	if string(projectedJSON) != string(parsedJSON) {
		return fmt.Errorf("V2 compatibility event differs from materializer projection")
	}
	return nil
}
