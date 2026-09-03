package protocol

import (
	"encoding/hex"
	"fmt"
	"math/bits"
	"sort"
	"strconv"

	gonostr "fiatjaf.com/nostr"
)

// Admission is derived, never authored.
//
// Nothing in this file lets anybody state that a submission is spam. A
// disposition is the conclusion of an owner-signed rule applied to a signed
// event, so two honest evaluators -- a relay-direct client and a server-side
// projector -- reach the same conclusion from the same facts and no reader has
// to trust a moderator's word for it. A triager who disagrees publishes
// `triage/admission-set`, which is a visible, attributed override rather than a
// silent rewrite of the baseline.
//
// Three outcomes are kept distinct, because collapsing them is how a temporary
// indexing gap turns into a permanent accusation:
//
//  1. Invalid: malformed schema, tags, coordinates, or signature. Refused by
//     structural validation; never reaches this file.
//  2. Unresolved: structurally valid, but the applicable policy revision could
//     not be resolved. This file returns an error, not a quarantine.
//  3. Quarantined: valid and evaluable, and it failed the owner's rule.
//
// Quarantine is not deletion and not confidentiality. A quarantined submission
// is a signed event that exists and stays listable to triagers with stable
// reason codes; it is simply omitted from ordinary queries. It is public on
// every relay that stored it, its tags are public, and no protocol can promise
// that a relay retained or a node accepted it -- storage quotas and abuse
// controls remain a node's own business.
const (
	// MaxIntakeDifficultyBits bounds a declared proof-of-work target at the
	// width of an event ID.
	MaxIntakeDifficultyBits = 256
	// MaxIntakeAllowlist bounds the intake allowlist.
	MaxIntakeAllowlist = 1024
)

// IntakeModeV1 is the closed vocabulary of who may submit an intake request.
//
// A policy written before intake existed carries no settings at all, and that
// resolves to IntakeModeDisabled: a repository accepts submissions from
// non-writers only once its owner has said so. An unknown spelling is refused
// rather than degraded, so a future mode cannot be silently read as a
// permissive one.
type IntakeModeV1 string

const (
	// IntakeModeDisabled is the implicit default. Writers may still submit --
	// they can already author anything -- but nobody else may.
	IntakeModeDisabled IntakeModeV1 = "disabled"
	// IntakeModeAllowlist admits exactly the public keys the owner listed.
	IntakeModeAllowlist IntakeModeV1 = "allowlist"
	// IntakeModeAnyone admits any structurally valid submission. It is the
	// open-repository setting, and an owner choosing it is accepting that
	// triage is the spam control.
	IntakeModeAnyone IntakeModeV1 = "anyone"
	// IntakeModeProofOfWork admits a submission that carries NIP-13 work at or
	// above the declared difficulty. It is a cost, not an identity check.
	IntakeModeProofOfWork IntakeModeV1 = "proof-of-work"
)

var intakeModes = map[IntakeModeV1]struct{}{
	IntakeModeDisabled: {}, IntakeModeAllowlist: {},
	IntakeModeAnyone: {}, IntakeModeProofOfWork: {},
}

func (m IntakeModeV1) Valid() bool {
	_, ok := intakeModes[m]
	return ok
}

// IntakeModes returns the complete sorted mode vocabulary so consumers and
// documentation are checked against it rather than a hand-maintained copy.
func IntakeModes() []IntakeModeV1 {
	out := make([]IntakeModeV1, 0, len(intakeModes))
	for mode := range intakeModes {
		out = append(out, mode)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// IntakeDispositionV1 is the closed vocabulary of whether a submission enters
// ordinary triage.
type IntakeDispositionV1 string

const (
	IntakeDispositionAdmitted    IntakeDispositionV1 = "admitted"
	IntakeDispositionQuarantined IntakeDispositionV1 = "quarantined"
)

func (d IntakeDispositionV1) Valid() bool {
	return d == IntakeDispositionAdmitted || d == IntakeDispositionQuarantined
}

// IntakeDispositions returns the complete sorted disposition vocabulary.
func IntakeDispositions() []IntakeDispositionV1 {
	return []IntakeDispositionV1{IntakeDispositionAdmitted, IntakeDispositionQuarantined}
}

// IntakeAdmissionReasonV1 is the closed vocabulary of why a submission was
// quarantined. Callers branch on these and a UI localizes them; a free-text
// message would make both impossible and would put an evaluator's prose in a
// place that reads like a finding of fact.
type IntakeAdmissionReasonV1 string

const (
	// IntakeReasonDisabled is a non-writer submitting where the owner has not
	// opened intake.
	IntakeReasonDisabled IntakeAdmissionReasonV1 = "intake-disabled"
	// IntakeReasonNotAllowlisted is a submitter absent from the allowlist.
	IntakeReasonNotAllowlisted IntakeAdmissionReasonV1 = "submitter-not-allowlisted"
	// IntakeReasonWorkMissing is a submission with no NIP-13 commitment where
	// work is required.
	IntakeReasonWorkMissing IntakeAdmissionReasonV1 = "proof-of-work-missing"
	// IntakeReasonWorkUnderDeclared is a commitment whose declared target is
	// below the repository's minimum. Grinding to a lower target and hoping is
	// not the same statement as committing to the required one.
	IntakeReasonWorkUnderDeclared IntakeAdmissionReasonV1 = "proof-of-work-target-too-low"
	// IntakeReasonWorkInsufficient is a commitment whose event ID does not
	// actually carry the work it declared.
	IntakeReasonWorkInsufficient IntakeAdmissionReasonV1 = "proof-of-work-insufficient"
)

var intakeAdmissionReasons = map[IntakeAdmissionReasonV1]struct{}{
	IntakeReasonDisabled: {}, IntakeReasonNotAllowlisted: {},
	IntakeReasonWorkMissing: {}, IntakeReasonWorkUnderDeclared: {},
	IntakeReasonWorkInsufficient: {},
}

func (r IntakeAdmissionReasonV1) Valid() bool {
	_, ok := intakeAdmissionReasons[r]
	return ok
}

// IntakeAdmissionReasons returns the complete sorted reason vocabulary.
func IntakeAdmissionReasons() []IntakeAdmissionReasonV1 {
	out := make([]IntakeAdmissionReasonV1, 0, len(intakeAdmissionReasons))
	for reason := range intakeAdmissionReasons {
		out = append(out, reason)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// AppliedRepositoryPolicyV1 is one repository policy revision together with the
// claim about where it came from.
//
// `manifest.repository-policy.v1` carries no repository field -- the anchor is
// the entity's scope -- so a bare policy struct and a repository argument can
// silently disagree, and a policy fetched for one repository would then supply
// writers and intake settings for another. This type is the one place that
// claim is stated, so it can be checked as far as it is checkable: the policy
// coordinate must name this repository, and the revision must be a real event
// ID. What it cannot do is prove that the revision is genuinely the one in
// force; that is the resolver's job, and a caller who cannot resolve it must
// say so rather than pass a guess.
type AppliedRepositoryPolicyV1 struct {
	// Repository is the kind-30617 coordinate the policy governs.
	Repository string
	// Policy is the canonical policy:<repository>:current entity coordinate.
	Policy string
	// PolicyEventID is the exact revision resolved as being in force.
	PolicyEventID string
	// Settings is the decoded policy payload of that revision.
	Settings RepositoryPolicy
}

// Validate checks everything about an applied policy that is checkable without
// an index.
func (a AppliedRepositoryPolicyV1) Validate() error {
	if err := validateRepositoryCoordinate(a.Repository); err != nil {
		return fmt.Errorf("applied policy repository: %w", err)
	}
	if err := validatePolicyCoordinate(a.Policy, a.Repository); err != nil {
		return fmt.Errorf("applied policy coordinate: %w", err)
	}
	if !lowerHexID(a.PolicyEventID) {
		return fmt.Errorf("applied policy revision must be a lowercase event ID")
	}
	if err := ValidateRepositoryPolicy(a.Settings); err != nil {
		return fmt.Errorf("applied repository policy: %w", err)
	}
	return nil
}

// Owner returns the repository owner the applied policy governs.
func (a AppliedRepositoryPolicyV1) Owner() (string, error) {
	return RepositoryCoordinateOwner(a.Repository)
}

// IntakeEventEvidenceV1 is the already-verified event evidence an admission
// decision is made from.
//
// It carries the author and event ID rather than the whole event because the
// evaluator must not be able to reach anything else: an evaluator that could
// read the payload could start admitting requests for what they said, which is
// a triage decision wearing a moderation costume. NonceTargets are the declared
// NIP-13 targets, which the event ID alone cannot supply -- a miner without a
// declared target can grind to whatever difficulty it happened to reach and
// present the luckiest result as intent.
type IntakeEventEvidenceV1 struct {
	Author       string
	EventID      string
	NonceTargets []int
}

// Validate bounds evidence that did not come from IntakeEventEvidence.
//
// The extractor enforces "at most one nonce tag" against a real event, but this
// struct is exported and a rebuild reconstructs it from stored rows. Trusting
// the extractor's invariant everywhere would mean a value built any other way
// could carry two declared targets, and a conservative "take the lowest" rule
// would then let [30, 1] satisfy a 1-bit requirement with 30 bits of luck --
// admitting a submission that declared nothing of the sort.
func (e IntakeEventEvidenceV1) Validate() error {
	if !lowerHexID(e.Author) {
		return fmt.Errorf("intake submitter must be a lowercase public key")
	}
	if !lowerHexID(e.EventID) {
		return fmt.Errorf("intake event id must be a lowercase event ID")
	}
	if len(e.NonceTargets) > 1 {
		return fmt.Errorf("an intake event declares at most one proof-of-work target, not %d", len(e.NonceTargets))
	}
	for _, target := range e.NonceTargets {
		if target < 0 || target > MaxIntakeDifficultyBits {
			return fmt.Errorf("declared proof-of-work target must be 0..%d", MaxIntakeDifficultyBits)
		}
	}
	return nil
}

// IntakeAdmissionV1 is the complete derived admission decision, including the
// inputs that produced it so a reader can recompute rather than believe it.
type IntakeAdmissionV1 struct {
	Disposition IntakeDispositionV1       `json:"disposition"`
	Mode        IntakeModeV1              `json:"mode"`
	Reasons     []IntakeAdmissionReasonV1 `json:"reasons,omitempty"`
	// PolicyEventID is the revision this decision was derived from, so a
	// reader can recompute it rather than believe it.
	PolicyEventID string `json:"policy_event_id"`
	// SubmitterIsWriter records that the writer path was taken. A writer is
	// admitted in every mode, including disabled, because a writer can already
	// author anything in the repository: refusing their intake request would
	// only push the same work through a different door.
	SubmitterIsWriter bool `json:"submitter_is_writer"`
	// RequiredDifficultyBits and ObservedDifficultyBits are populated in
	// proof-of-work mode. Observed is measured in leading zero *bits* of the
	// event ID, not hex characters.
	RequiredDifficultyBits int `json:"required_difficulty_bits,omitempty"`
	DeclaredDifficultyBits int `json:"declared_difficulty_bits,omitempty"`
	ObservedDifficultyBits int `json:"observed_difficulty_bits,omitempty"`
}

// Admitted reports whether the baseline decision lets a submission into
// ordinary triage.
func (a IntakeAdmissionV1) Admitted() bool {
	return a.Disposition == IntakeDispositionAdmitted
}

// EvaluateIntakeAdmission derives the baseline disposition of one submission.
//
// applied must be the policy revision in force for the repository when the
// request is projected, not the revision the request happens to pin. A
// request's own policy pin is audit evidence of what its submitter was told;
// deciding admission from it would let an outsider keep an obsolete permissive
// policy alive indefinitely by continuing to name it after the owner closed
// intake. Deciding from the policy in force is also what keeps an owner's later
// revision from retroactively quarantining requests made under the old one: the
// disposition is recomputed, not frozen.
//
// It is pure. It reads no clock, no index, and no network, and it never reports
// a quarantine for evidence it could not resolve -- an unresolvable input is an
// error, because "I could not tell" and "this is spam" are different statements
// and only one of them belongs beside somebody's name.
func EvaluateIntakeAdmission(applied AppliedRepositoryPolicyV1, evidence IntakeEventEvidenceV1) (IntakeAdmissionV1, error) {
	if err := applied.Validate(); err != nil {
		return IntakeAdmissionV1{}, err
	}
	policy := applied.Settings
	owner, err := applied.Owner()
	if err != nil {
		return IntakeAdmissionV1{}, err
	}
	if err := evidence.Validate(); err != nil {
		return IntakeAdmissionV1{}, err
	}
	settings := policy.ResolvedIntakeSettings()
	if !settings.Mode.Valid() {
		return IntakeAdmissionV1{}, fmt.Errorf("unknown intake mode %q", settings.Mode)
	}

	admission := IntakeAdmissionV1{Mode: settings.Mode, PolicyEventID: applied.PolicyEventID}
	// Repository owners are implicit writers, exactly as they are for every
	// other policy list.
	if evidence.Author == owner || containsPolicyPubKey(policy.Writers, evidence.Author) {
		admission.SubmitterIsWriter = true
		admission.Disposition = IntakeDispositionAdmitted
		return admission, nil
	}

	switch settings.Mode {
	case IntakeModeDisabled:
		admission.Disposition = IntakeDispositionQuarantined
		admission.Reasons = []IntakeAdmissionReasonV1{IntakeReasonDisabled}
	case IntakeModeAnyone:
		admission.Disposition = IntakeDispositionAdmitted
	case IntakeModeAllowlist:
		if containsPolicyPubKey(settings.Allowlist, evidence.Author) {
			admission.Disposition = IntakeDispositionAdmitted
		} else {
			admission.Disposition = IntakeDispositionQuarantined
			admission.Reasons = []IntakeAdmissionReasonV1{IntakeReasonNotAllowlisted}
		}
	case IntakeModeProofOfWork:
		admission = evaluateIntakeProofOfWork(admission, settings.MinDifficultyBits, evidence)
	}
	return admission, nil
}

// IntakeEventEvidence extracts the admission evidence of one intake event. The
// nonce tag shape is validated first, so a malformed commitment is a refusal
// rather than a silently ignored one.
func IntakeEventEvidence(event *gonostr.Event) (IntakeEventEvidenceV1, error) {
	if event == nil {
		return IntakeEventEvidenceV1{}, fmt.Errorf("event is nil")
	}
	if err := ValidateIntakeNonceTags(event); err != nil {
		return IntakeEventEvidenceV1{}, err
	}
	evidence := IntakeEventEvidenceV1{Author: event.PubKey.Hex(), EventID: event.ID.Hex()}
	for _, tag := range event.Tags {
		if len(tag) != 3 || tag[0] != TagNonce {
			continue
		}
		target, ok := parseDifficultyBits(tag[2])
		if !ok {
			return IntakeEventEvidenceV1{}, fmt.Errorf("a nonce tag target difficulty must be 0..%d", MaxIntakeDifficultyBits)
		}
		evidence.NonceTargets = append(evidence.NonceTargets, target)
	}
	return evidence, nil
}

// IntakeDifficultyBits counts the leading zero bits of a lowercase event ID.
//
// Bits, not hex characters: NIP-13 measures work in bits, and counting nibbles
// would silently round every requirement up to a multiple of four -- making a
// declared difficulty of 21 either unreachable or trivially satisfied
// depending on which way the implementation rounded.
func IntakeDifficultyBits(eventID string) (int, error) {
	if !lowerHexID(eventID) {
		return 0, fmt.Errorf("event id must be a lowercase event ID")
	}
	raw, err := hex.DecodeString(eventID)
	if err != nil {
		return 0, fmt.Errorf("event id must be hex: %w", err)
	}
	count := 0
	for _, b := range raw {
		if b == 0 {
			count += 8
			continue
		}
		count += bits.LeadingZeros8(b)
		break
	}
	return count, nil
}

func evaluateIntakeProofOfWork(admission IntakeAdmissionV1, required int, evidence IntakeEventEvidenceV1) IntakeAdmissionV1 {
	admission.RequiredDifficultyBits = required
	observed, err := IntakeDifficultyBits(evidence.EventID)
	if err != nil {
		// Unreachable: the event ID was validated as lowercase hex before this
		// point. Treated as no observed work rather than panicking, so a future
		// caller that skips the check fails closed.
		observed = 0
	}
	admission.ObservedDifficultyBits = observed
	if len(evidence.NonceTargets) == 0 {
		admission.Disposition = IntakeDispositionQuarantined
		admission.Reasons = []IntakeAdmissionReasonV1{IntakeReasonWorkMissing}
		return admission
	}
	// Exactly one target, guaranteed by IntakeEventEvidenceV1.Validate. There is
	// deliberately no "lowest of several" rule: choosing among declarations
	// would let a submission that declared two things be judged by whichever
	// one happened to suit it.
	declared := evidence.NonceTargets[0]
	admission.DeclaredDifficultyBits = declared
	var reasons []IntakeAdmissionReasonV1
	if declared < required {
		reasons = append(reasons, IntakeReasonWorkUnderDeclared)
	}
	if observed < required || observed < declared {
		reasons = append(reasons, IntakeReasonWorkInsufficient)
	}
	if len(reasons) == 0 {
		admission.Disposition = IntakeDispositionAdmitted
		return admission
	}
	admission.Disposition = IntakeDispositionQuarantined
	admission.Reasons = reasons
	return admission
}

func parseDifficultyBits(value string) (int, bool) {
	if value == "" || len(value) > 3 || !decimalDigits(value) {
		return 0, false
	}
	bitCount, err := strconv.Atoi(value)
	if err != nil || bitCount < 0 || bitCount > MaxIntakeDifficultyBits {
		return 0, false
	}
	return bitCount, true
}

// containsPolicyPubKey reports membership in a canonical sorted unique policy
// list. It is a linear scan rather than a binary search because the lists are
// bounded and a scan cannot be wrong about an input that turned out not to be
// sorted -- a binary search would silently miss an entry instead.
func containsPolicyPubKey(values []string, value string) bool {
	for _, candidate := range values {
		if candidate == value {
			return true
		}
	}
	return false
}
