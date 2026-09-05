package developmentautomation

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

const routingRuleVersion = "routing-v1"

// The routing suppression vocabulary. Terminal codes are re-evaluated only
// when the routing digest changes (a rule, customer, admission, or decision
// revision moved); routing-evidence-incomplete retries on every pass.
const (
	SuppressionRoutingIncomplete       SuppressionCode = "routing-evidence-incomplete"
	SuppressionRoutingNoRule           SuppressionCode = "routing-no-rule-match"
	SuppressionRoutingAlreadyDecided   SuppressionCode = "routing-already-decided"
	SuppressionRoutingTargetInvalid    SuppressionCode = "routing-target-invalid"
	SuppressionRoutingCustomerUnlinked SuppressionCode = "routing-customer-unlinked"
	SuppressionRoutingIneligible       SuppressionCode = "routing-request-ineligible"
)

// RoutingConfig enables intake routing planning inside the established
// development-automation runtime. Routing deliberately does NOT get its own
// actor: the automation principal already has the exact-artifact journal,
// ACK-is-not-materialization reconciliation, and grant-scoped signing, and a
// second granted robot would be a second identity to audit for no new power.
type RoutingConfig struct {
	Enabled bool `json:"enabled" yaml:"enabled"`
}

// RoutingActionEvidence pins everything the signed triage/route operation must
// restate. It is exact local evidence in the sense the journal requires: the
// submitter builds the decision event from these pins and nothing else.
type RoutingActionEvidence struct {
	RulesEventID    string   `json:"rules_event_id"`
	RuleID          string   `json:"rule_id"`
	Intake          string   `json:"intake"`
	IntakeEventID   string   `json:"intake_event_id"`
	CustomerEventID string   `json:"customer_event_id"`
	Queue           string   `json:"queue"`
	Reason          string   `json:"reason"`
	Parents         []string `json:"parents,omitempty"`
	FrontierDigest  string   `json:"frontier_digest"`
}

// RoutingPlanningSnapshot is one complete local projection read: the routing
// table, the request, its linked customers, and the target-validity evidence,
// all from one transaction.
type RoutingPlanningSnapshot struct {
	Complete                 bool
	Generation               string
	Repository               string
	RulesFound               bool
	Rules                    indexstore.RoutingRulesRecord
	RequestFound             bool
	Request                  indexstore.IntakeTriageRecord
	RequestSource            protocol.IntakeSourceV1
	Customers                []indexstore.CustomerRecord
	Teams                    map[string]bool
	ActivePrincipals         map[string]bool
	Evidence                 RepositoryEvidence
	ConfiguredCoordinator    string
	ConfiguredPrincipal      string
	ConfiguredGrantReference string
}

// RoutingObservationPayload is the payload of one routing-eligible request
// observation. The digest is the composite revision the planner checkpoints
// against; anything routing may lawfully depend on is inside it.
type RoutingObservationPayload struct {
	Schema     string `json:"schema"`
	Repository string `json:"repository"`
	Intake     string `json:"intake"`
	Digest     string `json:"digest"`
}

const routingObservationSchema = "manifest.routing-observation.v1"

// RoutingObservationDigest is the composite revision of one routing question:
// the routing table revision, the request's current and disposition revisions,
// its decision state, and every linked customer revision. A change to any of
// them re-evaluates; an unchanged digest is already answered.
func RoutingObservationDigest(rules indexstore.RoutingRulesRecord, rulesFound bool, record indexstore.IntakeTriageRecord, customers []indexstore.CustomerRecord) string {
	parts := []string{routingRuleVersion, record.Coordinate, record.CurrentEventID, record.DispositionEventID, string(record.State), record.StateEventID}
	if rulesFound {
		parts = append(parts, rules.EventID)
	}
	links := make([]string, 0, len(customers))
	for _, customer := range customers {
		links = append(links, customer.Coordinate+"@"+customer.EventID)
	}
	sort.Strings(links)
	return framedDigest(append(parts, links...)...)
}

// LoadRoutingSnapshot reads one complete routing question from the local
// index. It is the single loader production wiring, the CLI dry-run, and the
// acceptance journey all share, so no two callers can disagree about what a
// rule would do.
func LoadRoutingSnapshot(ctx context.Context, store indexstore.Store, repository, coordinate string, evidence RepositoryEvidence) (RoutingPlanningSnapshot, error) {
	snapshot := RoutingPlanningSnapshot{Repository: repository, Evidence: evidence}
	key, err := indexstore.IntakeRequestKeyForCoordinate(coordinate)
	if err != nil {
		return snapshot, err
	}
	err = store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, err := tx.ActiveGeneration(ctx, repository)
		if err != nil || !ok {
			return err
		}
		snapshot.Generation = generation
		snapshot.Rules, snapshot.RulesFound, err = tx.RoutingRules(ctx, repository, generation)
		if err != nil {
			return err
		}
		snapshot.Request, snapshot.RequestFound, err = tx.IntakeTriage(ctx, key, generation)
		if err != nil {
			return err
		}
		if snapshot.RequestFound && snapshot.Request.HasRequest {
			revision, found, err := tx.IntakeRequestRevision(ctx, repository, generation, snapshot.Request.CurrentEventID)
			if err != nil {
				return err
			}
			if found {
				snapshot.RequestSource = revision.Request.Source
			}
		}
		snapshot.Customers, err = tx.ListCustomers(ctx, generation, indexstore.CustomerQuery{
			Repository: repository, RequestKind: protocol.CustomerRequestIntake, RequestRef: coordinate,
		})
		if err != nil {
			return err
		}
		policySnapshot, err := tx.TeamPolicySnapshot(ctx, repository, generation, indexstore.PermissionEvidenceQuery{})
		if err != nil {
			return err
		}
		snapshot.Teams = map[string]bool{}
		for _, team := range policySnapshot.Teams {
			snapshot.Teams[team.Key.Coordinate] = true
		}
		snapshot.ActivePrincipals = map[string]bool{}
		for _, grant := range policySnapshot.RoleGrants {
			snapshot.ActivePrincipals[grant.Key.Principal] = true
		}
		snapshot.Complete = snapshot.Generation != ""
		return nil
	})
	return snapshot, err
}

// PlanIntakeRouting is the pure routing decision: exactly one planned
// triage/route action or one stable suppression, from one snapshot.
func PlanIntakeRouting(_ context.Context, snapshot RoutingPlanningSnapshot) (ActionDecision, error) {
	decision := ActionDecision{Reference: snapshot.Request.Coordinate}
	if !snapshot.Complete || !snapshot.RequestFound || !snapshot.Request.HasRequest {
		decision.Suppression = SuppressionRoutingIncomplete
		return decision, nil
	}
	record := snapshot.Request
	if record.Disposition != protocol.IntakeDispositionAdmitted {
		decision.Suppression = SuppressionRoutingIneligible
		return decision, nil
	}
	if record.State != protocol.IntakeStateNew {
		// A manual route or any other landed decision won by ordinary CRDT
		// rules; the planner observes it and stands down.
		decision.Suppression = SuppressionRoutingAlreadyDecided
		return decision, nil
	}
	customers := append([]indexstore.CustomerRecord(nil), snapshot.Customers...)
	sort.Slice(customers, func(i, j int) bool { return customers[i].Coordinate < customers[j].Coordinate })
	var customer *indexstore.CustomerRecord
	for index := range customers {
		if !customers[index].Customer.Archived() {
			customer = &customers[index]
			break
		}
	}
	if customer == nil {
		decision.Suppression = SuppressionRoutingCustomerUnlinked
		return decision, nil
	}
	if !snapshot.RulesFound || len(snapshot.Rules.RoutingRules.Rules) == 0 {
		decision.Suppression = SuppressionRoutingNoRule
		return decision, nil
	}
	if snapshot.RequestSource == "" {
		decision.Suppression = SuppressionRoutingIncomplete
		return decision, nil
	}
	rule, matched := protocol.MatchRoutingRule(snapshot.Rules.RoutingRules, protocol.RoutingRequestFacts{
		Customer: customer.Customer.ID, Tier: customer.Customer.Tier, Source: snapshot.RequestSource,
	})
	if !matched {
		decision.Suppression = SuppressionRoutingNoRule
		return decision, nil
	}
	switch rule.Route.OwnerType {
	case protocol.RoutingOwnerTeam:
		if !snapshot.Teams[rule.Route.Team] {
			decision.Suppression = SuppressionRoutingTargetInvalid
			return decision, nil
		}
	case protocol.RoutingOwnerPrincipal:
		if !snapshot.ActivePrincipals[rule.Route.Principal] {
			decision.Suppression = SuppressionRoutingTargetInvalid
			return decision, nil
		}
	}
	evidence := snapshot.Evidence
	if !evidence.Complete {
		decision.Suppression = SuppressionRoutingIncomplete
		return decision, nil
	}
	if !contains(evidence.GrantMethods, "triage/route") || !strings.EqualFold(strings.TrimSpace(evidence.GrantState), "ACTIVE") {
		decision.Suppression = SuppressionGrantIneligible
		return decision, nil
	}
	parents := append([]string(nil), record.ObservedFrontier...)
	sort.Strings(parents)
	routing := &RoutingActionEvidence{
		RulesEventID: snapshot.Rules.EventID, RuleID: rule.ID,
		Intake: record.Coordinate, IntakeEventID: record.CurrentEventID,
		CustomerEventID: customer.EventID,
		Queue:           rule.Route.Queue, Reason: string(rule.Route.Reason),
		Parents: parents, FrontierDigest: protocol.FrontierDigest(parents),
	}
	// The idempotency key is exactly the tuple the item freezes: routing-rule
	// revision, request, admission revision, customer revision. Any of them
	// changing is a different question with a different answer.
	actionKey := framedDigest(routingRuleVersion, snapshot.Repository, record.Coordinate,
		snapshot.Rules.EventID, record.CurrentEventID, record.DispositionEventID, customer.EventID)
	decision.Action = &PlannedAction{
		ActionKey: actionKey,
		Source: SourceReference{Binding: "routing-intake", ExternalID: record.Coordinate,
			Revision: routing.RulesEventID, Digest: actionKey},
		CLIOperation: "triage-route", Method: "triage/route",
		Repository:     snapshot.Repository,
		Params:         map[string]any{"repo_addr": snapshot.Repository, "expected_frontier_digest": routing.FrontierDigest},
		PolicyEventID:  evidence.PolicyEventID,
		GrantReference: snapshot.ConfiguredGrantReference,
		Routing:        routing,
	}
	return decision, nil
}

// validateRoutingAction is the journal-time integrity check of one planned
// route: every pin the signed decision will restate must already be present
// and internally consistent.
func validateRoutingAction(action PlannedAction) error {
	routing := action.Routing
	if routing == nil {
		return fmt.Errorf("routing action requires routing evidence")
	}
	if action.Method != "triage/route" || action.CLIOperation != "triage-route" {
		return fmt.Errorf("routing evidence belongs to triage/route only")
	}
	if strings.TrimSpace(routing.RulesEventID) == "" || strings.TrimSpace(routing.RuleID) == "" ||
		strings.TrimSpace(routing.Intake) == "" || strings.TrimSpace(routing.IntakeEventID) == "" ||
		strings.TrimSpace(routing.CustomerEventID) == "" || strings.TrimSpace(routing.Queue) == "" ||
		strings.TrimSpace(routing.Reason) == "" {
		return fmt.Errorf("routing evidence is incomplete")
	}
	if routing.FrontierDigest != protocol.FrontierDigest(routing.Parents) {
		return fmt.Errorf("routing frontier digest does not match parents")
	}
	if fmt.Sprint(action.Params["expected_frontier_digest"]) != routing.FrontierDigest {
		return fmt.Errorf("routing action expected frontier does not match evidence")
	}
	return nil
}

// RoutingPlanner adapts the pure routing decision to the watcher's digest
// planner contract. Snapshot must read all facts in one transaction.
type RoutingPlanner struct {
	Config   RoutingConfig
	Snapshot func(context.Context, Observation) (RoutingPlanningSnapshot, error)
}

func (p *RoutingPlanner) PlannerID() string { return "routing" }

func (p *RoutingPlanner) RuleRevision() string { return routingRuleVersion }

func (p *RoutingPlanner) ObservationDigest(observation Observation) (string, bool, error) {
	var payload RoutingObservationPayload
	if err := json.Unmarshal(observation.Payload, &payload); err != nil || payload.Schema != routingObservationSchema {
		return "", false, nil
	}
	if !p.Config.Enabled {
		return "", false, nil
	}
	return payload.Digest, true, nil
}

func (p *RoutingPlanner) PlanDecisions(ctx context.Context, observation Observation) ([]ActionDecision, error) {
	if p == nil || p.Snapshot == nil {
		return nil, fmt.Errorf("routing planner snapshot loader is required")
	}
	snapshot, err := p.Snapshot(ctx, observation)
	if err != nil {
		return nil, err
	}
	decision, err := PlanIntakeRouting(ctx, snapshot)
	if err != nil {
		return nil, err
	}
	return []ActionDecision{decision}, nil
}

// RoutingIntakeSource observes routing-eligible requests from the local
// projection index: admitted, undecided, customer-linked. Its cursor is
// stateless because the observation revision digest already carries every
// fact a replan may depend on.
type RoutingIntakeSource struct {
	Store      indexstore.Store
	// Open, when set, opens a fresh read-only store per poll so a long-running
	// watcher always observes the current projection generation.
	Open       func(context.Context) (indexstore.Store, error)
	Repository string
	MaxIntakes int
}

func (s *RoutingIntakeSource) Poll(ctx context.Context, cursor ObservationCursor) (ObservationBatch, error) {
	if s == nil || (s.Store == nil && s.Open == nil) || strings.TrimSpace(s.Repository) == "" {
		return ObservationBatch{}, fmt.Errorf("routing intake source requires a store and repository")
	}
	store := s.Store
	if s.Open != nil {
		opened, err := s.Open(ctx)
		if err != nil {
			return ObservationBatch{}, err
		}
		defer opened.Close()
		store = opened
	}
	limit := s.MaxIntakes
	if limit <= 0 {
		limit = 10_000
	}
	batch := ObservationBatch{Cursor: cursor}
	err := store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, err := tx.ActiveGeneration(ctx, s.Repository)
		if err != nil || !ok {
			return err
		}
		rules, rulesFound, err := tx.RoutingRules(ctx, s.Repository, generation)
		if err != nil {
			return err
		}
		records, err := tx.ListIntakeTriage(ctx, generation, indexstore.IntakeRequestQuery{
			Repository: s.Repository, Disposition: indexstore.IntakeDispositionFilterAll, Limit: limit,
		})
		if err != nil {
			return err
		}
		for _, record := range records {
			if !record.HasRequest || record.Disposition != protocol.IntakeDispositionAdmitted || record.State != protocol.IntakeStateNew {
				continue
			}
			customers, err := tx.ListCustomers(ctx, generation, indexstore.CustomerQuery{
				Repository: s.Repository, RequestKind: protocol.CustomerRequestIntake, RequestRef: record.Coordinate,
			})
			if err != nil {
				return err
			}
			if len(customers) == 0 {
				continue
			}
			digest := RoutingObservationDigest(rules, rulesFound, record, customers)
			payload, err := json.Marshal(RoutingObservationPayload{
				Schema: routingObservationSchema, Repository: s.Repository, Intake: record.Coordinate, Digest: digest,
			})
			if err != nil {
				return err
			}
			batch.Observations = append(batch.Observations, Observation{
				LogicalKey: LogicalKey("routing:" + record.Coordinate),
				Reference: SourceReference{Binding: "routing-intake", ExternalID: record.Coordinate,
					Revision: digest, Digest: digest},
				Payload: payload,
			})
		}
		return nil
	})
	return batch, err
}
