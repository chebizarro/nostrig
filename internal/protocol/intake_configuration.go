package protocol

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"sort"
	"strings"
)

// Intake configuration is the owner's operational statement about intake:
// which service-level windows exist and which one a submission is measured
// against.
//
// It is its own replaceable entity rather than a block inside the repository
// policy, following the same reasoning the workflow-configuration entity was
// split out for: shortening a response window from three days to one is routine
// operational configuration, and if it lived in the owner-signed authorization
// anchor then every such edit would be a policy revision, and every
// authorization decision in the repository would have to be re-pinned against
// it. What stays in the policy is the part that is authorization -- who may
// submit at all.
const SchemaIntakeConfigurationV1 = "manifest.intake-configuration.v1"

// IntakeConfigurationEntityID is the single configuration identity per
// repository. History remains available by event ID and relay history, exactly
// as it does for the policy entity.
const IntakeConfigurationEntityID = "current"

// Frozen intake configuration bounds.
const (
	// MaxIntakeSLAPolicies bounds how many named windows one repository
	// declares.
	MaxIntakeSLAPolicies = 16
	// MaxIntakeSLAWindowSeconds bounds one window at 365 days. A window is
	// added to a signed instant, so an unbounded one is an overflow waiting to
	// be reached rather than a useful commitment.
	MaxIntakeSLAWindowSeconds = int64(365 * 24 * 60 * 60)
)

// IntakeSLAPolicyV1 is one named pair of service-level windows, measured in
// seconds from the submission's signed instant.
type IntakeSLAPolicyV1 struct {
	ID string `json:"id"`
	// RespondWithinSeconds is the window in which a request must receive its
	// first triage decision of any kind.
	RespondWithinSeconds int64 `json:"respond_within_seconds"`
	// ResolveWithinSeconds is the window in which a request must reach a
	// terminal decision. It is never shorter than the response window.
	ResolveWithinSeconds int64 `json:"resolve_within_seconds"`
}

// IntakeConfigurationV1 is the closed typed payload of a kind-30910
// intake-configuration entity.
type IntakeConfigurationV1 struct {
	Schema        string `json:"schema"`
	Repository    string `json:"repository"`
	Policy        string `json:"policy"`
	PolicyEventID string `json:"policy_event_id"`
	// SLAPolicies is sorted by ID and unique. It may be empty: a repository
	// that accepts intake without a service-level commitment is a coherent
	// configuration, and pretending otherwise would force an owner to invent a
	// deadline they never promised.
	SLAPolicies []IntakeSLAPolicyV1 `json:"sla_policies,omitempty"`
	// DefaultSLAPolicy is the one policy a requester's submission may name. A
	// requester never chooses among the declared policies -- see
	// IntakeRequestV1.SLAPolicy for why -- so this is the only selection that
	// exists in V1.
	DefaultSLAPolicy string `json:"default_sla_policy,omitempty"`
}

// IntakeConfigurationDValue builds intake-config:<encoded-repository>:current.
func IntakeConfigurationDValue(repository string) (string, error) {
	if err := validateRepositoryCoordinate(repository); err != nil {
		return "", fmt.Errorf("intake configuration repository: %w", err)
	}
	return EntityDValue(EntityIntakeConfiguration, repository, IntakeConfigurationEntityID)
}

// IntakeConfigurationCoordinate builds the addressable kind-30910 coordinate of
// one repository's intake configuration.
//
// The author is the repository owner, and the owner is part of the repository
// coordinate, so this coordinate is fully determined by the repository. A
// relay-direct client can therefore ask for the configuration without first
// discovering who is allowed to have written it.
func IntakeConfigurationCoordinate(repository string) (string, error) {
	owner, err := RepositoryCoordinateOwner(repository)
	if err != nil {
		return "", err
	}
	return EntityCoordinate(EntityIntakeConfiguration, owner, repository, IntakeConfigurationEntityID)
}

// ParseIntakeConfigurationCoordinate decomposes a configuration coordinate and
// proves that its author is the repository owner it claims to configure.
func ParseIntakeConfigurationCoordinate(coordinate string) (owner, repository string, err error) {
	parts := strings.SplitN(coordinate, ":", 3)
	repository, id, err := parseEntityCoordinate(coordinate, EntityIntakeConfiguration)
	if err != nil {
		return "", "", err
	}
	if id != IntakeConfigurationEntityID {
		return "", "", fmt.Errorf("intake configuration coordinate id must be %s", IntakeConfigurationEntityID)
	}
	repositoryOwner, err := RepositoryCoordinateOwner(repository)
	if err != nil {
		return "", "", fmt.Errorf("intake configuration coordinate scope: %w", err)
	}
	owner = parts[1]
	if owner != repositoryOwner {
		return "", "", fmt.Errorf("intake configuration coordinate author is not the repository owner")
	}
	return owner, repository, nil
}

// CanonicalIntakeConfigurationV1 validates a configuration payload and returns
// its canonical form.
func CanonicalIntakeConfigurationV1(input IntakeConfigurationV1) (IntakeConfigurationV1, error) {
	payload := input
	if payload.Schema != SchemaIntakeConfigurationV1 {
		return IntakeConfigurationV1{}, fmt.Errorf("intake configuration schema must be %s", SchemaIntakeConfigurationV1)
	}
	if err := validateRepositoryCoordinate(payload.Repository); err != nil {
		return IntakeConfigurationV1{}, fmt.Errorf("repository: %w", err)
	}
	if err := validatePolicyCoordinate(payload.Policy, payload.Repository); err != nil {
		return IntakeConfigurationV1{}, fmt.Errorf("policy: %w", err)
	}
	if !lowerHexID(payload.PolicyEventID) {
		return IntakeConfigurationV1{}, fmt.Errorf("policy_event_id must be a lowercase event ID")
	}
	if len(payload.SLAPolicies) > MaxIntakeSLAPolicies {
		return IntakeConfigurationV1{}, fmt.Errorf("at most %d sla policies are allowed", MaxIntakeSLAPolicies)
	}
	if len(payload.SLAPolicies) == 0 {
		payload.SLAPolicies = nil
	} else {
		policies := append([]IntakeSLAPolicyV1(nil), payload.SLAPolicies...)
		sort.Slice(policies, func(i, j int) bool { return policies[i].ID < policies[j].ID })
		for index, policy := range policies {
			if !teamPolicyIdentifier(policy.ID) {
				return IntakeConfigurationV1{}, fmt.Errorf("sla policy id %q must be a canonical lowercase identifier no longer than %d bytes", policy.ID, MaxTeamPolicyIdentifierBytes)
			}
			if index > 0 && policies[index-1].ID == policy.ID {
				return IntakeConfigurationV1{}, fmt.Errorf("sla policy id %q is repeated", policy.ID)
			}
			if err := validateIntakeSLAWindow("respond_within_seconds", policy.RespondWithinSeconds); err != nil {
				return IntakeConfigurationV1{}, fmt.Errorf("sla policy %q: %w", policy.ID, err)
			}
			if err := validateIntakeSLAWindow("resolve_within_seconds", policy.ResolveWithinSeconds); err != nil {
				return IntakeConfigurationV1{}, fmt.Errorf("sla policy %q: %w", policy.ID, err)
			}
			if policy.ResolveWithinSeconds < policy.RespondWithinSeconds {
				return IntakeConfigurationV1{}, fmt.Errorf("sla policy %q resolves before it responds", policy.ID)
			}
		}
		payload.SLAPolicies = policies
	}

	if payload.DefaultSLAPolicy != "" {
		if !teamPolicyIdentifier(payload.DefaultSLAPolicy) {
			return IntakeConfigurationV1{}, fmt.Errorf("default_sla_policy must be a canonical lowercase identifier")
		}
		if _, ok := intakeSLAPolicyByID(payload.SLAPolicies, payload.DefaultSLAPolicy); !ok {
			return IntakeConfigurationV1{}, fmt.Errorf("default_sla_policy %q is not declared", payload.DefaultSLAPolicy)
		}
	}
	return payload, nil
}

// ValidateIntakeConfiguration reports whether a configuration is valid and
// already canonical.
func ValidateIntakeConfiguration(payload IntakeConfigurationV1) error {
	canonical, err := CanonicalIntakeConfigurationV1(payload)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(canonical, payload) {
		return fmt.Errorf("intake configuration is not canonically ordered")
	}
	return nil
}

// ValidateIntakeConfigurationSigner proves the configuration was signed by the
// owner of the repository it configures.
//
// The check is structural rather than a lookup: a kind-30617 coordinate names
// its owner, so a configuration signed by anybody else is refused without
// consulting any index. A delegated key can never author one, for the same
// reason it cannot author an organization.
func ValidateIntakeConfigurationSigner(payload IntakeConfigurationV1, signer string) error {
	owner, err := RepositoryCoordinateOwner(payload.Repository)
	if err != nil {
		return err
	}
	if !lowerHexID(signer) {
		return fmt.Errorf("intake configuration signer must be a lowercase public key")
	}
	if signer != owner {
		return fmt.Errorf("intake configuration must be signed by the repository owner")
	}
	return nil
}

// BuildIntakeConfigurationEntity constructs the kind-30910 configuration
// entity, so `d` is intake-config:<encoded-repository>:current.
func BuildIntakeConfigurationEntity(payload IntakeConfigurationV1) (CollaborationEntity, error) {
	canonical, err := CanonicalIntakeConfigurationV1(payload)
	if err != nil {
		return CollaborationEntity{}, err
	}
	return buildTeamPolicyEntity(EntityIntakeConfiguration, canonical.Repository, IntakeConfigurationEntityID, canonical)
}

// DecodeIntakeConfiguration strictly decodes a configuration entity and proves
// that its generic identity agrees with its typed payload.
func DecodeIntakeConfiguration(entity CollaborationEntity) (IntakeConfigurationV1, error) {
	if entity.Schema != SchemaCollaborationEntityV1 {
		return IntakeConfigurationV1{}, fmt.Errorf("unsupported collaboration entity schema %q", entity.Schema)
	}
	if entity.Type != EntityIntakeConfiguration {
		return IntakeConfigurationV1{}, fmt.Errorf("entity is not an intake configuration")
	}
	var payload IntakeConfigurationV1
	if err := strictFormulaDecode(entity.Data, &payload); err != nil {
		return IntakeConfigurationV1{}, fmt.Errorf("decode intake configuration: %w", err)
	}
	if err := ValidateIntakeConfiguration(payload); err != nil {
		return IntakeConfigurationV1{}, err
	}
	if entity.Scope != payload.Repository || entity.ID != IntakeConfigurationEntityID {
		return IntakeConfigurationV1{}, fmt.Errorf("intake configuration entity identity does not match data")
	}
	return payload, nil
}

// IntakeConfigurationDigest is the stable identity of one canonical
// configuration payload.
func IntakeConfigurationDigest(payload IntakeConfigurationV1) (string, error) {
	canonical, err := CanonicalIntakeConfigurationV1(payload)
	if err != nil {
		return "", err
	}
	encoded, err := json.Marshal(canonical)
	if err != nil {
		return "", fmt.Errorf("encode intake configuration: %w", err)
	}
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:]), nil
}

// SLAPolicy returns one declared policy by ID.
func (c IntakeConfigurationV1) SLAPolicy(id string) (IntakeSLAPolicyV1, bool) {
	return intakeSLAPolicyByID(c.SLAPolicies, id)
}

// SelectableSLAPolicy returns the one policy a request may name, if any.
//
// A requester does not choose among the declared policies. Free selection would
// let a hostile requester pick the slowest window to suppress a breach or the
// tightest to manufacture one, and there is no owner-signed rule yet that says
// which requester gets which window. Until there is, the default is the only
// selectable policy.
func (c IntakeConfigurationV1) SelectableSLAPolicy() (IntakeSLAPolicyV1, bool) {
	if c.DefaultSLAPolicy == "" {
		return IntakeSLAPolicyV1{}, false
	}
	return c.SLAPolicy(c.DefaultSLAPolicy)
}

// ValidateIntakeRequestSLASelection enforces the rule that a requester does not
// choose their own service-level window.
//
// It cannot live in the request canonicalizer, which has no configuration to
// check against, so it is exported for the projection to apply once it has
// resolved the pinned configuration revision. It is code rather than prose
// precisely because the alternative -- documenting the rule and enforcing it
// nowhere -- is how a hostile requester ends up selecting the slowest window to
// suppress a breach.
//
// configurationEventID is the event ID of the configuration revision supplied.
// A request that pins a different revision is not evaluated against this one:
// the caller must resolve the revision the request named, or report the SLA
// unresolved.
func ValidateIntakeRequestSLASelection(request IntakeRequestV1, configuration IntakeConfigurationV1, configurationEventID string) error {
	if err := ValidateIntakeConfiguration(configuration); err != nil {
		return fmt.Errorf("applicable intake configuration: %w", err)
	}
	if configuration.Repository != request.Repository {
		return fmt.Errorf("intake configuration is not the request repository's")
	}
	if !lowerHexID(configurationEventID) {
		return fmt.Errorf("configuration revision must be a lowercase event ID")
	}
	selectable, hasDefault := configuration.SelectableSLAPolicy()
	if request.SLAPolicy == "" {
		// Naming no policy is well formed, and it means no service-level
		// commitment applies -- it does not mean "apply whatever the current
		// default is".
		//
		// Falling back to a supplied default would make the deadline depend on
		// which configuration revision the evaluator happened to hold: one
		// projector reading a 72-hour default and another reading a 24-hour
		// default would derive different deadlines for the same signed
		// request, and rebuild equivalence would fail. A deadline is either
		// pinned by the request or it does not exist.
		//
		// Nothing is dodged by omitting it, because an SLA is the repository's
		// commitment to the requester rather than an obligation on them: a
		// requester who omits it only deprives themselves of a deadline.
		return nil
	}
	if request.ConfigurationEventID != configurationEventID {
		return fmt.Errorf("request pins intake configuration %s, not %s", request.ConfigurationEventID, configurationEventID)
	}
	if !hasDefault {
		return fmt.Errorf("request names sla policy %q but the repository declares no default", request.SLAPolicy)
	}
	if request.SLAPolicy != selectable.ID {
		return fmt.Errorf("request names sla policy %q; only the repository default %q is selectable", request.SLAPolicy, selectable.ID)
	}
	return nil
}

// EffectiveIntakeSLAPolicy returns the policy a request is measured against.
//
// It is exactly the policy the request pinned, and nothing else. A request that
// named none has no deadline, deterministically, so two evaluators holding
// different configuration revisions cannot derive different deadlines for the
// same signed request -- which is what rebuild equivalence requires.
func EffectiveIntakeSLAPolicy(request IntakeRequestV1, configuration IntakeConfigurationV1, configurationEventID string) (IntakeSLAPolicyV1, bool, error) {
	if err := ValidateIntakeRequestSLASelection(request, configuration, configurationEventID); err != nil {
		return IntakeSLAPolicyV1{}, false, err
	}
	if request.SLAPolicy == "" {
		return IntakeSLAPolicyV1{}, false, nil
	}
	policy, ok := configuration.SLAPolicy(request.SLAPolicy)
	if !ok {
		return IntakeSLAPolicyV1{}, false, fmt.Errorf("sla policy %q is not declared by the pinned configuration", request.SLAPolicy)
	}
	return policy, true, nil
}

// IntakeSLADeadlinesV1 is the pair of instants one request is measured against.
//
// These are deterministic protocol-time targets derived from the submission's
// own signed instant, and that is exactly as much as they claim. The signed
// instant is chosen by the submitter, who is by construction an outsider, so a
// request can be backdated or future-dated; a deadline derived from it is not
// evidence that a repository received or answered anything within a real-world
// service commitment. Contractual compliance needs a trusted receipt event from
// somebody the repository trusts, and this contract deliberately does not imply
// that it has one.
type IntakeSLADeadlinesV1 struct {
	RespondBy int64 `json:"respond_by"`
	ResolveBy int64 `json:"resolve_by"`
}

// IntakeSLADeadlines derives the deadlines of one request. It is pure: the same
// signed instant and the same owner-signed window always give the same answer,
// so a relay-direct client and a server-side evaluator cannot disagree about
// when a request was due.
func IntakeSLADeadlines(submittedAt int64, policy IntakeSLAPolicyV1) (IntakeSLADeadlinesV1, error) {
	if submittedAt <= 0 {
		return IntakeSLADeadlinesV1{}, fmt.Errorf("intake sla deadlines require a positive submitted_at")
	}
	if err := validateIntakeSLAWindow("respond_within_seconds", policy.RespondWithinSeconds); err != nil {
		return IntakeSLADeadlinesV1{}, err
	}
	if err := validateIntakeSLAWindow("resolve_within_seconds", policy.ResolveWithinSeconds); err != nil {
		return IntakeSLADeadlinesV1{}, err
	}
	if policy.ResolveWithinSeconds < policy.RespondWithinSeconds {
		return IntakeSLADeadlinesV1{}, fmt.Errorf("sla policy resolves before it responds")
	}
	respondBy, err := addSeconds(submittedAt, policy.RespondWithinSeconds)
	if err != nil {
		return IntakeSLADeadlinesV1{}, err
	}
	resolveBy, err := addSeconds(submittedAt, policy.ResolveWithinSeconds)
	if err != nil {
		return IntakeSLADeadlinesV1{}, err
	}
	return IntakeSLADeadlinesV1{RespondBy: respondBy, ResolveBy: resolveBy}, nil
}

// IntakeSLABreached reports whether one deadline was missed.
//
// satisfiedAt is the signed instant of the earliest qualifying decision, or
// zero when none has been observed. A decision satisfies a deadline only if it
// happened at or before it, so a late answer is a breach that answering does
// not erase; an unanswered request breaches only once the evaluation instant
// has passed the deadline, because "not yet due" and "missed" are different
// facts.
func IntakeSLABreached(deadline, satisfiedAt, evaluationInstant int64) bool {
	if deadline <= 0 {
		return false
	}
	if evaluationInstant <= deadline {
		// Nothing has been missed until the deadline has passed. Checking
		// satisfaction first would let an inconsistent input -- a decision
		// signed after the evaluation instant -- report a breach of a deadline
		// that has not arrived.
		return false
	}
	if satisfiedAt > 0 {
		return satisfiedAt > deadline
	}
	return true
}

// IntakeSLAResponseOperations lists the triage operations that answer a
// request. Every decision is an answer, including declining, snoozing, and a
// requester withdrawing their own request:
// telling somebody "not now" within the window is what the response window
// promises. Moderating the queue is not, so admission-set is absent.
func IntakeSLAResponseOperations() []OperationName {
	return []OperationName{OpTriageAccept, OpTriageDecline, OpTriageMerge, OpTriageRoute, OpTriageSnooze, OpTriageWithdraw}
}

// IntakeSLAResolutionOperations lists the triage operations that settle a
// request. Withdrawal settles the requester's obligation even though it is not
// a triager decision. Snoozing and routing defer rather than settle, so neither
// stops the resolution clock.
func IntakeSLAResolutionOperations() []OperationName {
	return []OperationName{OpTriageAccept, OpTriageDecline, OpTriageMerge, OpTriageWithdraw}
}

func intakeSLAPolicyByID(policies []IntakeSLAPolicyV1, id string) (IntakeSLAPolicyV1, bool) {
	for _, policy := range policies {
		if policy.ID == id {
			return policy, true
		}
	}
	return IntakeSLAPolicyV1{}, false
}

func validateIntakeSLAWindow(field string, seconds int64) error {
	if seconds <= 0 {
		return fmt.Errorf("%s must be positive", field)
	}
	if seconds > MaxIntakeSLAWindowSeconds {
		return fmt.Errorf("%s must not exceed %d seconds", field, MaxIntakeSLAWindowSeconds)
	}
	return nil
}

// addSeconds adds a bounded window to a signed instant with a checked overflow.
// The bounds already make overflow unreachable for any real instant; the check
// stays because "unreachable" is a property of today's bounds, not of the type.
func addSeconds(instant, seconds int64) (int64, error) {
	if seconds < 0 || instant < 0 || instant > math.MaxInt64-seconds {
		return 0, fmt.Errorf("intake sla deadline overflows")
	}
	return instant + seconds, nil
}
