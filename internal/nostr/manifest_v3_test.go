package nostr

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/protocol"
)

func TestBuildManifestOperationEventCanonicalizesAndValidates(t *testing.T) {
	repository := "30617:" + strings.Repeat("a", 64) + ":manifest/repo"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	operation := protocol.Operation{
		Schema: protocol.SchemaOperationV1, Domain: protocol.DomainTask, Op: protocol.OpSetRemove,
		Repository: repository, TaskID: "task-1",
		Policy:        "30910:" + strings.Repeat("b", 64) + ":" + policyD,
		PolicyEventID: strings.Repeat("c", 64), Field: "labels", ElementID: "label",
		Parents:      []string{strings.Repeat("2", 64), strings.Repeat("1", 64)},
		ObservedAdds: []string{strings.Repeat("4", 64), strings.Repeat("3", 64)},
	}
	at := time.Unix(1_700_000_000, 0)
	first, err := BuildManifestOperationEvent(operation, at)
	if err != nil {
		t.Fatal(err)
	}
	operation.Parents[0], operation.Parents[1] = operation.Parents[1], operation.Parents[0]
	operation.ObservedAdds[0], operation.ObservedAdds[1] = operation.ObservedAdds[1], operation.ObservedAdds[0]
	second, err := BuildManifestOperationEvent(operation, at)
	if err != nil {
		t.Fatal(err)
	}
	if first.Content != second.Content || !reflect.DeepEqual(first.Tags, second.Tags) {
		t.Fatalf("permuted causal inputs produced different event\nfirst=%s %#v\nsecond=%s %#v", first.Content, first.Tags, second.Content, second.Tags)
	}
	if _, err := protocol.ValidateOperationEvent(first); err != nil {
		t.Fatal(err)
	}
}

func TestBuildManifestCheckpointEventIndexesFrozenSnapshot(t *testing.T) {
	repository := "30617:" + strings.Repeat("a", 64) + ":manifest/repo"
	policyD, _ := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	checkpoint := protocol.TaskCheckpointV3{
		Schema: protocol.SchemaTaskCheckpointV3, Repository: repository,
		Policy:        "30910:" + strings.Repeat("b", 64) + ":" + policyD,
		PolicyEventID: strings.Repeat("c", 64), ProtocolVersion: "3", MaterializerVersion: "test",
		Frontier: []string{}, FrontierDigest: protocol.FrontierDigest(nil), CompatibilityRevision: strings.Repeat("d", 64),
		Task: protocol.TaskStateV3{ID: "task-1", Title: "Task", Status: "open", StatusCategory: protocol.StatusUnstarted, Repository: repository, Assignee: "agent", ProjectIDs: []string{"p1", "p2"}},
	}
	event, err := BuildManifestCheckpointEvent(checkpoint, time.Unix(1_700_000_000, 0))
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := protocol.ValidateTaskCheckpointEvent(event)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(checkpoint)
	if event.Content != string(raw) {
		t.Fatalf("checkpoint content changed: %s", event.Content)
	}
	if decoded.Task.Assignee != "agent" || len(decoded.Task.ProjectIDs) != 2 {
		t.Fatalf("indexed fields lost: %#v", decoded.Task)
	}
}
