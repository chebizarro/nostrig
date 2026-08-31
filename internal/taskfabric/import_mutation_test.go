package taskfabric

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
	cascontextvm "git.sharegap.net/cascadia/cascadia-go/contextvm"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func TestBeadsImportMethodsAreClosedAndPrivileged(t *testing.T) {
	wantRoles := []Role{RoleAdmin, RoleOperator, RoleMaintainer}
	plan, planOK := methodDescriptor("beads/import-plan")
	apply, applyOK := methodDescriptor("beads/import-apply")
	if !planOK || !applyOK || plan.Handler != handleBeadsImport || apply.Handler != handleBeadsImport || plan.Mutation != MutationNone || apply.Mutation != MutationImport {
		t.Fatalf("plan=%#v apply=%#v", plan, apply)
	}
	if !reflect.DeepEqual(plan.AllowedRoles, wantRoles) || !reflect.DeepEqual(apply.AllowedRoles, wantRoles) {
		t.Fatalf("roles plan=%v apply=%v", plan.AllowedRoles, apply.AllowedRoles)
	}
}

func TestBeadsRevertMethodsAreClosedAndPrivileged(t *testing.T) {
	wantRoles := []Role{RoleAdmin, RoleOperator, RoleMaintainer}
	plan, planOK := methodDescriptor("beads/revert-plan")
	apply, applyOK := methodDescriptor("beads/revert-apply")
	if !planOK || !applyOK || plan.Handler != handleBeadsRevert || apply.Handler != handleBeadsRevert || plan.Mutation != MutationNone || apply.Mutation != MutationImport {
		t.Fatalf("plan=%#v apply=%#v", plan, apply)
	}
	if !reflect.DeepEqual(plan.AllowedRoles, wantRoles) || !reflect.DeepEqual(apply.AllowedRoles, wantRoles) {
		t.Fatalf("roles plan=%v apply=%v", plan.AllowedRoles, apply.AllowedRoles)
	}
}

func TestBeadsImportPlanIsTransientButApplyIsDurableMutation(t *testing.T) {
	makeEvent := func(method string) *gonostr.Event {
		params, _ := json.Marshal(map[string]any{"repo_addr": "repo"})
		request := cascontextvm.Request{JSONRPC: cascontextvm.JSONRPCVersion, Method: method, Params: params}
		body, _ := json.Marshal(request)
		return &gonostr.Event{Content: string(body)}
	}
	if !transientPreparationMethod(makeEvent("beads/import-plan")) {
		t.Fatal("plan was not transient")
	}
	if transientPreparationMethod(makeEvent("beads/import-apply")) || !mutationMethod(makeEvent("beads/import-apply")) {
		t.Fatal("apply routing mismatch")
	}
	if !transientPreparationMethod(makeEvent("beads/revert-plan")) || transientPreparationMethod(makeEvent("beads/revert-apply")) || !mutationMethod(makeEvent("beads/revert-apply")) {
		t.Fatal("revert routing mismatch")
	}
}

func TestDecodeBeadsRevertMutationRequiresPolicyAndDeterministicBatch(t *testing.T) {
	originalBatchID := "imp-" + strings.Repeat("b", 64)
	params := map[string]any{
		"repo_addr": "repo", "resource": BeadsRevertResourceTask, "resource_id": "task-1",
		"command_id": strings.Repeat("a", 64), "generation_token": "generation-1",
		"at": time.Unix(10, 0).UTC().Format(time.RFC3339), "policy": "policy", "policy_event_id": strings.Repeat("c", 64),
		"original_batch_id": originalBatchID, "revert_batch_id": RevertBatchID("repo", originalBatchID), "plan_digest": strings.Repeat("d", 64),
	}
	request, at, err := decodeBeadsRevertMutation(params)
	if err != nil || request.Policy != "policy" || at.Unix() != 10 {
		t.Fatalf("request=%#v at=%v err=%v", request, at, err)
	}
	delete(params, "policy")
	if _, _, err := decodeBeadsRevertMutation(params); err == nil {
		t.Fatal("missing policy accepted")
	}
}

func TestReplayBasisImportIdentityMakesCommentRetryAlreadyApplied(t *testing.T) {
	metadata := &protocol.ImportMetadata{BatchID: "imp-x", Source: "beads.v1.0.3", SourceID: "comment/a/c"}
	basis := materializer.ReplayBasis{Nodes: []materializer.ReplayNode{{Context: materializer.OperationContext{Operation: protocol.Operation{Import: metadata}}}}}
	if !replayBasisContainsImport(basis, metadata) {
		t.Fatal("matching import identity was not found")
	}
	if replayBasisContainsImport(basis, &protocol.ImportMetadata{BatchID: "imp-y", Source: metadata.Source, SourceID: metadata.SourceID}) {
		t.Fatal("different batch matched")
	}
}

func TestDecodeBeadsImportMutationRequiresStableIdentity(t *testing.T) {
	params := map[string]any{"repo_addr": "repo", "resource": "task", "command_id": strings.Repeat("a", 64), "generation_token": "generation-1", "at": time.Unix(10, 0).UTC().Format(time.RFC3339),
		"import": protocol.ImportMetadata{BatchID: "imp-" + strings.Repeat("b", 64), Source: "beads.v1.0.3", SourceID: "issue/x"}}
	request, at, err := decodeBeadsImportMutation(params)
	if err != nil || request.Import.SourceID != "issue/x" || at.Unix() != 10 {
		t.Fatalf("request=%#v at=%v err=%v", request, at, err)
	}
	delete(params, "command_id")
	if _, _, err := decodeBeadsImportMutation(params); err == nil {
		t.Fatal("missing command ID accepted")
	}
}
