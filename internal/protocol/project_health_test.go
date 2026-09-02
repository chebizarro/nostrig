package protocol

import (
	"encoding/json"
	"strings"
	"testing"
)

const projectHealthCreatedAt = 1_700_000_000

func (f projectFixture) healthOperation(t *testing.T, parents ...string) (Operation, ProjectHealthAppendV1) {
	t.Helper()
	sorted := append([]string(nil), parents...)
	for index := 1; index < len(sorted); index++ {
		if sorted[index-1] > sorted[index] {
			t.Fatalf("test parents must be sorted: %v", parents)
		}
	}
	payload := ProjectHealthAppendV1{
		Schema: SchemaProjectHealthAppendV1, Project: f.coordinate,
		ProjectEventID: strings.Repeat("d", 64), Health: ProjectHealthAtRisk,
		Narrative: "integration slipped a week", RecordedAt: projectHealthCreatedAt,
		PreviousFrontierDigest: FrontierDigest(sorted),
	}
	value, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	operation := Operation{
		Schema: SchemaOperationV1, Domain: DomainProjectHealth, Op: OpProjectHealthAppend,
		Repository: f.repository, Policy: f.policy, PolicyEventID: f.policyEvent,
		Targets: []string{f.coordinate}, Parents: sorted, Value: value,
	}
	return operation, payload
}

func TestCanonicalProjectHealthAppendAcceptsAWellFormedUpdate(t *testing.T) {
	f := newProjectFixture(t)
	operation, want := f.healthOperation(t)
	got, canonical, err := CanonicalProjectHealthAppend(&operation, projectHealthCreatedAt)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("payload = %#v, want %#v", got, want)
	}
	var reparsed ProjectHealthAppendV1
	if err := json.Unmarshal(canonical, &reparsed); err != nil {
		t.Fatal(err)
	}
	if reparsed != want {
		t.Fatalf("canonical bytes decode to %#v", reparsed)
	}

	// The frontier digest is a claim about the parents, so a real parent set
	// must produce a matching digest rather than the empty one.
	withParents, _ := f.healthOperation(t, strings.Repeat("1", 64), strings.Repeat("2", 64))
	if _, _, err := CanonicalProjectHealthAppend(&withParents, projectHealthCreatedAt); err != nil {
		t.Fatalf("a parented update was refused: %v", err)
	}
}

func TestCanonicalProjectHealthAppendRefusesMalformedUpdates(t *testing.T) {
	f := newProjectFixture(t)
	other, err := ProjectCoordinate(EntityProject, f.owner, f.repository, "other")
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := ProjectCoordinate(EntityProject, f.owner, f.otherRepo, "elsewhere")
	if err != nil {
		t.Fatal(err)
	}

	mutateValue := func(operation *Operation, mutate func(*ProjectHealthAppendV1)) {
		var payload ProjectHealthAppendV1
		if err := json.Unmarshal(operation.Value, &payload); err != nil {
			t.Fatal(err)
		}
		mutate(&payload)
		encoded, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		operation.Value = encoded
	}

	cases := map[string]func(*Operation){
		"wrong domain":      func(o *Operation) { o.Domain = DomainTask },
		"wrong operation":   func(o *Operation) { o.Op = OpCommentAppend },
		"carries a task id": func(o *Operation) { o.TaskID = "task-1" },
		"carries a field":   func(o *Operation) { o.Field = "status" },
		"carries a base checkpoint": func(o *Operation) {
			o.BaseCheckpoint = "30911:" + f.owner + ":task:x:y"
		},
		"carries an element id": func(o *Operation) { o.ElementID = "element" },
		"carries an edge id":    func(o *Operation) { o.EdgeID = "edge" },
		"no target":             func(o *Operation) { o.Targets = nil },
		"two targets":           func(o *Operation) { o.Targets = []string{f.coordinate, other} },
		"target is not a project": func(o *Operation) {
			o.Targets = []string{f.repository}
		},
		"target in another repository": func(o *Operation) { o.Targets = []string{foreign} },
		"no value":                     func(o *Operation) { o.Value = nil },
		"project disagrees with target": func(o *Operation) {
			mutateValue(o, func(p *ProjectHealthAppendV1) { p.Project = other })
		},
		"unknown schema": func(o *Operation) {
			mutateValue(o, func(p *ProjectHealthAppendV1) { p.Schema = "manifest.project-health-append.v2" })
		},
		"revision is not an event id": func(o *Operation) {
			mutateValue(o, func(p *ProjectHealthAppendV1) { p.ProjectEventID = "revision" })
		},
		"unknown health": func(o *Operation) {
			mutateValue(o, func(p *ProjectHealthAppendV1) { p.Health = "green" })
		},
		"empty narrative": func(o *Operation) {
			mutateValue(o, func(p *ProjectHealthAppendV1) { p.Narrative = "" })
		},
		"untrimmed narrative": func(o *Operation) {
			mutateValue(o, func(p *ProjectHealthAppendV1) { p.Narrative = " slipped " })
		},
		"oversized narrative": func(o *Operation) {
			mutateValue(o, func(p *ProjectHealthAppendV1) {
				p.Narrative = strings.Repeat("x", MaxProjectHealthNarrativeBytes+1)
			})
		},
		"recorded_at disagrees with created_at": func(o *Operation) {
			mutateValue(o, func(p *ProjectHealthAppendV1) { p.RecordedAt = projectHealthCreatedAt + 1 })
		},
		"frontier digest disagrees with parents": func(o *Operation) {
			mutateValue(o, func(p *ProjectHealthAppendV1) {
				p.PreviousFrontierDigest = FrontierDigest([]string{strings.Repeat("1", 64)})
			})
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			operation, _ := f.healthOperation(t)
			mutate(&operation)
			if _, _, err := CanonicalProjectHealthAppend(&operation, projectHealthCreatedAt); err == nil {
				t.Fatalf("accepted %s", name)
			}
		})
	}

	operation, _ := f.healthOperation(t)
	if _, _, err := CanonicalProjectHealthAppend(&operation, 0); err == nil {
		t.Fatal("a non-positive created_at was accepted")
	}
	if _, _, err := CanonicalProjectHealthAppend(nil, projectHealthCreatedAt); err == nil {
		t.Fatal("a nil operation was accepted")
	}
}

// The typed value replaces the generic "some value is required" fallback, which
// reserved this operation name without constraining it at all.
func TestProjectHealthAppendIsDispatchedBeforeTheGenericFallback(t *testing.T) {
	f := newProjectFixture(t)
	operation, _ := f.healthOperation(t)
	operation.Value = json.RawMessage(`{"state":"green"}`)
	if err := validateOperationShape(&operation, f.owner, projectHealthCreatedAt); err == nil {
		t.Fatal("an untyped project-health value satisfied the generic fallback")
	}

	valid, _ := f.healthOperation(t)
	if err := validateOperationShape(&valid, f.owner, projectHealthCreatedAt); err != nil {
		t.Fatalf("a valid project-health value was refused: %v", err)
	}
}

// The membership convention is one coordinate in three places. Each is read by
// a different consumer, so any two disagreeing would make a task discoverable
// under one project while counting toward another.
func TestProjectMembershipOperationRequiresOneCoordinateEverywhere(t *testing.T) {
	f := newProjectFixture(t)
	other, err := ProjectCoordinate(EntityProject, f.owner, f.repository, "other")
	if err != nil {
		t.Fatal(err)
	}
	value, err := json.Marshal(f.coordinate)
	if err != nil {
		t.Fatal(err)
	}
	base := func() Operation {
		return Operation{
			Schema: SchemaOperationV1, Domain: DomainTask, Op: OpSetAdd, TaskID: "task-1",
			Repository: f.repository, Policy: f.policy, PolicyEventID: f.policyEvent,
			Field: ProjectMembershipField, ElementID: f.coordinate,
			Targets: []string{f.coordinate}, Value: value,
		}
	}
	add := base()
	if err := ValidateProjectMembershipOperation(&add); err != nil {
		t.Fatalf("a well-formed membership add was refused: %v", err)
	}

	remove := base()
	remove.Op, remove.Value = OpSetRemove, nil
	remove.ObservedAdds = []string{strings.Repeat("1", 64)}
	if err := ValidateProjectMembershipOperation(&remove); err != nil {
		t.Fatalf("a well-formed membership remove was refused: %v", err)
	}

	for name, mutate := range map[string]func(*Operation){
		"element id is not a coordinate": func(o *Operation) { o.ElementID = "roadmap" },
		"element id in another repository": func(o *Operation) {
			foreign, coordErr := ProjectCoordinate(EntityProject, f.owner, f.otherRepo, "elsewhere")
			if coordErr != nil {
				t.Fatal(coordErr)
			}
			o.ElementID, o.Targets = foreign, []string{foreign}
		},
		"target disagrees":      func(o *Operation) { o.Targets = []string{other} },
		"no target":             func(o *Operation) { o.Targets = nil },
		"two targets":           func(o *Operation) { o.Targets = []string{f.coordinate, other} },
		"value disagrees":       func(o *Operation) { o.Value = json.RawMessage(`"` + other + `"`) },
		"value is not a string": func(o *Operation) { o.Value = json.RawMessage(`{"coordinate":"x"}`) },
		"wrong operation":       func(o *Operation) { o.Op = OpFieldSet },
	} {
		t.Run(name, func(t *testing.T) {
			operation := base()
			mutate(&operation)
			if err := ValidateProjectMembershipOperation(&operation); err == nil {
				t.Fatalf("accepted %s", name)
			}
		})
	}

	removeWithValue := base()
	removeWithValue.Op = OpSetRemove
	if err := ValidateProjectMembershipOperation(&removeWithValue); err == nil {
		t.Fatal("a membership remove carried a redundant value")
	}
}
