package protocol

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
)

const (
	// SchemaRoutingRuleV1 is the per-repository ordered routing table:
	// (customer, tier, intake source) → queue, with the queue's owning team or
	// triager principal bound as signed state.
	//
	// The applied wire operation is always the existing frozen triage/route
	// queue decision: this table never extends the certified intake decision
	// vocabulary, it decides WHICH queue and records WHO owns it.
	SchemaRoutingRuleV1  = "manifest.routing-rule.v1"
	RoutingRulesEntityID = "current"
	MaxRoutingRules      = 64
)

// RoutingOwnerTypeV1 is the closed vocabulary of what owns a routed queue.
type RoutingOwnerTypeV1 string

const (
	RoutingOwnerTeam      RoutingOwnerTypeV1 = "team"
	RoutingOwnerPrincipal RoutingOwnerTypeV1 = "principal"
)

func (t RoutingOwnerTypeV1) Valid() bool {
	return t == RoutingOwnerTeam || t == RoutingOwnerPrincipal
}

// RoutingMatchV1 is the deliberately small, closed match vocabulary. Every
// present field must match (AND); an empty match matches every customer-linked
// admitted request, which is how a catch-all default rule is written.
type RoutingMatchV1 struct {
	// Customer matches the linked customer's directory ID (for example "acme").
	Customer string `json:"customer,omitempty"`
	// Tier matches the linked customer's tier.
	Tier string `json:"tier,omitempty"`
	// Source matches the intake request's declared source.
	Source IntakeSourceV1 `json:"source,omitempty"`
}

// RoutingRouteV1 is where a matched request goes. Queue is the existing
// frozen triage/route target; the owner binding names the team or triager
// principal the queue belongs to, as signed state rather than convention.
type RoutingRouteV1 struct {
	Queue     string                 `json:"queue"`
	Reason    IntakeDecisionReasonV1 `json:"reason"`
	OwnerType RoutingOwnerTypeV1     `json:"owner_type"`
	Team      string                 `json:"team,omitempty"`
	Principal string                 `json:"principal,omitempty"`
}

// RoutingRuleV1 is one ordered rule. Rules are evaluated in authored order and
// the first enabled rule whose match holds wins; a disabled rule is skipped
// entirely and never consumes a match.
type RoutingRuleV1 struct {
	ID       string         `json:"id"`
	Disabled bool           `json:"disabled,omitempty"`
	Match    RoutingMatchV1 `json:"match"`
	Route    RoutingRouteV1 `json:"route"`
}

// RoutingRulesV1 is the repository-wide signed ordered routing table.
type RoutingRulesV1 struct {
	Schema        string          `json:"schema"`
	Repository    string          `json:"repository"`
	Policy        string          `json:"policy"`
	PolicyEventID string          `json:"policy_event_id"`
	Rules         []RoutingRuleV1 `json:"rules,omitempty"`
}

func RoutingRulesDValue(repository string) (string, error) {
	return EntityDValue(EntityRoutingRules, repository, RoutingRulesEntityID)
}

func RoutingRulesCoordinate(repository string) (string, error) {
	owner, err := RepositoryCoordinateOwner(repository)
	if err != nil {
		return "", err
	}
	return EntityCoordinate(EntityRoutingRules, owner, repository, RoutingRulesEntityID)
}

// routeReasons is the subset of the frozen decision vocabulary a route
// operation may carry; a routing rule must state one of exactly these.
func routingRouteReasonValid(reason IntakeDecisionReasonV1) bool {
	switch reason {
	case IntakeReasonOutOfScope, IntakeReasonCapacity, IntakeReasonOwnedElsewhere:
		return true
	default:
		return false
	}
}

// CanonicalRoutingRulesV1 validates the table. Rule ORDER IS MEANING and is
// preserved exactly as authored: first-match-wins would be a different
// statement under any canonical reordering.
func CanonicalRoutingRulesV1(input RoutingRulesV1) (RoutingRulesV1, error) {
	out := input
	if out.Schema != SchemaRoutingRuleV1 {
		return RoutingRulesV1{}, fmt.Errorf("routing rules schema must be %s", SchemaRoutingRuleV1)
	}
	if err := validateRepositoryCoordinate(out.Repository); err != nil {
		return RoutingRulesV1{}, fmt.Errorf("repository: %w", err)
	}
	if err := validatePolicyCoordinate(out.Policy, out.Repository); err != nil {
		return RoutingRulesV1{}, fmt.Errorf("policy: %w", err)
	}
	if !lowerHexID(out.PolicyEventID) {
		return RoutingRulesV1{}, fmt.Errorf("policy_event_id must be a lowercase event ID")
	}
	if len(out.Rules) > MaxRoutingRules {
		return RoutingRulesV1{}, fmt.Errorf("routing rules must contain at most %d rules", MaxRoutingRules)
	}
	rules := append([]RoutingRuleV1(nil), out.Rules...)
	seen := map[string]struct{}{}
	for index, rule := range rules {
		if !teamPolicyIdentifier(rule.ID) {
			return RoutingRulesV1{}, fmt.Errorf("routing rule %d id must be a canonical lowercase identifier", index)
		}
		if _, duplicate := seen[rule.ID]; duplicate {
			return RoutingRulesV1{}, fmt.Errorf("routing rules repeat id %s", rule.ID)
		}
		seen[rule.ID] = struct{}{}
		if rule.Match.Customer != "" && !teamPolicyIdentifier(rule.Match.Customer) {
			return RoutingRulesV1{}, fmt.Errorf("routing rule %s customer match must be a canonical customer id", rule.ID)
		}
		if rule.Match.Tier != "" && !teamPolicyIdentifier(rule.Match.Tier) {
			return RoutingRulesV1{}, fmt.Errorf("routing rule %s tier match must be a canonical lowercase identifier", rule.ID)
		}
		if rule.Match.Source != "" && !rule.Match.Source.Valid() {
			return RoutingRulesV1{}, fmt.Errorf("routing rule %s source match must be a known intake source", rule.ID)
		}
		if !teamPolicyIdentifier(rule.Route.Queue) {
			return RoutingRulesV1{}, fmt.Errorf("routing rule %s queue must be a canonical lowercase identifier", rule.ID)
		}
		if rule.Route.Reason == "" {
			rules[index].Route.Reason = IntakeReasonOwnedElsewhere
		} else if !routingRouteReasonValid(rule.Route.Reason) {
			return RoutingRulesV1{}, fmt.Errorf("routing rule %s reason must be a route-valid decision reason", rule.ID)
		}
		if !rule.Route.OwnerType.Valid() {
			return RoutingRulesV1{}, fmt.Errorf("routing rule %s owner_type must be team or principal", rule.ID)
		}
		switch rule.Route.OwnerType {
		case RoutingOwnerTeam:
			if rule.Route.Principal != "" {
				return RoutingRulesV1{}, fmt.Errorf("routing rule %s team route must not name a principal", rule.ID)
			}
			anchor, err := TeamAnchorRepository(rule.Route.Team)
			if err != nil {
				return RoutingRulesV1{}, fmt.Errorf("routing rule %s team: %v", rule.ID, err)
			}
			if anchor != out.Repository {
				return RoutingRulesV1{}, fmt.Errorf("routing rule %s team is not anchored in this repository", rule.ID)
			}
		case RoutingOwnerPrincipal:
			if rule.Route.Team != "" {
				return RoutingRulesV1{}, fmt.Errorf("routing rule %s principal route must not name a team", rule.ID)
			}
			if !lowerHexID(rule.Route.Principal) {
				return RoutingRulesV1{}, fmt.Errorf("routing rule %s principal must be a lowercase public key", rule.ID)
			}
		}
	}
	if len(rules) == 0 {
		rules = nil
	}
	out.Rules = rules
	return out, nil
}

func ValidateRoutingRules(payload RoutingRulesV1) error {
	canonical, err := CanonicalRoutingRulesV1(payload)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(canonical, payload) {
		return fmt.Errorf("routing rules are not canonical")
	}
	return nil
}

func BuildRoutingRulesEntity(payload RoutingRulesV1) (CollaborationEntity, error) {
	canonical, err := CanonicalRoutingRulesV1(payload)
	if err != nil {
		return CollaborationEntity{}, err
	}
	return buildTeamPolicyEntity(EntityRoutingRules, canonical.Repository, RoutingRulesEntityID, canonical)
}

func DecodeRoutingRules(entity CollaborationEntity) (RoutingRulesV1, error) {
	if entity.Schema != SchemaCollaborationEntityV1 || entity.Type != EntityRoutingRules || entity.ID != RoutingRulesEntityID {
		return RoutingRulesV1{}, fmt.Errorf("entity is not routing rules")
	}
	var payload RoutingRulesV1
	if err := strictFormulaDecode(entity.Data, &payload); err != nil {
		return RoutingRulesV1{}, fmt.Errorf("decode routing rules: %w", err)
	}
	if err := ValidateRoutingRules(payload); err != nil {
		return RoutingRulesV1{}, err
	}
	if entity.Scope != payload.Repository {
		return RoutingRulesV1{}, fmt.Errorf("routing rules entity identity does not match data")
	}
	return payload, nil
}

func RoutingRulesDigest(payload RoutingRulesV1) (string, error) {
	canonical, err := CanonicalRoutingRulesV1(payload)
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

// RoutingRequestFacts is what a routing decision may lawfully depend on: the
// linked customer's identity and tier plus the request's declared source.
type RoutingRequestFacts struct {
	Customer string
	Tier     string
	Source   IntakeSourceV1
}

// MatchRoutingRule returns the first enabled rule whose match holds. Disabled
// rules are skipped entirely; order is the authored order.
func MatchRoutingRule(payload RoutingRulesV1, facts RoutingRequestFacts) (RoutingRuleV1, bool) {
	for _, rule := range payload.Rules {
		if rule.Disabled {
			continue
		}
		if rule.Match.Customer != "" && rule.Match.Customer != facts.Customer {
			continue
		}
		if rule.Match.Tier != "" && rule.Match.Tier != facts.Tier {
			continue
		}
		if rule.Match.Source != "" && rule.Match.Source != facts.Source {
			continue
		}
		return rule, true
	}
	return RoutingRuleV1{}, false
}

// RoutingRuleForID returns one rule by its unique ID.
func RoutingRuleForID(payload RoutingRulesV1, id string) (RoutingRuleV1, bool) {
	for _, rule := range payload.Rules {
		if rule.ID == strings.TrimSpace(id) {
			return rule, true
		}
	}
	return RoutingRuleV1{}, false
}
