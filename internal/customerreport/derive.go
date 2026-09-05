package customerreport

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// Request is one report question: a window of submission instants and an
// optional customer or tier restriction. Clocks are evaluated at the window
// end — an explicit instant, so the derivation is a pure function of the
// retained corpus and the question, never of the wall clock.
type Request struct {
	Repository string
	WindowFrom int64
	WindowTo   int64
	Filter     Filter
}

// Derive reads one complete report from the local index at its current
// evidence frontier.
//
// Everything is read in one transaction: the per-relay coverage, the window's
// requests, their applied decisions, the customer revision history that
// decides tier attribution, and the sla-policy revision history that decides
// which targets were in force. Incomplete coverage or unsettled evidence
// never silently shrinks a number: the report flips to bounded_incomplete and
// names every reason.
func Derive(ctx context.Context, store indexstore.Store, request Request) (ReportFacts, error) {
	if store == nil {
		return ReportFacts{}, fmt.Errorf("customer report evidence is unavailable")
	}
	if request.Repository == "" || request.WindowFrom <= 0 || request.WindowTo <= request.WindowFrom {
		return ReportFacts{}, fmt.Errorf("a customer report requires a repository and a from..to window")
	}
	if request.Filter.Customer != "" && request.Filter.Tier != "" {
		return ReportFacts{}, fmt.Errorf("a customer report filter names a customer or a tier, not both")
	}

	var generation string
	var reasons []string
	completeness := indexstore.CompletenessComplete
	var facts []RequestFactV1
	var frontier []string

	err := store.View(ctx, func(tx indexstore.ReadTx) error {
		var ok bool
		var err error
		generation, ok, err = tx.ActiveGeneration(ctx, request.Repository)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("repository %s has no active generation", request.Repository)
		}

		// Per-relay coverage first: a report over unproven relays is a report
		// with a named hole, not a smaller report.
		coverage, err := tx.Coverage(ctx, request.Repository)
		if err != nil {
			return err
		}
		gaps, err := tx.OpenGaps(ctx, request.Repository)
		if err != nil {
			return err
		}
		if state, reason := indexstore.AggregateCoverage(coverage, gaps); state != indexstore.CompletenessComplete {
			completeness = indexstore.CompletenessBoundedIncomplete
			reasons = append(reasons, fmt.Sprintf("coverage:%s:%s", state, reason))
			for _, gap := range gaps {
				if gap.ClosedAt == nil {
					reasons = append(reasons, fmt.Sprintf("gap:%s:%s:%s", gap.Key.Relay, gap.ID, gap.Reason))
				}
			}
		}

		slaRevisions, err := tx.ListSLAPolicyRevisions(ctx, generation, indexstore.SLAPolicyQuery{Repository: request.Repository})
		if err != nil {
			return err
		}

		records, err := tx.ListIntakeTriage(ctx, generation, indexstore.IntakeRequestQuery{
			Repository: request.Repository, Disposition: indexstore.IntakeDispositionFilterAll, Limit: MaxReportRequests + 1,
		})
		if err != nil {
			return err
		}
		if len(records) > MaxReportRequests {
			return fmt.Errorf("repository holds more than %d intake requests; a report over a prefix would not be the truth", MaxReportRequests)
		}
		customerRevisions := map[string][]indexstore.CustomerRecord{}
		for _, record := range records {
			if !record.HasRequest || record.SubmittedAt < request.WindowFrom || record.SubmittedAt >= request.WindowTo {
				continue
			}
			fact := RequestFactV1{
				Intake: record.Coordinate, IntakeEventID: record.CurrentEventID,
				SubmittedAt: record.SubmittedAt, Disposition: record.Disposition,
				State: record.State, StateEventID: record.StateEventID,
			}
			if revision, found, err := tx.IntakeRequestRevision(ctx, request.Repository, generation, record.CurrentEventID); err != nil {
				return err
			} else if found {
				fact.Source = revision.Request.Source
			}
			if !record.SLA.Settled {
				completeness = indexstore.CompletenessBoundedIncomplete
				reasons = append(reasons, "intake-sla-unsettled:"+record.Coordinate)
			}

			// Attribution: the current projection decides WHICH customer owns
			// the request (the first unarchived link by coordinate order, the
			// same determinism the routing planner uses); the retained
			// revision history decides WHAT tier it had at the admission cut.
			linked, err := tx.ListCustomers(ctx, generation, indexstore.CustomerQuery{
				Repository: request.Repository, RequestKind: protocol.CustomerRequestIntake, RequestRef: record.Coordinate,
			})
			if err != nil {
				return err
			}
			sort.Slice(linked, func(a, b int) bool { return linked[a].Coordinate < linked[b].Coordinate })
			for index := range linked {
				if linked[index].Customer.Archived() {
					continue
				}
				coordinate := linked[index].Coordinate
				if customerRevisions[coordinate] == nil {
					revisions, err := tx.ListCustomerRevisions(ctx, generation, indexstore.CustomerQuery{
						Repository: request.Repository, Coordinate: coordinate,
					})
					if err != nil {
						return err
					}
					customerRevisions[coordinate] = revisions
				}
				cut := customerRevisionAt(customerRevisions[coordinate], record.SubmittedAt)
				if cut == nil {
					break
				}
				fact.Customer = cut.Customer.ID
				fact.CustomerCoordinate = coordinate
				fact.CustomerEventID = cut.EventID
				fact.Tier = cut.Customer.Tier
				break
			}

			// Targets come from the sla-policy revision in force when the
			// clock started — never today's policy applied backwards.
			if fact.Tier != "" {
				if policy := slaPolicyRevisionAt(slaRevisions, record.SubmittedAt); policy != nil {
					if target, ok := protocol.SLAPolicyTierTarget(policy.SLAPolicy, fact.Tier); ok {
						fact.SLAPolicyEventID = policy.EventID
						fact.ResponseTarget = target.ResponseSeconds
						fact.ResolutionTarget = target.ResolutionSeconds
						if fact.RespondBy, err = protocol.CustomerSLATimerDeadlineAt(record.SubmittedAt, target.ResponseSeconds, protocol.NotificationTimerThresholdBreach); err != nil {
							return err
						}
						if fact.ResolveBy, err = protocol.CustomerSLATimerDeadlineAt(record.SubmittedAt, target.ResolutionSeconds, protocol.NotificationTimerThresholdBreach); err != nil {
							return err
						}
					}
				}
			}

			decisions, err := tx.ListIntakeDecisions(ctx, generation, indexstore.IntakeDecisionQuery{
				Repository: request.Repository, Intake: record.Coordinate,
			})
			if err != nil {
				return err
			}
			fact.RespondedAt, fact.RespondedEventID = earliestQualifying(record, decisions, protocol.IntakeSLAResponseOperations())
			fact.ResolvedAt, fact.ResolvedEventID = earliestQualifying(record, decisions, protocol.IntakeSLAResolutionOperations())

			withdrawn := record.State == protocol.IntakeStateWithdrawn
			fact.ResponseOutcome = clockOutcome(withdrawn, fact.RespondBy, fact.RespondedAt, request.WindowTo)
			fact.ResolutionOutcome = clockOutcome(withdrawn, fact.ResolveBy, fact.ResolvedAt, request.WindowTo)

			factFrontier := append([]string(nil), record.ObservedFrontier...)
			factFrontier = append(factFrontier, record.CurrentEventID)
			if fact.CustomerEventID != "" {
				factFrontier = append(factFrontier, fact.CustomerEventID)
			}
			if fact.SLAPolicyEventID != "" {
				factFrontier = append(factFrontier, fact.SLAPolicyEventID)
			}
			fact.FrontierDigest = protocol.FrontierDigest(sortedUnique(factFrontier))

			if request.Filter.Customer != "" && fact.Customer != request.Filter.Customer {
				continue
			}
			if request.Filter.Tier != "" && fact.Tier != request.Filter.Tier {
				continue
			}
			facts = append(facts, fact)
			frontier = append(frontier, factFrontier...)
		}
		return nil
	})
	if err != nil {
		return ReportFacts{}, err
	}
	return buildReport(request.Repository, request.WindowFrom, request.WindowTo, request.Filter,
		completeness, reasons, facts, frontier, generation)
}

// customerRevisionAt returns the customer revision at the admission cut: the
// latest retained revision signed at or before the submission instant, by the
// same (created_at, event_id) order every replaceable winner uses — or the
// root revision when the whole customer was created later.
func customerRevisionAt(revisions []indexstore.CustomerRecord, at int64) *indexstore.CustomerRecord {
	if len(revisions) == 0 {
		return nil
	}
	ordered := append([]indexstore.CustomerRecord(nil), revisions...)
	sort.Slice(ordered, func(a, b int) bool {
		if ordered[a].CreatedAt != ordered[b].CreatedAt {
			return ordered[a].CreatedAt < ordered[b].CreatedAt
		}
		return ordered[a].EventID < ordered[b].EventID
	})
	cut := ordered[0]
	for _, revision := range ordered {
		if revision.CreatedAt > at {
			break
		}
		cut = revision
	}
	return &cut
}

// slaPolicyRevisionAt returns the policy revision in force at the clock start:
// the latest retained revision signed at or before it. A policy signed later
// never judges an earlier clock — there is deliberately no root fallback here.
func slaPolicyRevisionAt(revisions []indexstore.SLAPolicyRecord, at int64) *indexstore.SLAPolicyRecord {
	var cut *indexstore.SLAPolicyRecord
	ordered := append([]indexstore.SLAPolicyRecord(nil), revisions...)
	sort.Slice(ordered, func(a, b int) bool {
		if ordered[a].CreatedAt != ordered[b].CreatedAt {
			return ordered[a].CreatedAt < ordered[b].CreatedAt
		}
		return ordered[a].EventID < ordered[b].EventID
	})
	for index := range ordered {
		if ordered[index].CreatedAt > at {
			break
		}
		cut = &ordered[index]
	}
	return cut
}

// earliestQualifying mirrors n75's frozen satisfaction rule: applied decisions
// only, the frozen qualifying operation sets, measured against the revision
// whose clock is running, earliest (created_at, event_id) first.
func earliestQualifying(record indexstore.IntakeTriageRecord, decisions []indexstore.IntakeDecisionRecord, operations []protocol.OperationName) (int64, string) {
	applied := make(map[string]struct{}, len(record.AppliedEventIDs))
	for _, id := range record.AppliedEventIDs {
		applied[id] = struct{}{}
	}
	qualifying := map[protocol.OperationName]struct{}{}
	for _, op := range operations {
		qualifying[op] = struct{}{}
	}
	var bestAt int64
	bestEvent := ""
	for _, decision := range decisions {
		if _, ok := applied[decision.EventID]; !ok {
			continue
		}
		if _, ok := qualifying[decision.Op]; !ok {
			continue
		}
		if decision.CreatedAt < record.SubmittedAt {
			continue
		}
		if bestEvent == "" || decision.CreatedAt < bestAt ||
			(decision.CreatedAt == bestAt && decision.EventID < bestEvent) {
			bestAt, bestEvent = decision.CreatedAt, decision.EventID
		}
	}
	return bestAt, bestEvent
}

func parseInstant(value string) (int64, error) {
	value = strings.TrimSpace(value)
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil {
		return seconds, nil
	}
	if at, err := time.Parse(time.RFC3339, value); err == nil {
		return at.Unix(), nil
	}
	return 0, fmt.Errorf("%q is neither unix seconds nor RFC3339", value)
}

// ParseWindow parses "<from>..<to>" where each bound is a unix-seconds
// integer or an RFC3339 instant.
func ParseWindow(window string) (int64, int64, error) {
	parts := strings.SplitN(strings.TrimSpace(window), "..", 2)
	if len(parts) != 2 {
		return 0, 0, fmt.Errorf("window must be <from>..<to>")
	}
	from, err := parseInstant(parts[0])
	if err != nil {
		return 0, 0, fmt.Errorf("window from: %w", err)
	}
	to, err := parseInstant(parts[1])
	if err != nil {
		return 0, 0, fmt.Errorf("window to: %w", err)
	}
	if to <= from {
		return 0, 0, fmt.Errorf("window end must be after its start")
	}
	return from, to, nil
}
