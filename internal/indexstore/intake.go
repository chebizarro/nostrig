package indexstore

import (
	"encoding/json"
	"fmt"
	"sort"

	"github.com/chebizarro/nostrig/internal/intake"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/tasktemplate"
)

// IntakeRequestKey is the logical identity of one intake request: the full
// coordinate, decomposed.
//
// The submitter is part of the key, unlike a saved view's, and that is the
// whole point of the family. An intake request is authored by whoever is
// asking -- possibly somebody with no grant and no relationship to this
// repository -- so two submitters using the same content-derived id are two
// requests a relay serves side by side, not two claims on one row.
type IntakeRequestKey struct {
	Repository string `json:"repository"`
	Submitter  string `json:"submitter"`
	IntakeID   string `json:"intake_id"`
}

// IntakeRequestKeyForCoordinate decomposes an intake coordinate into its key.
func IntakeRequestKeyForCoordinate(coordinate string) (IntakeRequestKey, error) {
	submitter, repository, intakeID, err := protocol.ParseIntakeRequestCoordinate(coordinate)
	if err != nil {
		return IntakeRequestKey{}, err
	}
	return IntakeRequestKey{Repository: repository, Submitter: submitter, IntakeID: intakeID}, nil
}

// Coordinate rebuilds the addressable coordinate this key came from.
func (k IntakeRequestKey) Coordinate() (string, error) {
	return protocol.IntakeRequestCoordinate(k.Submitter, k.Repository, k.IntakeID)
}

// IntakeRequestRecord is one retained kind-30910 intake request revision.
//
// Several revisions share a coordinate whenever a submitter re-signs the same
// words, and they are deliberately not merged: created_at drives the SLA clock
// and the nonce carries the proof of work, so the losing revisions stay
// retained both as audit and because a triage decision may have pinned one.
//
// No admission result is stored here. Admission is a conclusion about the
// policy in force, and freezing it into the revision row would make an owner
// reopening intake unable to re-admit a request they already have. What is
// stored is the immutable evidence admission is derived *from*.
type IntakeRequestRecord struct {
	Key                  IntakeRequestKey         `json:"key"`
	Coordinate           string                   `json:"coordinate"`
	ProjectionGeneration string                   `json:"projection_generation"`
	Request              protocol.IntakeRequestV1 `json:"request"`
	RequestJSON          json.RawMessage          `json:"request_json"`
	EventID              string                   `json:"event_id"`
	Author               string                   `json:"author"`
	CreatedAt            int64                    `json:"created_at"`
	// DeclaredDifficultyBits is the NIP-13 target the event committed to, and
	// HasProofOfWork distinguishes "declared zero" from "declared nothing".
	HasProofOfWork         bool   `json:"has_proof_of_work,omitempty"`
	DeclaredDifficultyBits int    `json:"declared_difficulty_bits,omitempty"`
	Policy                 string `json:"policy"`
	PolicyEventID          string `json:"policy_event_id"`

	CanonicalDataDigest             string       `json:"canonical_data_digest"`
	AuthorizationEvidenceCoordinate string       `json:"authorization_evidence_coordinate,omitempty"`
	Completeness                    Completeness `json:"completeness"`
	Reason                          ReasonCode   `json:"reason,omitempty"`
	ProjectionDigest                string       `json:"projection_digest"`
	RowRevision                     uint64       `json:"row_revision"`
}

// Evidence rebuilds the admission evidence of this revision.
func (r IntakeRequestRecord) Evidence() protocol.IntakeEventEvidenceV1 {
	evidence := protocol.IntakeEventEvidenceV1{Author: r.Author, EventID: r.EventID}
	if r.HasProofOfWork {
		evidence.NonceTargets = []int{r.DeclaredDifficultyBits}
	}
	return evidence
}

// Clone returns a defensive copy.
func (r IntakeRequestRecord) Clone() IntakeRequestRecord {
	out := r
	out.RequestJSON = append(json.RawMessage(nil), r.RequestJSON...)
	out.Request.Form.Fields = append([]protocol.IntakeFormFieldV1(nil), r.Request.Form.Fields...)
	return out
}

// IntakeConfigurationRecord is one retained owner-signed intake configuration.
//
// Requests pin the exact revision they read their window from, so the
// configuration cannot keep only the current replaceable winner: a deadline has
// to stay answerable after the owner has moved on.
type IntakeConfigurationRecord struct {
	Repository           string                         `json:"repository"`
	ProjectionGeneration string                         `json:"projection_generation"`
	Configuration        protocol.IntakeConfigurationV1 `json:"configuration"`
	ConfigurationJSON    json.RawMessage                `json:"configuration_json"`
	EventID              string                         `json:"event_id"`
	Author               string                         `json:"author"`
	CreatedAt            int64                          `json:"created_at"`

	CanonicalDataDigest             string       `json:"canonical_data_digest"`
	AuthorizationEvidenceCoordinate string       `json:"authorization_evidence_coordinate,omitempty"`
	Completeness                    Completeness `json:"completeness"`
	Reason                          ReasonCode   `json:"reason,omitempty"`
	ProjectionDigest                string       `json:"projection_digest"`
	RowRevision                     uint64       `json:"row_revision"`
}

// Clone returns a defensive copy.
func (r IntakeConfigurationRecord) Clone() IntakeConfigurationRecord {
	out := r
	out.ConfigurationJSON = append(json.RawMessage(nil), r.ConfigurationJSON...)
	out.Configuration.SLAPolicies = append([]protocol.IntakeSLAPolicyV1(nil), r.Configuration.SLAPolicies...)
	return out
}

// IntakeDecisionRecord is one retained kind-1900 triage operation.
type IntakeDecisionRecord struct {
	Repository           string                    `json:"repository"`
	ProjectionGeneration string                    `json:"projection_generation"`
	EventID              string                    `json:"event_id"`
	Intake               string                    `json:"intake"`
	IntakeEventID        string                    `json:"intake_event_id"`
	Op                   protocol.OperationName    `json:"op"`
	Decision             protocol.IntakeDecisionV1 `json:"decision"`
	DecisionJSON         json.RawMessage           `json:"decision_json"`
	Author               string                    `json:"author"`
	CreatedAt            int64                     `json:"created_at"`
	Parents              []string                  `json:"parents,omitempty"`
	Policy               string                    `json:"policy"`
	PolicyEventID        string                    `json:"policy_event_id"`
	Grant                string                    `json:"grant,omitempty"`

	// LinkedTask and MergedInto are denormalized for reverse lookup: "what did
	// this task come from" and "what merged into this" are questions a triage
	// UI asks constantly, and answering them by decoding every triage event
	// would make the index pointless.
	LinkedTask string `json:"linked_task,omitempty"`
	MergedInto string `json:"merged_into,omitempty"`

	CanonicalDataDigest             string           `json:"canonical_data_digest"`
	AuthorizationEvidenceCoordinate string           `json:"authorization_evidence_coordinate,omitempty"`
	Disposition                     EventDisposition `json:"disposition"`
	Completeness                    Completeness     `json:"completeness"`
	Reason                          ReasonCode       `json:"reason,omitempty"`
	ProjectionDigest                string           `json:"projection_digest"`
}

// Clone returns a defensive copy.
func (r IntakeDecisionRecord) Clone() IntakeDecisionRecord {
	out := r
	out.DecisionJSON = append(json.RawMessage(nil), r.DecisionJSON...)
	out.Parents = append([]string(nil), r.Parents...)
	if r.Decision.MergeTarget != nil {
		target := *r.Decision.MergeTarget
		out.Decision.MergeTarget = &target
	}
	if r.Decision.RouteTarget != nil {
		target := *r.Decision.RouteTarget
		out.Decision.RouteTarget = &target
	}
	return out
}

// IntakeTriageRecord is the folded projection of one intake: the state triage
// reached, the disposition in force, and every dimension of evidence that went
// into both.
type IntakeTriageRecord struct {
	Key                  IntakeRequestKey `json:"key"`
	Coordinate           string           `json:"coordinate"`
	ProjectionGeneration string           `json:"projection_generation"`

	HasRequest        bool     `json:"has_request"`
	CurrentEventID    string   `json:"current_event_id,omitempty"`
	Submitter         string   `json:"submitter,omitempty"`
	SubmittedAt       int64    `json:"submitted_at,omitempty"`
	RetainedRevisions []string `json:"retained_revisions,omitempty"`

	// Title and Source are the current revision's own description of itself,
	// projected so a triager reading a list can tell one submission from
	// another without fetching every request event back.
	//
	// Both are omitempty, so a coordinate with no observed request projects
	// byte-identically to one built before these fields existed. Source is
	// descriptive rather than authorizing: admission is derived from evidence.
	Title  string                  `json:"title,omitempty"`
	Source protocol.IntakeSourceV1 `json:"source,omitempty"`

	// BaselineDisposition is what the policy in force says on its own;
	// Disposition is what stands after any triager override. Both are kept so a
	// reader can see that a quarantine was a moderator's decision rather than
	// the rule, or the other way round.
	BaselineDisposition protocol.IntakeDispositionV1       `json:"baseline_disposition,omitempty"`
	BaselineReasons     []protocol.IntakeAdmissionReasonV1 `json:"baseline_reasons,omitempty"`
	Disposition         protocol.IntakeDispositionV1       `json:"disposition,omitempty"`
	DispositionEventID  string                             `json:"disposition_event_id,omitempty"`
	// AppliedPolicyEventID is the exact policy revision admission was derived
	// against, so a difference between two projections is attributable rather
	// than mysterious.
	AppliedPolicyEventID string `json:"applied_policy_event_id,omitempty"`

	State        protocol.IntakeStateV1        `json:"state"`
	StateEventID string                        `json:"state_event_id,omitempty"`
	LinkedTask   string                        `json:"linked_task,omitempty"`
	MergeTarget  *protocol.IntakeMergeTargetV1 `json:"merge_target,omitempty"`
	SnoozeUntil  int64                         `json:"snooze_until,omitempty"`
	RouteTarget  *protocol.IntakeRouteTargetV1 `json:"route_target,omitempty"`

	AppliedEventIDs  []string `json:"applied_event_ids,omitempty"`
	PendingEventIDs  []string `json:"pending_event_ids,omitempty"`
	RejectedEventIDs []string `json:"rejected_event_ids,omitempty"`
	AppliedFrontier  []string `json:"applied_frontier,omitempty"`
	ObservedFrontier []string `json:"observed_frontier,omitempty"`
	History          []string `json:"history,omitempty"`

	SLA                  intake.SLAStatus    `json:"sla"`
	EvidenceCompleteness intake.Completeness `json:"evidence_completeness"`

	// FormConformance is the derived answer to "do this request's answers match
	// the form definition it pinned", present exactly when the current revision
	// pinned one. It is a pointer so a repository that uses no form templates
	// projects byte-identically to one built before templates existed.
	//
	// It is evidence, not a disposition. A request whose answers do not match
	// its definition is still a signed request from somebody outside the writer
	// list, and the intake contract's whole shape -- quarantine, never drop --
	// depends on that staying true. What conformance changes is what a triager
	// is told and what the conversion path will agree to do, not whether the
	// submission exists.
	FormConformance *IntakeFormConformance `json:"form_conformance,omitempty"`

	Completeness     Completeness `json:"completeness"`
	Reason           ReasonCode   `json:"reason,omitempty"`
	ProjectionDigest string       `json:"projection_digest"`
	RowRevision      uint64       `json:"row_revision"`
}

// IntakeFormConformance is the projected result of validating one request's
// answers against the exact form definition it pinned.
//
// Every field here is derived. Nothing in it is added to the request's signed
// bytes, and nothing in it is read from a template revision other than the one
// the request named: the outcome is `incomplete` when that exact revision
// cannot be resolved, and there is no path in this projection that substitutes
// the current one.
type IntakeFormConformance struct {
	Outcome            tasktemplate.FormOutcome `json:"outcome"`
	Reason             string                   `json:"reason,omitempty"`
	FieldKey           string                   `json:"field_key,omitempty"`
	TemplateCoordinate string                   `json:"template_coordinate,omitempty"`
	TemplateEventID    string                   `json:"template_event_id,omitempty"`
	TemplateDigest     string                   `json:"template_digest,omitempty"`
	// AnswersDigest commits to the effective answers -- what the requester
	// stated plus the definition's defaults -- so two readers can agree they
	// derived the same view without storing the view twice.
	AnswersDigest string `json:"answers_digest,omitempty"`
}

// Proven reports whether conformance was settled either way. An unproven
// outcome is not a failure: the pinned definition may still arrive.
func (c IntakeFormConformance) Proven() bool {
	return c.Outcome == tasktemplate.FormComplete || c.Outcome == tasktemplate.FormInvalid
}

// Quarantined reports whether ordinary listing should omit this intake.
func (r IntakeTriageRecord) Quarantined() bool {
	return r.Disposition == protocol.IntakeDispositionQuarantined
}

// Clone returns a defensive copy.
func (r IntakeTriageRecord) Clone() IntakeTriageRecord {
	out := r
	out.RetainedRevisions = append([]string(nil), r.RetainedRevisions...)
	out.BaselineReasons = append([]protocol.IntakeAdmissionReasonV1(nil), r.BaselineReasons...)
	out.AppliedEventIDs = append([]string(nil), r.AppliedEventIDs...)
	out.PendingEventIDs = append([]string(nil), r.PendingEventIDs...)
	out.RejectedEventIDs = append([]string(nil), r.RejectedEventIDs...)
	out.AppliedFrontier = append([]string(nil), r.AppliedFrontier...)
	out.ObservedFrontier = append([]string(nil), r.ObservedFrontier...)
	out.History = append([]string(nil), r.History...)
	if r.MergeTarget != nil {
		target := *r.MergeTarget
		out.MergeTarget = &target
	}
	if r.RouteTarget != nil {
		target := *r.RouteTarget
		out.RouteTarget = &target
	}
	if r.FormConformance != nil {
		conformance := *r.FormConformance
		out.FormConformance = &conformance
	}
	return out
}

// IntakeDispositionFilter selects which dispositions a listing returns.
//
// Its zero value is invalid on purpose. Defaulting to admitted-only would look
// like a safety default while actually being a way to omit quarantined rows
// from a rebuild, an audit, or a triager's own queue by forgetting to ask; and
// the store is explicitly not the authorization boundary, so a "safe" default
// here would buy nothing and hide omissions in both directions. Requiring the
// caller to state what it wants catches the mistake at the call site.
type IntakeDispositionFilter string

const (
	IntakeDispositionFilterUnspecified IntakeDispositionFilter = ""
	IntakeDispositionFilterAdmitted    IntakeDispositionFilter = "admitted"
	IntakeDispositionFilterQuarantined IntakeDispositionFilter = "quarantined"
	IntakeDispositionFilterAll         IntakeDispositionFilter = "all"
)

func (f IntakeDispositionFilter) Valid() bool {
	switch f {
	case IntakeDispositionFilterAdmitted, IntakeDispositionFilterQuarantined, IntakeDispositionFilterAll:
		return true
	default:
		return false
	}
}

// AdmitsRecord reports whether one projected intake passes a query's
// disposition predicate, including the own-submitter widening.
func (q IntakeRequestQuery) AdmitsRecord(disposition protocol.IntakeDispositionV1, submitter string) bool {
	if q.OrSubmitter != "" && q.OrSubmitter == submitter {
		return true
	}
	return q.Disposition.Admits(disposition)
}

// Admits reports whether a disposition passes this filter. An intake whose
// admission is unresolved has no disposition at all, and it is admitted by
// neither the admitted nor the quarantined filter -- "we could not tell" must
// not be listed as either answer.
func (f IntakeDispositionFilter) Admits(disposition protocol.IntakeDispositionV1) bool {
	switch f {
	case IntakeDispositionFilterAll:
		return true
	case IntakeDispositionFilterAdmitted:
		return disposition == protocol.IntakeDispositionAdmitted
	case IntakeDispositionFilterQuarantined:
		return disposition == protocol.IntakeDispositionQuarantined
	default:
		return false
	}
}

// IntakeRequestQuery selects projected intakes or retained revisions.
type IntakeRequestQuery struct {
	Repository string `json:"repository"`
	// Submitter restricts to one author. It is a listing filter, never an
	// authorization: visibility is decided above this layer.
	Submitter  string `json:"submitter,omitempty"`
	Coordinate string `json:"coordinate,omitempty"`
	EventID    string `json:"event_id,omitempty"`
	// Disposition must be stated. See IntakeDispositionFilter.
	Disposition IntakeDispositionFilter `json:"disposition"`
	// OrSubmitter widens the disposition filter with "or this submitter's own",
	// as one predicate rather than as a second query.
	//
	// It is one predicate because pagination has to be correct: two queries
	// each applying their own limit return overlapping rows, in the wrong
	// order, with page boundaries that cannot be reassembled afterwards -- and
	// a caller that unioned them would leak the quarantined population through
	// its own totals.
	OrSubmitter string                 `json:"or_submitter,omitempty"`
	State       protocol.IntakeStateV1 `json:"state,omitempty"`
	LinkedTask  string                 `json:"linked_task,omitempty"`
	Limit       int                    `json:"limit,omitempty"`
}

// Validate refuses a query that never said which dispositions it wanted.
func (q IntakeRequestQuery) Validate() error {
	if q.Repository == "" {
		return fmt.Errorf("intake query requires a repository")
	}
	if !q.Disposition.Valid() {
		return fmt.Errorf("intake query must state a disposition filter; %q is not one", q.Disposition)
	}
	if q.State != "" && !q.State.Valid() {
		return fmt.Errorf("unknown intake state %q", q.State)
	}
	return nil
}

// IntakeDecisionQuery selects retained triage decisions.
type IntakeDecisionQuery struct {
	Repository string `json:"repository"`
	Intake     string `json:"intake,omitempty"`
	EventID    string `json:"event_id,omitempty"`
	LinkedTask string `json:"linked_task,omitempty"`
	MergedInto string `json:"merged_into,omitempty"`
	Limit      int    `json:"limit,omitempty"`
}

// IntakeConfigurationQuery selects the current configuration or one retained
// revision.
type IntakeConfigurationQuery struct {
	Repository string `json:"repository"`
	EventID    string `json:"event_id,omitempty"`
	Limit      int    `json:"limit,omitempty"`
}

// IntakePolicySnapshot is the exact repository policy revision one intake
// projection pass derived admission against.
//
// It is persisted rather than resolved per row because admission must not be
// able to differ within one generation. Resolving a cached policy independently
// for every request would let a cache expiry halfway through a rebuild leave
// some requests judged under the old policy and some under the new one, with no
// corpus change for the rebuild comparison to notice.
type IntakePolicySnapshot struct {
	Repository           string                    `json:"repository"`
	ProjectionGeneration string                    `json:"projection_generation"`
	Policy               string                    `json:"policy"`
	PolicyEventID        string                    `json:"policy_event_id"`
	Settings             protocol.RepositoryPolicy `json:"settings"`
	SettingsJSON         json.RawMessage           `json:"settings_json"`
	SettingsDigest       string                    `json:"settings_digest"`
	// ResolvedAt is operational metadata and is deliberately excluded from the
	// digest and from rebuild comparison.
	ResolvedAt int64 `json:"resolved_at"`
}

// Applied rebuilds the protocol-level applied policy this snapshot stands for.
func (s IntakePolicySnapshot) Applied() protocol.AppliedRepositoryPolicyV1 {
	return protocol.AppliedRepositoryPolicyV1{
		Repository: s.Repository, Policy: s.Policy,
		PolicyEventID: s.PolicyEventID, Settings: s.Settings,
	}
}

// CanonicalIntakePolicySnapshot validates and normalizes one snapshot.
func CanonicalIntakePolicySnapshot(input IntakePolicySnapshot) (IntakePolicySnapshot, error) {
	out := input
	if err := out.Applied().Validate(); err != nil {
		return IntakePolicySnapshot{}, err
	}
	encoded, err := canonicalPayloadJSON(out.Settings, input.SettingsJSON, "intake policy snapshot")
	if err != nil {
		return IntakePolicySnapshot{}, err
	}
	out.SettingsJSON = encoded
	out.SettingsDigest = DigestBytes(encoded)
	return out, nil
}

// CanonicalIntakeRequestRecord validates and normalizes one request revision.
func CanonicalIntakeRequestRecord(input IntakeRequestRecord) (IntakeRequestRecord, error) {
	out := input
	canonical, err := protocol.CanonicalIntakeRequestV1(input.Request)
	if err != nil {
		return IntakeRequestRecord{}, err
	}
	coordinate, err := protocol.IntakeRequestCoordinate(input.Author, canonical.Repository, canonical.IntakeID)
	if err != nil {
		return IntakeRequestRecord{}, err
	}
	key, err := IntakeRequestKeyForCoordinate(coordinate)
	if err != nil {
		return IntakeRequestRecord{}, err
	}
	if input.Key != (IntakeRequestKey{}) && key != input.Key {
		return IntakeRequestRecord{}, fmt.Errorf("intake request identity does not match projection key")
	}
	if input.Coordinate != "" && input.Coordinate != coordinate {
		return IntakeRequestRecord{}, fmt.Errorf("intake request coordinate disagrees with its payload and author")
	}
	out.Key, out.Coordinate = key, coordinate
	if !lowerHexEventID(input.EventID) {
		return IntakeRequestRecord{}, fmt.Errorf("intake request event id must be a lowercase event ID")
	}
	if input.CreatedAt <= 0 {
		return IntakeRequestRecord{}, fmt.Errorf("intake request must carry its signed instant")
	}
	if input.Policy != "" && input.Policy != canonical.Policy {
		return IntakeRequestRecord{}, fmt.Errorf("intake request policy disagrees with its payload")
	}
	if input.PolicyEventID != "" && input.PolicyEventID != canonical.PolicyEventID {
		return IntakeRequestRecord{}, fmt.Errorf("intake request policy revision disagrees with its payload")
	}
	out.Policy, out.PolicyEventID = canonical.Policy, canonical.PolicyEventID
	if !out.HasProofOfWork {
		out.DeclaredDifficultyBits = 0
	}
	if out.DeclaredDifficultyBits < 0 || out.DeclaredDifficultyBits > protocol.MaxIntakeDifficultyBits {
		return IntakeRequestRecord{}, fmt.Errorf("declared proof-of-work target must be 0..%d", protocol.MaxIntakeDifficultyBits)
	}
	if err := out.Evidence().Validate(); err != nil {
		return IntakeRequestRecord{}, err
	}
	out.Request = canonical
	if out.RequestJSON, err = canonicalPayloadJSON(canonical, input.RequestJSON, "intake request"); err != nil {
		return IntakeRequestRecord{}, err
	}
	out.CanonicalDataDigest = DigestBytes(out.RequestJSON)
	if out.Completeness == "" {
		out.Completeness = CompletenessComplete
	}
	work := "none"
	if out.HasProofOfWork {
		work = fmt.Sprintf("%d", out.DeclaredDifficultyBits)
	}
	out.ProjectionDigest = teamPolicyDigest("intake-request", out.Key, out.EventID, out.Author, out.CreatedAt,
		out.CanonicalDataDigest, out.AuthorizationEvidenceCoordinate, out.Completeness, out.Reason, []string{
			"coordinate=" + out.Coordinate,
			"source=" + string(canonical.Source),
			"sla=" + canonical.SLAPolicy + "@" + canonical.ConfigurationEventID,
			"supersedes=" + canonical.SupersedesIntake,
			"work=" + work,
			"policy=" + out.Policy + "@" + out.PolicyEventID,
		})
	return out, nil
}

// CanonicalIntakeConfigurationRecord validates and normalizes one configuration
// revision.
func CanonicalIntakeConfigurationRecord(input IntakeConfigurationRecord) (IntakeConfigurationRecord, error) {
	out := input
	canonical, err := protocol.CanonicalIntakeConfigurationV1(input.Configuration)
	if err != nil {
		return IntakeConfigurationRecord{}, err
	}
	if err := protocol.ValidateIntakeConfigurationSigner(canonical, input.Author); err != nil {
		return IntakeConfigurationRecord{}, err
	}
	if input.Repository != "" && input.Repository != canonical.Repository {
		return IntakeConfigurationRecord{}, fmt.Errorf("intake configuration repository disagrees with its payload")
	}
	out.Repository = canonical.Repository
	if !lowerHexEventID(input.EventID) {
		return IntakeConfigurationRecord{}, fmt.Errorf("intake configuration event id must be a lowercase event ID")
	}
	if input.CreatedAt <= 0 {
		return IntakeConfigurationRecord{}, fmt.Errorf("intake configuration must carry its signed instant")
	}
	out.Configuration = canonical
	if out.ConfigurationJSON, err = canonicalPayloadJSON(canonical, input.ConfigurationJSON, "intake configuration"); err != nil {
		return IntakeConfigurationRecord{}, err
	}
	out.CanonicalDataDigest = DigestBytes(out.ConfigurationJSON)
	if out.Completeness == "" {
		out.Completeness = CompletenessComplete
	}
	out.ProjectionDigest = teamPolicyDigest("intake-configuration", out.Repository, out.EventID, out.Author, out.CreatedAt,
		out.CanonicalDataDigest, out.AuthorizationEvidenceCoordinate, out.Completeness, out.Reason, []string{
			"default=" + canonical.DefaultSLAPolicy,
			"policy=" + canonical.Policy + "@" + canonical.PolicyEventID,
		})
	return out, nil
}

// CanonicalIntakeDecisionRecord validates and normalizes one triage decision.
func CanonicalIntakeDecisionRecord(input IntakeDecisionRecord) (IntakeDecisionRecord, error) {
	out := input
	if _, ok := protocol.IntakeDecisionState(input.Op); !ok && input.Op != protocol.OpTriageAdmissionSet {
		return IntakeDecisionRecord{}, fmt.Errorf("operation %q is not a triage decision", input.Op)
	}
	repository, err := protocol.IntakeCoordinateRepository(input.Decision.Intake)
	if err != nil {
		return IntakeDecisionRecord{}, err
	}
	if input.Repository != "" && input.Repository != repository {
		return IntakeDecisionRecord{}, fmt.Errorf("intake decision repository disagrees with its subject")
	}
	out.Repository, out.Intake = repository, input.Decision.Intake
	out.IntakeEventID = input.Decision.IntakeEventID
	if !lowerHexEventID(input.EventID) {
		return IntakeDecisionRecord{}, fmt.Errorf("intake decision event id must be a lowercase event ID")
	}
	if input.CreatedAt <= 0 {
		return IntakeDecisionRecord{}, fmt.Errorf("intake decision must carry its signed instant")
	}
	parents := append([]string(nil), input.Parents...)
	sort.Strings(parents)
	out.Parents = parents
	if input.Decision.PreviousFrontierDigest != protocol.FrontierDigest(parents) {
		return IntakeDecisionRecord{}, fmt.Errorf("intake decision frontier digest disagrees with its parents")
	}
	out.LinkedTask = input.Decision.LinkedTask
	out.MergedInto = ""
	if target := input.Decision.MergeTarget; target != nil {
		switch target.Type {
		case protocol.IntakeMergeIntoIntake:
			out.MergedInto = target.Intake
		case protocol.IntakeMergeIntoTask:
			out.MergedInto = target.Task
		}
	}
	if out.DecisionJSON, err = canonicalPayloadJSON(input.Decision, input.DecisionJSON, "intake decision"); err != nil {
		return IntakeDecisionRecord{}, err
	}
	out.CanonicalDataDigest = DigestBytes(out.DecisionJSON)
	if out.Completeness == "" {
		out.Completeness = CompletenessComplete
	}
	if out.Disposition == "" {
		out.Disposition = DispositionApplied
	}
	out.ProjectionDigest = teamPolicyDigest("intake-decision", out.Intake, out.EventID, out.Author, out.CreatedAt,
		out.CanonicalDataDigest, out.AuthorizationEvidenceCoordinate, out.Completeness, out.Reason, []string{
			"op=" + string(out.Op),
			"pin=" + out.IntakeEventID,
			"disposition=" + string(out.Disposition),
			"linked_task=" + out.LinkedTask,
			"merged_into=" + out.MergedInto,
			"parents=" + FrontierDigestOf(parents),
			"policy=" + out.Policy + "@" + out.PolicyEventID,
		})
	return out, nil
}

// CanonicalIntakeTriageRecord validates and normalizes one folded projection.
func CanonicalIntakeTriageRecord(input IntakeTriageRecord) (IntakeTriageRecord, error) {
	out := input
	key, err := IntakeRequestKeyForCoordinate(input.Coordinate)
	if err != nil {
		return IntakeTriageRecord{}, err
	}
	if input.Key != (IntakeRequestKey{}) && key != input.Key {
		return IntakeTriageRecord{}, fmt.Errorf("intake triage identity does not match projection key")
	}
	out.Key = key
	if !out.State.Valid() {
		return IntakeTriageRecord{}, fmt.Errorf("unknown intake state %q", out.State)
	}
	if out.Disposition != "" && !out.Disposition.Valid() {
		return IntakeTriageRecord{}, fmt.Errorf("unknown intake disposition %q", out.Disposition)
	}
	if out.BaselineDisposition != "" && !out.BaselineDisposition.Valid() {
		return IntakeTriageRecord{}, fmt.Errorf("unknown baseline intake disposition %q", out.BaselineDisposition)
	}
	// An absent source is legitimate -- a coordinate observed only through
	// decisions has no request to describe -- but a present one must name a
	// value from the closed vocabulary, or a rebuild would persist a row no
	// reader can interpret.
	if out.Source != "" && !out.Source.Valid() {
		return IntakeTriageRecord{}, fmt.Errorf("unknown intake source %q", out.Source)
	}
	out.RetainedRevisions = sortedUniqueStrings(out.RetainedRevisions)
	out.AppliedEventIDs = sortedUniqueStrings(out.AppliedEventIDs)
	out.PendingEventIDs = sortedUniqueStrings(out.PendingEventIDs)
	out.RejectedEventIDs = sortedUniqueStrings(out.RejectedEventIDs)
	out.AppliedFrontier = sortedUniqueStrings(out.AppliedFrontier)
	out.ObservedFrontier = sortedUniqueStrings(out.ObservedFrontier)
	reasons := append([]protocol.IntakeAdmissionReasonV1(nil), out.BaselineReasons...)
	sort.Slice(reasons, func(a, b int) bool { return reasons[a] < reasons[b] })
	out.BaselineReasons = reasons
	if out.Completeness == "" {
		out.Completeness = CompletenessComplete
		if !out.EvidenceCompleteness.Complete() {
			out.Completeness = CompletenessPendingParents
			out.Reason = ReasonCode(out.EvidenceCompleteness.Reason())
		}
	}
	body, err := json.Marshal(struct {
		Fold IntakeTriageRecord `json:"fold"`
	}{out.digestBody()})
	if err != nil {
		return IntakeTriageRecord{}, err
	}
	out.ProjectionDigest = DigestBytes(body)
	return out, nil
}

// digestBody strips the operational fields a digest must not depend on: the
// local CAS revision and the digest itself.
func (r IntakeTriageRecord) digestBody() IntakeTriageRecord {
	out := r
	out.ProjectionGeneration = ""
	out.RowRevision = 0
	out.ProjectionDigest = ""
	return out
}

// FrontierDigestOf is the store-side spelling of the protocol frontier digest,
// so a record can commit to a parent list without importing the operation
// builder.
func FrontierDigestOf(parents []string) string { return protocol.FrontierDigest(parents) }

func sortedUniqueStrings(input []string) []string {
	if len(input) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(input))
	out := make([]string, 0, len(input))
	for _, value := range input {
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	sort.Strings(out)
	if len(out) == 0 {
		return nil
	}
	return out
}
