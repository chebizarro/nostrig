package taskfabric

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	beadspb "github.com/chebizarro/nostrig/gen/beads"
	"github.com/chebizarro/nostrig/internal/dependency"
	"github.com/chebizarro/nostrig/internal/formula"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type MoleculePourRequest struct {
	CommandID          string
	Repository         string
	Proto              formula.ProtoV1
	Bindings           map[string]json.RawMessage
	InstanceKey        string
	Mode               protocol.MoleculeMode
	TTLSeconds         int64
	At                 time.Time
	Policy             PolicyReference
	ExpectedGeneration string
	AllocateDisplayIDs bool
	DisplayPrefix      string
	PreferredRootAlias string
	TeamID             string
}

func decodeMoleculePourRequest(params map[string]any, commandID string) (MoleculePourRequest, error) {
	protoRaw, present := params["proto"]
	if !present {
		return MoleculePourRequest{}, fmt.Errorf("proto is required")
	}
	encoded, err := json.Marshal(protoRaw)
	if err != nil {
		return MoleculePourRequest{}, fmt.Errorf("encode proto: %w", err)
	}
	proto, err := formula.DecodeProto(encoded)
	if err != nil {
		return MoleculePourRequest{}, err
	}
	category := strings.TrimSpace(stringParam(params, "category"))
	if category == "" || category != string(proto.Category) {
		return MoleculePourRequest{}, fmt.Errorf("category must match the proto category")
	}
	bindings := map[string]json.RawMessage{}
	value, present := params["bindings"]
	if !present {
		return MoleculePourRequest{}, fmt.Errorf("bindings is required")
	}
	object, ok := value.(map[string]any)
	if !ok {
		return MoleculePourRequest{}, fmt.Errorf("bindings must be an object")
	}
	for key, value := range object {
		raw, err := json.Marshal(value)
		if err != nil {
			return MoleculePourRequest{}, fmt.Errorf("encode binding %s: %w", key, err)
		}
		bindings[key] = raw
	}
	evaluationTime, err := moleculeInt64Param(params, "evaluation_time", true)
	if err != nil || evaluationTime <= 0 {
		if err == nil {
			err = fmt.Errorf("evaluation_time must be positive")
		}
		return MoleculePourRequest{}, err
	}
	ttl, err := moleculeInt64Param(params, "ttl_seconds", false)
	if err != nil {
		return MoleculePourRequest{}, err
	}
	allocate, err := moleculeBoolParam(params, "allocate_display_ids")
	if err != nil {
		return MoleculePourRequest{}, err
	}
	allocate = allocate || stringParam(params, "display_prefix") != "" || stringParam(params, "root_alias") != ""
	return MoleculePourRequest{
		CommandID: commandID, Repository: stringParam(params, "repo_addr"), Proto: proto, Bindings: bindings,
		InstanceKey: stringParam(params, "instance_key"), Mode: protocol.MoleculeMode(stringParam(params, "mode")), TTLSeconds: ttl,
		At: time.Unix(evaluationTime, 0).UTC(), Policy: PolicyReference{Coordinate: stringParam(params, "policy"), EventID: stringParam(params, "policy_event_id")},
		ExpectedGeneration: stringParam(params, "expected_generation"), AllocateDisplayIDs: allocate,
		DisplayPrefix: stringParam(params, "display_prefix"), PreferredRootAlias: stringParam(params, "root_alias"), TeamID: stringParam(params, "team_id"),
	}, nil
}

func moleculeInt64Param(params map[string]any, name string, required bool) (int64, error) {
	value, present := params[name]
	if !present {
		if required {
			return 0, fmt.Errorf("%s is required", name)
		}
		return 0, nil
	}
	switch typed := value.(type) {
	case float64:
		if math.Trunc(typed) != typed || typed > math.MaxInt64 || typed < math.MinInt64 {
			return 0, fmt.Errorf("%s must be an integer", name)
		}
		return int64(typed), nil
	case json.Number:
		parsed, err := typed.Int64()
		if err != nil {
			return 0, fmt.Errorf("%s must be an integer", name)
		}
		return parsed, nil
	case string:
		parsed, err := strconv.ParseInt(strings.TrimSpace(typed), 10, 64)
		if err != nil {
			return 0, fmt.Errorf("%s must be an integer", name)
		}
		return parsed, nil
	default:
		return 0, fmt.Errorf("%s must be an integer", name)
	}
}

func moleculeBoolParam(params map[string]any, name string) (bool, error) {
	value, present := params[name]
	if !present {
		return false, nil
	}
	result, ok := value.(bool)
	if !ok {
		return false, fmt.Errorf("%s must be a boolean", name)
	}
	return result, nil
}

type MoleculePreparingLedger interface {
	PrepareMoleculePour(context.Context, MoleculePourRequest) (*MutationGroup, error)
}

type MoleculeStateRepository interface {
	LoadMoleculeByInstance(context.Context, string, string) (*indexstore.MoleculeRunRecord, error)
}

type IndexstoreMoleculeStateRepository struct{ Store indexstore.Store }

func (r IndexstoreMoleculeStateRepository) LoadMoleculeByInstance(ctx context.Context, repository, instanceKey string) (*indexstore.MoleculeRunRecord, error) {
	if r.Store == nil {
		return nil, fmt.Errorf("molecule indexstore is unavailable")
	}
	var result *indexstore.MoleculeRunRecord
	err := r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, found, err := tx.ActiveGeneration(ctx, repository)
		if err != nil || !found {
			return err
		}
		page, err := tx.ListMoleculeRuns(ctx, generation, indexstore.MoleculeRunQuery{Repository: repository, InstanceKey: instanceKey})
		if err != nil {
			return err
		}
		if len(page.Runs) > 1 {
			return fmt.Errorf("multiple molecule runs share instance key %q", instanceKey)
		}
		if len(page.Runs) == 1 {
			copy := page.Runs[0]
			result = &copy
		}
		return nil
	})
	return result, err
}

type MoleculeMutationPreparer struct {
	State               MoleculeStateRepository
	Hierarchy           HierarchyGroupCoordinatorService
	DependencyValidator *dependency.Validator
	Signer              nip34.Signer
	MaterializerConfig  materializer.Config
	Authorization       materializer.AuthorizationDecision
}

var preparedMoleculeGroups sync.Map

func (p *MoleculeMutationPreparer) PrepareMoleculePour(ctx context.Context, request MoleculePourRequest) (*MutationGroup, error) {
	if p == nil || p.State == nil || p.Hierarchy == nil || p.DependencyValidator == nil || p.Signer == nil {
		return nil, fmt.Errorf("molecule preparation services are incomplete")
	}
	if request.CommandID == "" || request.Repository == "" || request.Policy.Coordinate == "" || request.Policy.EventID == "" || request.At.IsZero() {
		return nil, fmt.Errorf("molecule command, repository, policy, and evaluation time are required")
	}
	plan, err := formula.Instantiate(formula.PourRequest{Repository: request.Repository, Proto: request.Proto, Bindings: request.Bindings, InstanceKey: request.InstanceKey, Mode: request.Mode, TTLSeconds: request.TTLSeconds, AtUnix: request.At.UTC().Unix()})
	if err != nil {
		return nil, err
	}
	if request.Mode != protocol.MoleculeModePersistent {
		return nil, fmt.Errorf("wisp execution is not enabled in this work item")
	}
	lock := relayMutationLock("molecule|" + strings.ToLower(request.Repository) + "|" + plan.RunID)
	lock.Lock()
	defer lock.Unlock()
	cacheKey := strings.ToLower(request.Repository) + "|" + plan.RunID
	if cached, ok := preparedMoleculeGroups.Load(cacheKey); ok {
		group := cached.(*MutationGroup)
		if group.PlanDigest != plan.PlanDigest {
			return nil, &ConflictError{Resource: "molecule:" + plan.RunID, Reason: "molecule_plan_conflict", ExpectedEventID: group.PlanDigest, ActualEventID: plan.PlanDigest}
		}
		return cloneMutationGroup(group), nil
	}
	current, err := p.State.LoadMoleculeByInstance(ctx, request.Repository, request.InstanceKey)
	if err != nil {
		return nil, err
	}
	if current != nil {
		if current.Run.PlanDigest != plan.PlanDigest {
			return nil, &ConflictError{Resource: "molecule:" + plan.RunID, Reason: "molecule_plan_conflict", ExpectedEventID: current.Run.PlanDigest, ActualEventID: plan.PlanDigest}
		}
		if current.Run.Lifecycle != protocol.MoleculeLifecycleActive {
			return nil, &ConflictError{Resource: "molecule:" + plan.RunID, Reason: "molecule_in_progress", ExpectedEventID: current.EventID, ActualEventID: current.EventID}
		}
		bundle := &MutationBundle{BundleID: stableMutationID("molecule-repour", current.Run.GroupID, current.EventID), Repository: request.Repository, ResourceKind: ResourceKindMoleculeRun, ResourceID: current.Run.RunID, Unchanged: true, ResultMolecule: cloneMoleculeRun(&current.Run)}
		bundle.LegacyResult = moleculePourResultJSON(current.Run, current.Run.GroupID)
		group := &MutationGroup{GroupID: current.Run.GroupID, Kind: MutationGroupMoleculePour, Repository: request.Repository, ResourceID: current.Run.RunID, PlanDigest: current.Run.PlanDigest, BundleIDs: []string{bundle.BundleID}, Bundles: []*MutationBundle{bundle}}
		return canonicalMutationGroup(group)
	}

	groupID := stableMutationID("molecule-group", request.Repository, plan.RunID, plan.PlanDigest)
	proposedTaskIDs := []string{plan.Root.TaskID}
	for _, child := range plan.Children {
		proposedTaskIDs = append(proposedTaskIDs, child.TaskID)
	}
	taskIDs := append([]string(nil), proposedTaskIDs...)
	sort.Strings(taskIDs)
	locks := make([]interface {
		Lock()
		Unlock()
	}, 0, len(taskIDs))
	for _, taskID := range taskIDs {
		taskLock := relayMutationLock(strings.ToLower(request.Repository) + "|task|" + taskID)
		taskLock.Lock()
		locks = append(locks, taskLock)
	}
	defer func() {
		for index := len(locks) - 1; index >= 0; index-- {
			locks[index].Unlock()
		}
	}()

	members := []HierarchyGroupMember{{TaskID: plan.Root.TaskID, IssueType: "epic", AllocateDisplayID: request.AllocateDisplayIDs, Prefix: request.DisplayPrefix, PreferredAlias: request.PreferredRootAlias, AllocationID: stableMutationID(groupID, plan.Root.TaskID), TeamID: request.TeamID}}
	for _, child := range plan.Children {
		members = append(members, HierarchyGroupMember{TaskID: child.TaskID, ParentTaskID: plan.Root.TaskID, IssueType: child.IssueType, AllocateDisplayID: request.AllocateDisplayIDs, AllocationID: stableMutationID(groupID, child.TaskID), TeamID: request.TeamID})
	}
	hierarchy, err := p.Hierarchy.PrepareHierarchyGroup(ctx, HierarchyGroupRequest{Repository: request.Repository, ExpectedGeneration: request.ExpectedGeneration, Members: members})
	if err != nil {
		return nil, err
	}
	aliases := map[string]string{}
	for _, reservation := range hierarchy.Reservations {
		aliases[reservation.TaskID] = reservation.Alias
	}
	for index := range plan.PreparingRun.Steps {
		plan.PreparingRun.Steps[index].DisplayAlias = aliases[plan.PreparingRun.Steps[index].TaskID]
		plan.ActiveRun.Steps[index].DisplayAlias = plan.PreparingRun.Steps[index].DisplayAlias
	}

	deltas := map[string]dependency.EdgeDelta{}
	for _, child := range plan.Children {
		if len(child.Dependencies) > 0 {
			deltas[child.TaskID] = dependency.EdgeDelta{Adds: append([]protocol.DependencyEdge(nil), child.Dependencies...)}
		}
	}
	proof, err := p.DependencyValidator.ValidateMutationGroup(ctx, dependency.GroupMutationRequest{Repository: request.Repository, CommandID: groupID, ProposedTaskIDs: proposedTaskIDs, Deltas: deltas})
	if err != nil {
		return nil, dependencyConflict(err)
	}

	plan.PreparingRun.CommandID, plan.PreparingRun.GroupID = request.CommandID, groupID
	preparingEvent, err := nip34.BuildMoleculeRunEntityEvent(plan.PreparingRun, request.At.UTC())
	if err != nil {
		return nil, err
	}
	if err := p.Signer.SignEvent(ctx, preparingEvent); err != nil {
		return nil, fmt.Errorf("sign preparing molecule run: %w", err)
	}
	plan.ActiveRun.CommandID, plan.ActiveRun.GroupID, plan.ActiveRun.PreparingEventID = request.CommandID, groupID, preparingEvent.ID.Hex()
	activeEvent, err := nip34.BuildMoleculeRunEntityEvent(plan.ActiveRun, request.At.UTC().Add(time.Second))
	if err != nil {
		return nil, err
	}
	if err := p.Signer.SignEvent(ctx, activeEvent); err != nil {
		return nil, fmt.Errorf("sign active molecule run: %w", err)
	}
	preparingBundle := &MutationBundle{BundleID: stableMutationID("molecule-run-bundle", groupID, "preparing"), Repository: request.Repository, ResourceKind: ResourceKindMoleculeRun, ResourceID: plan.RunID, EntityEvent: cloneBundleEventPointer(preparingEvent), ResultMolecule: cloneMoleculeRun(&plan.PreparingRun)}
	preparingBundle.ExpectedSnapshotDigest = indexstore.DigestBytes([]byte(preparingEvent.Content))
	activeBundle := &MutationBundle{BundleID: stableMutationID("molecule-run-bundle", groupID, "active"), Repository: request.Repository, ResourceKind: ResourceKindMoleculeRun, ResourceID: plan.RunID, EntityEvent: cloneBundleEventPointer(activeEvent), ResultMolecule: cloneMoleculeRun(&plan.ActiveRun)}
	activeBundle.ExpectedSnapshotDigest = indexstore.DigestBytes([]byte(activeEvent.Content))
	activeBundle.LegacyResult = moleculePourResultJSON(plan.ActiveRun, groupID)

	bundles := []*MutationBundle{preparingBundle}
	rootBundle, err := p.planTask(ctx, request, groupID, plan.Root, aliases[plan.Root.TaskID], nil, proof)
	if err != nil {
		return nil, err
	}
	bundles = append(bundles, rootBundle)
	children := append([]formula.MoleculeTaskSpec(nil), plan.Children...)
	sort.Slice(children, func(i, j int) bool { return children[i].StepKey < children[j].StepKey })
	for _, child := range children {
		bundle, err := p.planTask(ctx, request, groupID, child, aliases[child.TaskID], deltas[child.TaskID].Adds, proof)
		if err != nil {
			return nil, err
		}
		bundles = append(bundles, bundle)
	}
	bundles = append(bundles, activeBundle)
	bundleIDs := make([]string, len(bundles))
	for index, bundle := range bundles {
		bundleIDs[index] = bundle.BundleID
	}
	group := &MutationGroup{GroupID: groupID, Kind: MutationGroupMoleculePour, Repository: request.Repository, ResourceID: plan.RunID, PlanDigest: plan.PlanDigest, SnapshotToken: proof.SnapshotToken, PolicyRevision: proof.PolicyRevision, Proof: proof, BundleIDs: bundleIDs, Bundles: bundles}
	group, err = canonicalMutationGroup(group)
	if err == nil {
		preparedMoleculeGroups.Store(cacheKey, cloneMutationGroup(group))
	}
	return group, err
}

func (p *MoleculeMutationPreparer) planTask(ctx context.Context, request MoleculePourRequest, groupID string, spec formula.MoleculeTaskSpec, alias string, edges []protocol.DependencyEdge, proof dependency.ValidatedMutationGroup) (*MutationBundle, error) {
	metadata := &beadspb.Metadata{Custom: map[string]string{"nip34.repo_addr": request.Repository}}
	if alias != "" {
		metadata.Custom[protocol.DisplayAliasMetadataKey] = alias
	}
	issue := &beadspb.Issue{Id: spec.TaskID, Title: spec.Title, Description: spec.Description, Status: beadspb.Status_STATUS_OPEN, Repository: request.Repository, IssueType: spec.IssueType, Epic: spec.ParentID, Queue: spec.Queue, Labels: append([]string(nil), spec.Labels...), AcceptanceCriteria: spec.AcceptanceCriteria, Created: timestamppb.New(request.At.UTC()), Updated: timestamppb.New(request.At.UTC()), Metadata: metadata}
	delta := &TaskProtocolDelta{}
	appendStringScalar := func(field protocol.TaskMutationField, value string) {
		if value == "" {
			return
		}
		raw, _ := json.Marshal(value)
		delta.Scalars = append(delta.Scalars, protocol.TaskScalarMutation{Field: field, Action: protocol.TaskScalarSet, Value: raw})
	}
	appendStringScalar(protocol.TaskFieldTemplateID, spec.TemplateID)
	appendStringScalar(protocol.TaskFieldParentID, spec.ParentID)
	appendStringScalar(protocol.TaskFieldDesign, spec.Design)
	if spec.ExpiresAt != nil {
		raw, _ := json.Marshal(*spec.ExpiresAt)
		delta.Scalars = append(delta.Scalars, protocol.TaskScalarMutation{Field: protocol.TaskFieldExpiresAt, Action: protocol.TaskScalarSet, Value: raw})
	}
	if len(spec.Skills) > 0 {
		values := append([]string(nil), spec.Skills...)
		delta.Sets = append(delta.Sets, protocol.TaskStringSetMutation{Field: protocol.TaskFieldSkills, Set: &values})
	}
	if len(spec.SpecIDs) > 0 {
		values := append([]string(nil), spec.SpecIDs...)
		delta.Sets = append(delta.Sets, protocol.TaskStringSetMutation{Field: protocol.TaskFieldSpecIDs, Set: &values})
	}
	if alias != "" {
		delta.Sets = append(delta.Sets, protocol.TaskStringSetMutation{Field: protocol.TaskFieldAliases, Adds: []string{alias}})
	}
	delta, err := normalizeTaskProtocolDelta(delta)
	if err != nil {
		return nil, err
	}
	intent := TaskMutationIntent{CommandID: groupID, Repository: request.Repository, Desired: issue, ProtocolDelta: delta, Policy: request.Policy, At: request.At.UTC()}
	if len(edges) > 0 {
		intent.DependencyDelta = &dependency.EdgeDelta{Adds: append([]protocol.DependencyEdge(nil), edges...)}
		intent.DependencySnapshotToken, intent.DependencyPolicyRevision = proof.SnapshotToken, proof.PolicyRevision
	}
	bundle, err := PlanTaskMutation(ctx, TaskMutationPlanRequest{Intent: intent, Config: p.MaterializerConfig, Signer: p.Signer, Authorization: p.Authorization})
	if err != nil {
		return nil, err
	}
	bundle.BundleID = stableMutationID("molecule-task-bundle", groupID, spec.TaskID)
	bundle.LegacyResult = mustResultJSON(taskResult(bundle.ResultIssue, compatibilityEventID(bundle)))
	return bundle, nil
}

func moleculePourResultJSON(run protocol.MoleculeRunV1, groupID string) json.RawMessage {
	gates := make([]map[string]any, 0)
	for _, edge := range run.Edges {
		if edge.GateID != "" {
			gates = append(gates, map[string]any{"gate_id": edge.GateID, "source_task_id": edge.SourceTaskID, "target": edge.TargetTaskID, "mode": edge.GateMode})
		}
	}
	sort.Slice(gates, func(i, j int) bool { return gates[i]["gate_id"].(string) < gates[j]["gate_id"].(string) })
	return mustResultJSON(map[string]any{"schema": "nostrig.molecule-pour.v1", "run_id": run.RunID, "group_id": groupID, "plan_digest": run.PlanDigest, "root_task_id": run.RootTaskID, "steps": run.Steps, "edges": run.Edges, "gates": gates})
}

func cloneMoleculeRun(run *protocol.MoleculeRunV1) *protocol.MoleculeRunV1 {
	if run == nil {
		return nil
	}
	raw, _ := json.Marshal(run)
	var out protocol.MoleculeRunV1
	_ = json.Unmarshal(raw, &out)
	return &out
}

func cloneMutationGroup(group *MutationGroup) *MutationGroup {
	if group == nil {
		return nil
	}
	raw, _ := json.Marshal(group)
	var out MutationGroup
	_ = json.Unmarshal(raw, &out)
	return &out
}
