package protocol

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
)

const (
	// SchemaAbuseBudgetV1 is the per-repository ceiling table for high-cost
	// operations.
	//
	// V1 ceilings are a sustained hourly rate plus a burst, and nothing else.
	// Per-principal ceilings, time-of-day windows, and per-relay ceilings are
	// deliberately not expressible: each one would make two honest enforcers
	// disagree about whether one request was inside the budget unless the extra
	// dimension were itself signed, so any of them requires a NEW schema name
	// rather than new fields on this one.
	SchemaAbuseBudgetV1 = "manifest.abuse-budget.v1"
	// AbuseBudgetEntityID is the single replaceable lineage per repository.
	AbuseBudgetEntityID = "current"
	// MaxAbuseBudgetLimits bounds the table at the closed operation vocabulary.
	MaxAbuseBudgetLimits = 16
)

// AbuseBudgetOperation is the closed vocabulary of budgetable operations.
//
// It is closed because a budget names an operation an enforcer must recognise:
// a ceiling on an operation no build knows about would be a signed statement
// nobody can honour, which is worse than no ceiling because it reads as
// protection. An unknown member therefore fails validation rather than being
// ignored.
type AbuseBudgetOperation string

const (
	// AbuseOpIndexRebuild is an explicit, operator-invoked whole-corpus rebuild.
	//
	// It is NOT the incremental rebuild an ordinary refresh performs. Budgeting
	// that one would convert routine synchronisation into a refusal, which is
	// not abuse protection -- it is an outage with a policy document attached.
	AbuseOpIndexRebuild AbuseBudgetOperation = "index-rebuild"
	// AbuseOpBackupCreate is one canonical-history archive.
	AbuseOpBackupCreate AbuseBudgetOperation = "backup-create"
	// AbuseOpIndexVerifyDeep is the whole-corpus verification pass. Its ceiling
	// is expressible now so the operation does not require a schema change when
	// its enforcement point lands.
	AbuseOpIndexVerifyDeep AbuseBudgetOperation = "index-verify-deep"
	// AbuseOpEpochRotation is a team epoch key rotation.
	AbuseOpEpochRotation AbuseBudgetOperation = "epoch-rotation"
)

// AbuseBudgetOperations returns the closed vocabulary in canonical order.
func AbuseBudgetOperations() []AbuseBudgetOperation {
	return []AbuseBudgetOperation{
		AbuseOpBackupCreate, AbuseOpEpochRotation, AbuseOpIndexRebuild, AbuseOpIndexVerifyDeep,
	}
}

// AbuseBudgetOperationNames is the same vocabulary as strings, for callers that
// need label sets without importing the type.
func AbuseBudgetOperationNames() []string {
	operations := AbuseBudgetOperations()
	names := make([]string, 0, len(operations))
	for _, operation := range operations {
		names = append(names, string(operation))
	}
	return names
}

// ValidAbuseBudgetOperation reports whether an operation is in the vocabulary.
func ValidAbuseBudgetOperation(operation AbuseBudgetOperation) bool {
	for _, candidate := range AbuseBudgetOperations() {
		if candidate == operation {
			return true
		}
	}
	return false
}

// Frozen bounds. A signed budget may narrow them; nothing may widen them.
//
// The maxima exist because a ceiling is only protection if it cannot be removed
// by the same signature that sets it. An owner key that leaks must not be able
// to publish an unbounded budget and turn the enforcement path off; the worst a
// leaked key can do here is raise a ceiling to a number this build still refuses
// to exceed.
const (
	// MaxAbuseBudgetPerHour is the highest sustained hourly rate any signed
	// budget may declare.
	MaxAbuseBudgetPerHour = int64(10_000)
	// MaxAbuseBudgetBurst is the highest burst any signed budget may declare.
	MaxAbuseBudgetBurst = int64(1_000)
)

// AbuseBudgetLimitV1 is one operation's ceiling.
type AbuseBudgetLimitV1 struct {
	Operation AbuseBudgetOperation `json:"operation"`
	// PerHour is the sustained refill rate in operations per hour.
	PerHour int64 `json:"per_hour"`
	// Burst is how many operations an idle repository may spend at once. A burst
	// below one would refuse the first request against an untouched budget,
	// which is a ceiling of zero wearing a different name.
	Burst int64 `json:"burst"`
}

// AbuseBudgetV1 is the repository-wide signed ceiling table.
//
// An operation absent from the table has NO budget and is not enforced.
// Nothing inherits a default, and that is deliberate: inventing a ceiling for a
// repository that never asked for one would start refusing work operators are
// doing today, on the authority of nobody's signature. A budget is opt-in
// protection, and its absence is a statement that the owner has not asked for
// any.
type AbuseBudgetV1 struct {
	Schema        string               `json:"schema"`
	Repository    string               `json:"repository"`
	Policy        string               `json:"policy"`
	PolicyEventID string               `json:"policy_event_id"`
	Limits        []AbuseBudgetLimitV1 `json:"limits,omitempty"`
}

func AbuseBudgetDValue(repository string) (string, error) {
	return EntityDValue(EntityAbuseBudget, repository, AbuseBudgetEntityID)
}

func AbuseBudgetCoordinate(repository string) (string, error) {
	owner, err := RepositoryCoordinateOwner(repository)
	if err != nil {
		return "", err
	}
	return EntityCoordinate(EntityAbuseBudget, owner, repository, AbuseBudgetEntityID)
}

func ParseAbuseBudgetCoordinate(coordinate string) (owner, repository string, err error) {
	parts := strings.SplitN(coordinate, ":", 3)
	repository, id, err := parseEntityCoordinate(coordinate, EntityAbuseBudget)
	if err != nil {
		return "", "", err
	}
	if id != AbuseBudgetEntityID {
		return "", "", fmt.Errorf("abuse budget coordinate id must be current")
	}
	owner, err = RepositoryCoordinateOwner(repository)
	if err != nil {
		return "", "", err
	}
	if len(parts) < 2 || parts[1] != owner {
		return "", "", fmt.Errorf("abuse budget coordinate author is not repository owner")
	}
	return owner, repository, nil
}

func CanonicalAbuseBudgetV1(input AbuseBudgetV1) (AbuseBudgetV1, error) {
	out := input
	if out.Schema != SchemaAbuseBudgetV1 {
		return AbuseBudgetV1{}, fmt.Errorf("abuse budget schema must be %s", SchemaAbuseBudgetV1)
	}
	if err := validateRepositoryCoordinate(out.Repository); err != nil {
		return AbuseBudgetV1{}, fmt.Errorf("repository: %w", err)
	}
	if err := validatePolicyCoordinate(out.Policy, out.Repository); err != nil {
		return AbuseBudgetV1{}, fmt.Errorf("policy: %w", err)
	}
	if !lowerHexID(out.PolicyEventID) {
		return AbuseBudgetV1{}, fmt.Errorf("policy_event_id must be a lowercase event ID")
	}
	if len(out.Limits) > MaxAbuseBudgetLimits {
		return AbuseBudgetV1{}, fmt.Errorf("abuse budget must contain at most %d limits", MaxAbuseBudgetLimits)
	}
	limits := append([]AbuseBudgetLimitV1(nil), out.Limits...)
	for _, limit := range limits {
		if !ValidAbuseBudgetOperation(limit.Operation) {
			return AbuseBudgetV1{}, fmt.Errorf("abuse budget names unknown operation %q", limit.Operation)
		}
		if limit.PerHour < 1 || limit.PerHour > MaxAbuseBudgetPerHour {
			return AbuseBudgetV1{}, fmt.Errorf("abuse budget %s per_hour must be between 1 and %d",
				limit.Operation, MaxAbuseBudgetPerHour)
		}
		if limit.Burst < 1 || limit.Burst > MaxAbuseBudgetBurst {
			return AbuseBudgetV1{}, fmt.Errorf("abuse budget %s burst must be between 1 and %d",
				limit.Operation, MaxAbuseBudgetBurst)
		}
	}
	sort.Slice(limits, func(i, j int) bool { return limits[i].Operation < limits[j].Operation })
	for index := 1; index < len(limits); index++ {
		if limits[index].Operation == limits[index-1].Operation {
			return AbuseBudgetV1{}, fmt.Errorf("abuse budget repeats operation %s", limits[index].Operation)
		}
	}
	if len(limits) == 0 {
		limits = nil
	}
	out.Limits = limits
	return out, nil
}

func ValidateAbuseBudget(payload AbuseBudgetV1) error {
	canonical, err := CanonicalAbuseBudgetV1(payload)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(canonical, payload) {
		return fmt.Errorf("abuse budget limits are not canonically ordered")
	}
	return nil
}

func BuildAbuseBudgetEntity(payload AbuseBudgetV1) (CollaborationEntity, error) {
	canonical, err := CanonicalAbuseBudgetV1(payload)
	if err != nil {
		return CollaborationEntity{}, err
	}
	return buildTeamPolicyEntity(EntityAbuseBudget, canonical.Repository, AbuseBudgetEntityID, canonical)
}

func DecodeAbuseBudget(entity CollaborationEntity) (AbuseBudgetV1, error) {
	if entity.Schema != SchemaCollaborationEntityV1 || entity.Type != EntityAbuseBudget || entity.ID != AbuseBudgetEntityID {
		return AbuseBudgetV1{}, fmt.Errorf("entity is not an abuse budget")
	}
	var payload AbuseBudgetV1
	if err := strictFormulaDecode(entity.Data, &payload); err != nil {
		return AbuseBudgetV1{}, fmt.Errorf("decode abuse budget: %w", err)
	}
	if err := ValidateAbuseBudget(payload); err != nil {
		return AbuseBudgetV1{}, err
	}
	if entity.Scope != payload.Repository {
		return AbuseBudgetV1{}, fmt.Errorf("abuse budget entity identity does not match data")
	}
	return payload, nil
}

func AbuseBudgetDigest(payload AbuseBudgetV1) (string, error) {
	canonical, err := CanonicalAbuseBudgetV1(payload)
	if err != nil {
		return "", err
	}
	body, err := json.Marshal(canonical)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(body)
	return hex.EncodeToString(digest[:]), nil
}

// AbuseBudgetLimit returns one operation's ceiling. A missing operation means
// no budget applies, never a default.
func AbuseBudgetLimit(payload AbuseBudgetV1, operation AbuseBudgetOperation) (AbuseBudgetLimitV1, bool) {
	for _, limit := range payload.Limits {
		if limit.Operation == operation {
			return limit, true
		}
	}
	return AbuseBudgetLimitV1{}, false
}
