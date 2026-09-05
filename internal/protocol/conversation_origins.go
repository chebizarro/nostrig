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
	SchemaConversationOriginsV1 = "manifest.conversation-origins.v1"
	ConversationOriginsEntityID = "current"
	MaxConversationOrigins      = 64
)

// ConversationOriginsV1 is repository-wide signed policy for outbound
// conversation-reference origins. An empty list denies every new link.
type ConversationOriginsV1 struct {
	Schema        string   `json:"schema"`
	Repository    string   `json:"repository"`
	Policy        string   `json:"policy"`
	PolicyEventID string   `json:"policy_event_id"`
	Origins       []string `json:"origins,omitempty"`
}

func ConversationOriginsDValue(repository string) (string, error) {
	return EntityDValue(EntityConversationOrigins, repository, ConversationOriginsEntityID)
}

func ConversationOriginsCoordinate(repository string) (string, error) {
	owner, err := RepositoryCoordinateOwner(repository)
	if err != nil {
		return "", err
	}
	return EntityCoordinate(EntityConversationOrigins, owner, repository, ConversationOriginsEntityID)
}

func ParseConversationOriginsCoordinate(coordinate string) (owner, repository string, err error) {
	parts := strings.SplitN(coordinate, ":", 3)
	repository, id, err := parseEntityCoordinate(coordinate, EntityConversationOrigins)
	if err != nil {
		return "", "", err
	}
	if id != ConversationOriginsEntityID {
		return "", "", fmt.Errorf("conversation origins coordinate id must be current")
	}
	owner, err = RepositoryCoordinateOwner(repository)
	if err != nil {
		return "", "", err
	}
	if len(parts) < 2 || parts[1] != owner {
		return "", "", fmt.Errorf("conversation origins coordinate author is not repository owner")
	}
	return owner, repository, nil
}

func CanonicalConversationOriginsV1(input ConversationOriginsV1) (ConversationOriginsV1, error) {
	out := input
	if out.Schema != SchemaConversationOriginsV1 {
		return ConversationOriginsV1{}, fmt.Errorf("conversation origins schema must be %s", SchemaConversationOriginsV1)
	}
	if err := validateRepositoryCoordinate(out.Repository); err != nil {
		return ConversationOriginsV1{}, fmt.Errorf("repository: %w", err)
	}
	if err := validatePolicyCoordinate(out.Policy, out.Repository); err != nil {
		return ConversationOriginsV1{}, fmt.Errorf("policy: %w", err)
	}
	if !lowerHexID(out.PolicyEventID) {
		return ConversationOriginsV1{}, fmt.Errorf("policy_event_id must be a lowercase event ID")
	}
	if len(out.Origins) > MaxConversationOrigins {
		return ConversationOriginsV1{}, fmt.Errorf("conversation origins must contain at most %d entries", MaxConversationOrigins)
	}
	origins := make([]string, 0, len(out.Origins))
	for _, raw := range out.Origins {
		origin, err := ConversationURLOrigin(raw)
		if err != nil {
			return ConversationOriginsV1{}, fmt.Errorf("conversation origin is invalid")
		}
		if origin != raw {
			return ConversationOriginsV1{}, fmt.Errorf("conversation origin must contain only a canonical HTTPS origin")
		}
		origins = append(origins, origin)
	}
	sort.Strings(origins)
	for index := 1; index < len(origins); index++ {
		if origins[index] == origins[index-1] {
			return ConversationOriginsV1{}, fmt.Errorf("conversation origins contain a duplicate")
		}
	}
	if len(origins) == 0 {
		origins = nil
	}
	out.Origins = origins
	return out, nil
}

func ValidateConversationOrigins(payload ConversationOriginsV1) error {
	canonical, err := CanonicalConversationOriginsV1(payload)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(canonical, payload) {
		return fmt.Errorf("conversation origins are not canonically ordered")
	}
	return nil
}

func ValidateConversationOriginsSigner(payload ConversationOriginsV1, signer string) error {
	owner, err := RepositoryCoordinateOwner(payload.Repository)
	if err != nil {
		return err
	}
	if strings.ToLower(strings.TrimSpace(signer)) != owner {
		return fmt.Errorf("conversation origins signer is not repository owner")
	}
	return nil
}

func BuildConversationOriginsEntity(payload ConversationOriginsV1) (CollaborationEntity, error) {
	canonical, err := CanonicalConversationOriginsV1(payload)
	if err != nil {
		return CollaborationEntity{}, err
	}
	return buildTeamPolicyEntity(EntityConversationOrigins, canonical.Repository, ConversationOriginsEntityID, canonical)
}

func DecodeConversationOrigins(entity CollaborationEntity) (ConversationOriginsV1, error) {
	if entity.Schema != SchemaCollaborationEntityV1 || entity.Type != EntityConversationOrigins || entity.ID != ConversationOriginsEntityID {
		return ConversationOriginsV1{}, fmt.Errorf("entity is not conversation origins")
	}
	var payload ConversationOriginsV1
	if err := strictFormulaDecode(entity.Data, &payload); err != nil {
		return ConversationOriginsV1{}, fmt.Errorf("decode conversation origins: %w", err)
	}
	if err := ValidateConversationOrigins(payload); err != nil {
		return ConversationOriginsV1{}, err
	}
	if entity.Scope != payload.Repository {
		return ConversationOriginsV1{}, fmt.Errorf("conversation origins entity identity does not match data")
	}
	return payload, nil
}

func ConversationOriginsDigest(payload ConversationOriginsV1) (string, error) {
	canonical, err := CanonicalConversationOriginsV1(payload)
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

func ConversationOriginAllowed(payload ConversationOriginsV1, rawURL string) bool {
	origin, err := ConversationURLOrigin(rawURL)
	if err != nil {
		return false
	}
	index := sort.SearchStrings(payload.Origins, origin)
	return index < len(payload.Origins) && payload.Origins[index] == origin
}
