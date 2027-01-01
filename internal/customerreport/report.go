// Package customerreport derives customer and tier SLA reports from retained
// canonical history, under the same §5.3.3 discipline the cycle close facts
// follow: every number pins the evidence frontier it was read at, the facts
// digest covers the canonical facts and every aggregate derived from them, and
// a verifier recomputes before it compares. Reports are derivations — nothing
// here is stored, and any reader replaying the same events recomputes the
// same figures.
package customerreport

import (
	"encoding/json"
	"fmt"
	"sort"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// SchemaCustomerReportV1 names the derived report shape on CLI output. It is
// not a Nostr entity: a report is recomputed, never published.
const SchemaCustomerReportV1 = "manifest.customer-report.v1"

// MaxReportRequests bounds one report. More requests than a report can carry
// would make the answer a prefix of the truth.
const MaxReportRequests = 10_000

// ClockOutcome is the closed attainment vocabulary of one SLA clock.
type ClockOutcome string

const (
	// OutcomeAttained: satisfied at a signed instant at or before the target.
	OutcomeAttained ClockOutcome = "attained"
	// OutcomeBreached: the target passed unanswered, or was answered late — a
	// late answer is a breach that answering does not erase, exactly as the
	// breach alerts state it.
	OutcomeBreached ClockOutcome = "breached"
	// OutcomeOpen: the clock is unexpired and unanswered at the evaluation
	// instant. Open is neither attained nor breached.
	OutcomeOpen ClockOutcome = "open"
	// OutcomeWithdrawn: the requester withdrew. Withdrawal settles the clock
	// but is counted separately, never as an attainment success.
	OutcomeWithdrawn ClockOutcome = "withdrawn"
	// OutcomeNoTarget: no sla-policy revision in force at the clock start
	// declared a target for the attributed tier. Excluded from denominators.
	OutcomeNoTarget ClockOutcome = "no-target"
)

// RequestFact is one request's complete SLA standing inside the window.
//
// Revision pinning is the point: SLAPolicyEventID is the policy revision in
// force when this request's clock started — the latest retained revision
// signed at or before the clock-bearing submission instant — never the
// current policy applied retroactively. CustomerEventID is the customer
// revision at the admission cut: the latest retained revision signed at or
// before submission, or the customer's root revision when the customer was
// created later (a link made after the fact still attributes the request, but
// the tier is read at the cut, not today).
type RequestFactV1 struct {
	Intake        string                       `json:"intake"`
	IntakeEventID string                       `json:"intake_event_id"`
	SubmittedAt   int64                        `json:"submitted_at"`
	Source        protocol.IntakeSourceV1      `json:"source,omitempty"`
	Disposition   protocol.IntakeDispositionV1 `json:"disposition"`
	State         protocol.IntakeState         `json:"state"`
	StateEventID  string                       `json:"state_event_id,omitempty"`

	Customer           string `json:"customer,omitempty"`
	CustomerCoordinate string `json:"customer_coordinate,omitempty"`
	CustomerEventID    string `json:"customer_event_id,omitempty"`
	Tier               string `json:"tier,omitempty"`

	SLAPolicyEventID  string       `json:"sla_policy_event_id,omitempty"`
	ResponseTarget    int64        `json:"response_target_seconds,omitempty"`
	ResolutionTarget  int64        `json:"resolution_target_seconds,omitempty"`
	RespondBy         int64        `json:"respond_by,omitempty"`
	ResolveBy         int64        `json:"resolve_by,omitempty"`
	RespondedAt       int64        `json:"responded_at,omitempty"`
	RespondedEventID  string       `json:"responded_event_id,omitempty"`
	ResolvedAt        int64        `json:"resolved_at,omitempty"`
	ResolvedEventID   string       `json:"resolved_event_id,omitempty"`
	ResponseOutcome   ClockOutcome `json:"response_outcome"`
	ResolutionOutcome ClockOutcome `json:"resolution_outcome"`

	// FrontierDigest pins the causal position this request's standing was read
	// at, so the fact is reproducible rather than asserted.
	FrontierDigest string `json:"frontier_digest"`
}

// AggregateV1 is one fixed-shape tally. Attainment denominators are attained +
// breached only: open clocks are still running and no-target clocks were never
// promised anything.
type AggregateV1 struct {
	Submitted int32 `json:"submitted"`
	Admitted  int32 `json:"admitted"`
	Decided   int32 `json:"decided"`
	Withdrawn int32 `json:"withdrawn"`

	ResponseAttained    int32 `json:"response_attained"`
	ResponseBreached    int32 `json:"response_breached"`
	ResponseOpen        int32 `json:"response_open"`
	ResponseNoTarget    int32 `json:"response_no_target"`
	ResponseWithdrawn   int32 `json:"response_withdrawn"`
	ResolutionAttained  int32 `json:"resolution_attained"`
	ResolutionBreached  int32 `json:"resolution_breached"`
	ResolutionOpen      int32 `json:"resolution_open"`
	ResolutionNoTarget  int32 `json:"resolution_no_target"`
	ResolutionWithdrawn int32 `json:"resolution_withdrawn"`
}

type CustomerAggregateV1 struct {
	Customer  string      `json:"customer"`
	Aggregate AggregateV1 `json:"aggregate"`
}

type TierAggregateV1 struct {
	Tier      string      `json:"tier"`
	Aggregate AggregateV1 `json:"aggregate"`
}

// Filter restricts the question to one customer or one tier. The filter is
// part of the question, so different filters legitimately produce different
// facts and different digests.
type Filter struct {
	Customer string `json:"customer,omitempty"`
	Tier     string `json:"tier,omitempty"`
}

// ReportFacts is one derived report.
//
// Completeness and its reasons are workspace-local operational statements —
// this relay set, these gaps — and are therefore OUTSIDE the facts digest,
// exactly as evidence_generation is: two honest derivers holding the same
// signed corpus must reach the same digest even when their relay coverage
// states differ. What must agree is content: facts, aggregates, window, and
// the evidence frontier.
type ReportFacts struct {
	Schema     string `json:"schema"`
	Repository string `json:"repository"`
	WindowFrom int64  `json:"window_from"`
	WindowTo   int64  `json:"window_to"`
	Filter     Filter `json:"filter,omitempty"`

	// Completeness is "complete" or "bounded_incomplete", never silently
	// partial: an unproven relay or an unsettled request names itself here.
	Completeness        indexstore.Completeness `json:"completeness"`
	CompletenessReasons []string                `json:"completeness_reasons,omitempty"`

	RequestFacts []RequestFactV1       `json:"request_facts,omitempty"`
	Customers    []CustomerAggregateV1 `json:"customers,omitempty"`
	Tiers        []TierAggregateV1     `json:"tiers,omitempty"`
	Totals       AggregateV1           `json:"totals"`

	EvidenceFrontier       []string `json:"evidence_frontier,omitempty"`
	EvidenceFrontierDigest string   `json:"evidence_frontier_digest"`
	// EvidenceGeneration is carried because knowing which local projection
	// produced a reading is useful; it is excluded from the digest because a
	// generation identifier is workspace-local and no two workspaces ever
	// share one (the jfn rule).
	EvidenceGeneration string `json:"evidence_generation,omitempty"`
	FactsDigest        string `json:"facts_digest"`
}

// factsDigest covers the canonical facts, every aggregate, the window, and
// the evidence frontier — and nothing workspace-local. evidence_generation,
// completeness, and the digest itself are outside; see ReportFacts.
func factsDigest(report ReportFacts) (string, error) {
	payload := struct {
		Repository string                `json:"repository"`
		WindowFrom int64                 `json:"window_from"`
		WindowTo   int64                 `json:"window_to"`
		Facts      []RequestFactV1       `json:"facts"`
		Customers  []CustomerAggregateV1 `json:"customers"`
		Tiers      []TierAggregateV1     `json:"tiers"`
		Totals     AggregateV1           `json:"totals"`
		Frontier   []string              `json:"frontier"`
	}{
		Repository: report.Repository, WindowFrom: report.WindowFrom, WindowTo: report.WindowTo,
		Facts: report.RequestFacts, Customers: report.Customers, Tiers: report.Tiers,
		Totals: report.Totals, Frontier: report.EvidenceFrontier,
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	return indexstore.DigestBytes(encoded), nil
}

// VerifyCustomerReportFacts proves a carried report states the same facts this
// workspace derives from its own evidence, mirroring VerifyCloseFacts.
//
// The submitted digest is recomputed over the submitted facts before it is
// compared: comparing digests alone would accept inflated aggregates or
// stripped facts travelling under an honest digest copied from elsewhere. The
// digest covers every aggregate, so an edited tally is caught either way.
func VerifyCustomerReportFacts(derived, submitted ReportFacts) error {
	if submitted.EvidenceFrontierDigest != derived.EvidenceFrontierDigest {
		return fmt.Errorf("customer report pins a different evidence frontier than this workspace observes")
	}
	recomputed, err := factsDigest(submitted)
	if err != nil {
		return err
	}
	if recomputed != submitted.FactsDigest {
		return fmt.Errorf("customer report's facts digest does not describe the facts it carries")
	}
	if submitted.FactsDigest != derived.FactsDigest {
		return fmt.Errorf("customer report states facts this workspace does not derive from the same evidence")
	}
	return nil
}

// clockOutcome mirrors the frozen breach rule (nothing is missed until the
// deadline passes; a late answer is a breach answering does not erase) with
// the report-only additions: withdrawal is its own bucket and an unexpired
// unanswered clock is open.
func clockOutcome(withdrawn bool, deadline, satisfiedAt, evaluatedAt int64) ClockOutcome {
	if deadline <= 0 {
		return OutcomeNoTarget
	}
	if withdrawn {
		return OutcomeWithdrawn
	}
	if satisfiedAt > 0 {
		if satisfiedAt > deadline {
			return OutcomeBreached
		}
		return OutcomeAttained
	}
	if evaluatedAt > deadline {
		return OutcomeBreached
	}
	return OutcomeOpen
}

func (a *AggregateV1) add(fact RequestFactV1) {
	a.Submitted++
	if fact.Disposition == protocol.IntakeDispositionAdmitted {
		a.Admitted++
	}
	switch fact.State {
	case protocol.IntakeStateWithdrawn:
		a.Withdrawn++
	case protocol.IntakeStateNew:
	default:
		a.Decided++
	}
	switch fact.ResponseOutcome {
	case OutcomeAttained:
		a.ResponseAttained++
	case OutcomeBreached:
		a.ResponseBreached++
	case OutcomeOpen:
		a.ResponseOpen++
	case OutcomeNoTarget:
		a.ResponseNoTarget++
	case OutcomeWithdrawn:
		a.ResponseWithdrawn++
	}
	switch fact.ResolutionOutcome {
	case OutcomeAttained:
		a.ResolutionAttained++
	case OutcomeBreached:
		a.ResolutionBreached++
	case OutcomeOpen:
		a.ResolutionOpen++
	case OutcomeNoTarget:
		a.ResolutionNoTarget++
	case OutcomeWithdrawn:
		a.ResolutionWithdrawn++
	}
}

// buildReport assembles aggregates, frontier, and digest from decided facts.
func buildReport(repository string, windowFrom, windowTo int64, filter Filter,
	completeness indexstore.Completeness, reasons []string,
	facts []RequestFactV1, frontier []string, generation string) (ReportFacts, error) {
	sort.Slice(facts, func(a, b int) bool { return facts[a].Intake < facts[b].Intake })
	byCustomer := map[string]*AggregateV1{}
	byTier := map[string]*AggregateV1{}
	report := ReportFacts{
		Schema: SchemaCustomerReportV1, Repository: repository,
		WindowFrom: windowFrom, WindowTo: windowTo, Filter: filter,
		Completeness: completeness, CompletenessReasons: sortedUnique(reasons),
		RequestFacts: facts, EvidenceGeneration: generation,
	}
	for _, fact := range facts {
		report.Totals.add(fact)
		if fact.Customer != "" {
			if byCustomer[fact.Customer] == nil {
				byCustomer[fact.Customer] = &AggregateV1{}
			}
			byCustomer[fact.Customer].add(fact)
		}
		if fact.Tier != "" {
			if byTier[fact.Tier] == nil {
				byTier[fact.Tier] = &AggregateV1{}
			}
			byTier[fact.Tier].add(fact)
		}
	}
	for customer, aggregate := range byCustomer {
		report.Customers = append(report.Customers, CustomerAggregateV1{Customer: customer, Aggregate: *aggregate})
	}
	sort.Slice(report.Customers, func(a, b int) bool { return report.Customers[a].Customer < report.Customers[b].Customer })
	for tier, aggregate := range byTier {
		report.Tiers = append(report.Tiers, TierAggregateV1{Tier: tier, Aggregate: *aggregate})
	}
	sort.Slice(report.Tiers, func(a, b int) bool { return report.Tiers[a].Tier < report.Tiers[b].Tier })
	report.EvidenceFrontier = sortedUnique(frontier)
	report.EvidenceFrontierDigest = protocol.FrontierDigest(report.EvidenceFrontier)
	digest, err := factsDigest(report)
	if err != nil {
		return ReportFacts{}, err
	}
	report.FactsDigest = digest
	return report, nil
}

func sortedUnique(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	out := append([]string(nil), values...)
	sort.Strings(out)
	deduped := out[:0]
	for index, value := range out {
		if index > 0 && out[index-1] == value {
			continue
		}
		deduped = append(deduped, value)
	}
	return append([]string(nil), deduped...)
}
