package formula

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/protocol"
)

func TestInstantiateIsDeterministicAndBuildsRealTaskIdentities(t *testing.T) {
	source := mustDecodeJSON(t, `{
	  "schema":"manifest.formula.v1","formula_id":"release","name":"Release","category":"work",
	  "variables":[{"name":"target","type":"string","required":true}],
	  "steps":[{"key":"build","title":"Build ${target}","queue":"delivery"},{"key":"deploy","title":"Deploy ${target}"},{"key":"ship","title":"Ship ${target}"}],
	  "dependencies":[{"step":"ship","requires":"build","relation":"blocks"},{"step":"deploy","requires":"ship","relation":"blocks","gate":{"key":"approval","mode":"human"}}]
	}`)
	proto, err := Cook(context.Background(), source, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	request := PourRequest{Repository: "30617:owner:repo", Proto: proto, Bindings: map[string]json.RawMessage{"target": json.RawMessage(`"v1"`)}, InstanceKey: "release-1", Mode: protocol.MoleculeModePersistent, AtUnix: 1_700_000_000}
	first, err := Instantiate(request)
	if err != nil {
		t.Fatal(err)
	}
	request.AtUnix++
	second, err := Instantiate(request)
	if err != nil {
		t.Fatal(err)
	}
	if first.RunID != second.RunID || first.PlanDigest != second.PlanDigest || first.RunID[:4] != "mol-" {
		t.Fatalf("unstable identity: first=%s/%s second=%s/%s", first.RunID, first.PlanDigest, second.RunID, second.PlanDigest)
	}
	if first.Root.TaskID != first.RunID+"-root" || first.Root.IssueType != "epic" || first.Root.TemplateID != proto.FormulaID+"@"+proto.FormulaRevision {
		t.Fatalf("root=%#v", first.Root)
	}
	if len(first.Children) != 3 || first.Children[0].ParentID != first.Root.TaskID || !strings.HasPrefix(first.Children[0].TaskID, first.RunID+"-s-") || first.Children[0].Queue != "delivery" || first.Children[1].Queue != "work" {
		t.Fatalf("children=%#v", first.Children)
	}
	if len(first.Gates) != 1 || len(first.Edges) != 2 {
		t.Fatalf("gates=%#v edges=%#v", first.Gates, first.Edges)
	}
	var gated protocol.MoleculeEdgeBindingV1
	for _, edge := range first.Edges {
		if edge.GateID != "" {
			gated = edge
		}
	}
	if gated.GateMode != protocol.FormulaGateHuman || gated.TargetTaskID != "external:molecule:"+gated.GateID {
		t.Fatalf("gated edge=%#v", gated)
	}
	if first.PreparingRun.Lifecycle != protocol.MoleculeLifecyclePreparing || first.ActiveRun.Lifecycle != protocol.MoleculeLifecycleActive || first.ActiveRun.LifecycleRevision <= first.PreparingRun.LifecycleRevision {
		t.Fatalf("run lifecycle preparing=%#v active=%#v", first.PreparingRun, first.ActiveRun)
	}
}

func TestInstantiateRejectsIncompletePatrolAndInvalidTTL(t *testing.T) {
	work := mustDecodeJSON(t, `{"schema":"manifest.formula.v1","formula_id":"x","name":"X","category":"work","variables":[{"name":"v","type":"string","required":true}],"steps":[{"key":"a","title":"${v}"}]}`)
	proto, err := Cook(context.Background(), work, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	base := PourRequest{Repository: "repo", Proto: proto, InstanceKey: "i", Mode: protocol.MoleculeModePersistent, AtUnix: 1}
	if _, err := Instantiate(base); ErrorCode(err) != CodeVariableMissing {
		t.Fatalf("missing binding error=%v", err)
	}
	base.Mode, base.TTLSeconds, base.Bindings = protocol.MoleculeModeWisp, MinWispTTLSeconds-1, map[string]json.RawMessage{"v": json.RawMessage(`"ok"`)}
	if _, err := Instantiate(base); ErrorCode(err) != CodeLimitExceeded {
		t.Fatalf("wisp ttl error=%v", err)
	}
	base.TTLSeconds = MinWispTTLSeconds
	wisp, err := Instantiate(base)
	if err != nil {
		t.Fatal(err)
	}
	expiresAt := base.AtUnix + MinWispTTLSeconds
	if wisp.ActiveRun.Mode != protocol.MoleculeModeWisp || wisp.ActiveRun.ExpiresAt == nil || *wisp.ActiveRun.ExpiresAt != expiresAt || wisp.Root.ExpiresAt == nil || *wisp.Root.ExpiresAt != expiresAt || wisp.Children[0].ExpiresAt == nil || *wisp.Children[0].ExpiresAt != expiresAt {
		t.Fatalf("wisp expiry was not applied uniformly: %#v", wisp)
	}
	patrol := mustDecodeJSON(t, `{"schema":"manifest.formula.v1","formula_id":"p","name":"P","category":"patrol","steps":[{"key":"a","title":"A"}]}`)
	base.Proto, err = Cook(context.Background(), patrol, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	base.Mode, base.TTLSeconds, base.Bindings = protocol.MoleculeModePersistent, 0, nil
	if _, err := Instantiate(base); ErrorCode(err) != "patrol_scheduling_unsupported" {
		t.Fatalf("patrol error=%v", err)
	}
}
