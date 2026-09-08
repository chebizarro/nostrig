package coordination

import (
	"context"
	"fmt"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

// Quarantine visibility is a SERVICE READ RULE, and it is worth being exact
// about what that does and does not mean.
//
// The index stores every intake it has seen, admitted and quarantined alike.
// Filtering at write time would make a quarantine unrecoverable and destroy the
// one thing it exists for -- being listable by a triager who wants to release a
// false positive. So the rule lives here, at the boundary where a caller
// identity exists, and nowhere below it.
//
// It is emphatically not confidentiality. An intake request is a public
// kind-30910 event with public tags on every relay that stored it, a triage
// decision is a public kind-1900 event that names the intake it decided, and a
// local index on somebody's laptop is readable by whoever owns the laptop.
// Anybody willing to read a relay directly can see everything this rule
// withholds. What the rule buys is that ordinary queries -- a task list, a
// project board, a queue -- do not surface unmoderated submissions to people
// who did not ask to moderate anything. Presenting it as a security boundary
// would be theatre.

// IntakeReadAuthority is what a caller may see of a repository's intake.
type IntakeReadAuthority string

const (
	// IntakeReadOrdinary sees admitted intakes only.
	IntakeReadOrdinary IntakeReadAuthority = "ordinary"
	// IntakeReadTriager sees everything, because moderating a queue requires
	// being able to read what is in it.
	IntakeReadTriager IntakeReadAuthority = "triager"
)

// IntakeReadRule is the resolved answer for one caller.
type IntakeReadRule struct {
	// Authority is what the caller may see of other people's intakes.
	Authority IntakeReadAuthority `json:"authority"`
	// Caller is the authenticated public key, taken from the request's
	// signature rather than from a parameter. A `submitter=<pubkey>` argument
	// would let anybody read anybody's quarantine by asking nicely.
	Caller string `json:"caller"`
}

// Filter reports the store filter this rule permits.
//
// An ordinary caller gets the admitted-only filter, and a triager gets
// everything. There is no third case here: reading your own quarantined
// submission is served by OwnSubmissions rather than by widening this filter,
// because widening it would also widen every count and every page boundary.
func (r IntakeReadRule) Filter() indexstore.IntakeDispositionFilter {
	if r.Authority == IntakeReadTriager {
		return indexstore.IntakeDispositionFilterAll
	}
	return indexstore.IntakeDispositionFilterAdmitted
}

// OwnSubmissions reports whether the caller may additionally read their own
// intakes whatever their disposition.
//
// A submitter can always read their own. Without that, quarantine is a black
// hole: an outside contributor files a request, nothing happens, and there is
// no way for them to learn whether it was refused, lost, or simply not looked
// at yet. The objection -- that it tells a spammer they were caught -- does not
// survive contact with reality: a spammer already learns that from nothing
// happening, and can read the relay directly in any case. Being unable to tell
// a good-faith contributor why their request went nowhere is a much worse
// failure than telling a bad-faith one something they could already see.
func (r IntakeReadRule) OwnSubmissions() bool { return r.Caller != "" }

// ResolveIntakeReadRule decides what one authenticated caller may see.
//
// The caller is the verified signer of the request. Repository owners and
// triagers see everything; everybody else sees admitted intakes plus their own.
// An unresolvable authority resolves to ordinary rather than to triager, so a
// relay problem narrows what somebody sees instead of widening it.
func (a *IndexerAuthorizer) ResolveIntakeReadRule(ctx context.Context, repository, caller string, at int64) (IntakeReadRule, error) {
	rule := IntakeReadRule{Authority: IntakeReadOrdinary, Caller: caller}
	if a == nil || a.policy == nil || a.policy.resolver == nil {
		return rule, fmt.Errorf("%w: policy resolver is not configured", ErrPolicyUnresolved)
	}
	resolved, err := a.policy.resolver.ResolveCurrent(ctx, repository)
	if err != nil {
		return rule, err
	}
	if caller != "" && caller == resolved.RepositoryOwner {
		rule.Authority = IntakeReadTriager
		return rule, nil
	}
	if a.intake == nil || caller == "" {
		return rule, nil
	}
	// This is a live read by an authenticated caller asking what it may see NOW,
	// not the fold of a signed historical event, so it is checked against the
	// clock like any other dispatch: `at` is the instant of the request being
	// served. Answering it historically would let a lapsed triager keep reading
	// quarantines by naming an old instant.
	decision, err := a.intake.Resolve(ctx, teampolicy.PermissionRequest{
		Repository: repository, Signer: caller, CommandAt: at,
		Check: teampolicy.AuthorityCheckDispatchLive, Method: IntakeListMethod,
	})
	if err != nil {
		// Narrowing, never widening: an unresolved authority must not be able
		// to reveal a quarantine.
		return rule, nil
	}
	if decision.Resolution == indexstore.AuthorizationAllowed && triagerGrant(decision) {
		rule.Authority = IntakeReadTriager
	}
	return rule, nil
}

// VisibleIntakes applies a read rule to a listing.
//
// It filters before anything derived from the list is computed. Filtering
// afterwards -- or filtering rows but not counts -- would let an ordinary
// caller infer the quarantined population from a total, a page boundary, or a
// facet, which is the same leak arriving by arithmetic instead of by row.
func VisibleIntakes(rule IntakeReadRule, records []indexstore.IntakeTriageRecord) []indexstore.IntakeTriageRecord {
	if rule.Authority == IntakeReadTriager {
		return append([]indexstore.IntakeTriageRecord(nil), records...)
	}
	out := make([]indexstore.IntakeTriageRecord, 0, len(records))
	for _, record := range records {
		if VisibleIntake(rule, record) {
			out = append(out, record)
		}
	}
	return out
}

// VisibleIntake reports whether one caller may see one intake.
func VisibleIntake(rule IntakeReadRule, record indexstore.IntakeTriageRecord) bool {
	if rule.Authority == IntakeReadTriager {
		return true
	}
	if rule.OwnSubmissions() && record.Key.Submitter == rule.Caller {
		return true
	}
	if record.Disposition != protocol.IntakeDispositionAdmitted {
		return false
	}
	// Being admitted is not enough on its own. A disposition is trustworthy
	// when a triager decided it, or when the baseline was actually resolved; an
	// "admitted" that rests on neither is the index not yet knowing either way,
	// and showing it would pass an unmoderated submission off as an accepted
	// one.
	return record.DispositionEventID != "" || record.EvidenceCompleteness.AdmissionResolved
}

// IntakeListQuery builds the single store query one rule permits.
//
// The own-submission carve out is part of the same predicate rather than a
// second query. Two queries would each apply their own limit, return
// overlapping rows in incompatible orders, and leave a caller to reassemble
// page boundaries that cannot be reassembled -- and any total derived from them
// would still count what the rule was meant to withhold. One predicate,
// evaluated before ordering and limiting, is the only version of this that
// paginates correctly.
func IntakeListQuery(rule IntakeReadRule, repository string, limit int) indexstore.IntakeRequestQuery {
	query := indexstore.IntakeRequestQuery{
		Repository: repository, Disposition: rule.Filter(), Limit: limit,
	}
	if rule.Authority != IntakeReadTriager && rule.OwnSubmissions() {
		query.OrSubmitter = rule.Caller
	}
	return query
}

// IntakeDuplicateSuggestionsVisible reports whether one caller may be shown the
// triage-time duplicate hints for one intake.
//
// It is a SEPARATE question from whether they may see the intake, and the
// separation is the whole point. Everything above decides who may read a
// REQUEST -- a public kind-30910 event the submitter themselves wrote. A
// duplicate suggestion is not about the request at all: it is a list of this
// repository's TASKS, by identity and by title, selected because they resemble
// the request. Answering it under the intake rule would mean the act of filing
// a request buys the filer a keyword-shaped read of the repository's task
// corpus, one request at a time.
//
// So the own-submission carve out deliberately does NOT extend here. A
// submitter is often an outside contributor with no read authority over
// anything in this repository; they can always learn what happened to what they
// filed, and they can never learn what else exists by filing. Only a triager --
// which every repository owner is -- is shown the hints, because a triager is
// the caller who may already list the tasks the hints name, and the person the
// hint is for.
//
// The withheld answer is deliberately shaped as "no hints", never as "no such
// intake": a caller who may see their own request must still be told it exists.
// What they are not told is what it resembles.
func IntakeDuplicateSuggestionsVisible(rule IntakeReadRule, record indexstore.IntakeTriageRecord) bool {
	if !VisibleIntake(rule, record) {
		return false
	}
	return rule.Authority == IntakeReadTriager
}
