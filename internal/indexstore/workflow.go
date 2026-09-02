package indexstore

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// WorkflowConfigurationKey is the logical identity of one workflow
// configuration: the repository it is anchored in and the scope it governs.
//
// The scope, not the entity coordinate, is the key. A repository or a team has
// exactly one effective configuration, so two authorized authors writing the
// same scope are competing revisions of one row rather than two independent
// configurations with no precedence between them.
type WorkflowConfigurationKey struct {
	Repository string `json:"repository"`
	Scope      string `json:"scope"`
}

// WorkflowConfigurationRecord is the generation-scoped projection of one
// caller-signed workflow-configuration entity.
//
// The typed configuration and its canonical JSON are both retained: the typed
// form is what the mutation path reads, and the canonical bytes are what a
// digest and an equality check are taken over.
type WorkflowConfigurationRecord struct {
	Key                             WorkflowConfigurationKey         `json:"key"`
	Coordinate                      string                           `json:"coordinate"`
	ProjectionGeneration            string                           `json:"projection_generation"`
	Configuration                   protocol.WorkflowConfigurationV1 `json:"configuration"`
	ConfigurationJSON               json.RawMessage                  `json:"configuration_json"`
	EventID                         string                           `json:"event_id"`
	PreviousEventID                 string                           `json:"previous_event_id,omitempty"`
	Author                          string                           `json:"author"`
	CreatedAt                       int64                            `json:"created_at"`
	Policy                          string                           `json:"policy"`
	PolicyEventID                   string                           `json:"policy_event_id"`
	CanonicalDataDigest             string                           `json:"canonical_data_digest"`
	AuthorizationEvidenceCoordinate string                           `json:"authorization_evidence_coordinate,omitempty"`
	Completeness                    Completeness                     `json:"completeness"`
	Reason                          ReasonCode                       `json:"reason,omitempty"`
	ProjectionDigest                string                           `json:"projection_digest"`
	RowRevision                     uint64                           `json:"row_revision"`
}

// WorkflowConfigurationQuery selects projected configurations. An empty Scope
// lists every configuration in the repository; an exact EventID selects one
// retained revision rather than the current projection.
type WorkflowConfigurationQuery struct {
	Repository string `json:"repository"`
	Scope      string `json:"scope,omitempty"`
	Team       string `json:"team,omitempty"`
	EventID    string `json:"event_id,omitempty"`
	Limit      int    `json:"limit,omitempty"`
}

// CanonicalWorkflowConfigurationRecord validates and normalizes one workflow
// row. The typed configuration, its canonical JSON, the entity coordinate, and
// the projection key must all describe the same configuration; a row that
// disagrees with itself is refused rather than stored.
func CanonicalWorkflowConfigurationRecord(input WorkflowConfigurationRecord) (WorkflowConfigurationRecord, error) {
	out := input
	canonical, err := protocol.CanonicalWorkflowConfigurationV1(input.Configuration)
	if err != nil {
		return WorkflowConfigurationRecord{}, err
	}
	scope, err := canonical.Scope()
	if err != nil {
		return WorkflowConfigurationRecord{}, err
	}
	if scope != input.Key.Scope {
		return WorkflowConfigurationRecord{}, fmt.Errorf("workflow configuration scope does not match projection key")
	}
	if canonical.Repository != input.Key.Repository {
		return WorkflowConfigurationRecord{}, fmt.Errorf("workflow configuration repository does not match projection key")
	}
	coordinate, err := protocol.WorkflowConfigurationCoordinate(input.Author, scope)
	if err != nil {
		return WorkflowConfigurationRecord{}, err
	}
	if input.Coordinate != "" && input.Coordinate != coordinate {
		return WorkflowConfigurationRecord{}, fmt.Errorf("workflow configuration identity does not match projection key")
	}
	out.Coordinate = coordinate
	if !lowerHexEventID(input.EventID) {
		return WorkflowConfigurationRecord{}, fmt.Errorf("workflow configuration event id must be a lowercase event ID")
	}
	if input.PreviousEventID != "" && input.PreviousEventID != canonical.PreviousEventID {
		return WorkflowConfigurationRecord{}, fmt.Errorf("workflow configuration previous event disagrees with its payload")
	}
	out.PreviousEventID = canonical.PreviousEventID
	if input.Policy != "" && input.Policy != canonical.Policy {
		return WorkflowConfigurationRecord{}, fmt.Errorf("workflow configuration policy disagrees with its payload")
	}
	if input.PolicyEventID != "" && input.PolicyEventID != canonical.PolicyEventID {
		return WorkflowConfigurationRecord{}, fmt.Errorf("workflow configuration policy revision disagrees with its payload")
	}
	out.Policy, out.PolicyEventID = canonical.Policy, canonical.PolicyEventID
	out.Configuration = canonical
	if out.ConfigurationJSON, err = canonicalPayloadJSON(canonical, input.ConfigurationJSON, "workflow configuration"); err != nil {
		return WorkflowConfigurationRecord{}, err
	}
	out.CanonicalDataDigest = DigestBytes(out.ConfigurationJSON)
	if out.Completeness == "" {
		out.Completeness = CompletenessComplete
	}
	out.ProjectionDigest = teamPolicyDigest("workflow-configuration", out.Key, out.EventID, out.Author, out.CreatedAt,
		out.CanonicalDataDigest, out.AuthorizationEvidenceCoordinate, out.Completeness, out.Reason, []string{
			"coordinate=" + out.Coordinate,
			"previous=" + out.PreviousEventID,
			"policy=" + out.Policy + "@" + out.PolicyEventID,
		})
	return out, nil
}

func lowerHexEventID(value string) bool {
	if len(value) != 64 || value != strings.ToLower(value) {
		return false
	}
	for index := 0; index < len(value); index++ {
		c := value[index]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// Clone returns a defensive copy of a record. Callers of a read transaction
// must never be able to mutate projected state through a returned slice.
func (r WorkflowConfigurationRecord) Clone() WorkflowConfigurationRecord {
	out := r
	out.ConfigurationJSON = append(json.RawMessage(nil), r.ConfigurationJSON...)
	out.Configuration.States = append([]protocol.WorkflowStateDefinition(nil), r.Configuration.States...)
	out.Configuration.Priorities = append([]protocol.WorkflowPriorityDefinition(nil), r.Configuration.Priorities...)
	out.Configuration.Labels = append([]protocol.WorkflowLabelDefinition(nil), r.Configuration.Labels...)
	out.Configuration.LabelGroups = append([]protocol.WorkflowLabelGroup(nil), r.Configuration.LabelGroups...)
	for index := range out.Configuration.LabelGroups {
		out.Configuration.LabelGroups[index].LabelIDs = append([]string(nil), r.Configuration.LabelGroups[index].LabelIDs...)
	}
	out.Configuration.Transitions = append([]protocol.WorkflowTransition(nil), r.Configuration.Transitions...)
	for index := range out.Configuration.Transitions {
		out.Configuration.Transitions[index].Actors = append([]protocol.WorkflowActorRequirement(nil), r.Configuration.Transitions[index].Actors...)
	}
	return out
}
