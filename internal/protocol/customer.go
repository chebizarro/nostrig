package protocol

import (
	"fmt"
	"net/url"
	"reflect"
	"sort"
	"strings"
	"unicode/utf8"
)

// SchemaCustomerV1 is the typed customer-directory payload carried by the
// existing kind-30910 collaboration entity.
const SchemaCustomerV1 = "manifest.customer.v1"

const (
	MaxCustomerIdentifierBytes       = MaxTeamPolicyIdentifierBytes
	MaxCustomerNameBytes             = MaxTeamPolicyDisplayNameBytes
	MaxCustomerTierBytes             = MaxWorkflowIdentifierBytes
	MaxCustomerExternalReferences    = 64
	MaxCustomerExternalRefLabelBytes = 64
	MaxCustomerExternalRefValueBytes = 512
	MaxCustomerContacts              = 64
	MaxCustomerContactLabelBytes     = 128
	MaxCustomerRequestLinks          = 4096
)

// CustomerExternalReferenceV1 is a bounded public reference. Values may be
// URLs or opaque identifiers, but URLs containing credentials are refused so a
// redacted directory cannot accidentally publish a secret in userinfo.
type CustomerExternalReferenceV1 struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

// CustomerContactV1 names a contact by public key, public label, or both.
type CustomerContactV1 struct {
	PubKey string `json:"pubkey,omitempty"`
	Label  string `json:"label,omitempty"`
}

// CustomerRequestKind is the closed link-target vocabulary.
type CustomerRequestKind string

const (
	CustomerRequestTask   CustomerRequestKind = "task"
	CustomerRequestIntake CustomerRequestKind = "intake"
)

func (k CustomerRequestKind) Valid() bool {
	return k == CustomerRequestTask || k == CustomerRequestIntake
}

// CustomerRequestLinkV1 is one relationship owned by the customer revision.
// Ref is a task id for task links and a full intake coordinate for intake links.
type CustomerRequestLinkV1 struct {
	Kind CustomerRequestKind `json:"kind"`
	Ref  string              `json:"ref"`
}

type CustomerAction string

const (
	CustomerActionCreate        CustomerAction = "create"
	CustomerActionUpdate        CustomerAction = "update"
	CustomerActionArchive       CustomerAction = "archive"
	CustomerActionLinkRequest   CustomerAction = "link-request"
	CustomerActionUnlinkRequest CustomerAction = "unlink-request"
)

func (a CustomerAction) Valid() bool {
	switch a {
	case CustomerActionCreate, CustomerActionUpdate, CustomerActionArchive, CustomerActionLinkRequest, CustomerActionUnlinkRequest:
		return true
	default:
		return false
	}
}

// CustomerV1 is one repository-scoped customer directory revision. Request
// links deliberately live here, rather than in task or intake metadata: intake
// entities are requester-authored and cannot be rewritten by a granted
// directory principal, while a customer-owned full-set revision supports both
// forward and reverse indexes from one canonical signed source.
type CustomerV1 struct {
	Schema             string         `json:"schema"`
	ID                 string         `json:"id"`
	CustomerCoordinate string         `json:"customer_coordinate"`
	Repository         string         `json:"repository"`
	Policy             string         `json:"policy"`
	PolicyEventID      string         `json:"policy_event_id"`
	PreviousEventID    string         `json:"previous_event_id,omitempty"`
	Action             CustomerAction `json:"action"`

	Name         string                        `json:"name"`
	Tier         string                        `json:"tier"`
	ExternalRefs []CustomerExternalReferenceV1 `json:"external_refs,omitempty"`
	Contacts     []CustomerContactV1           `json:"contacts,omitempty"`
	RequestLinks []CustomerRequestLinkV1       `json:"request_links,omitempty"`
	ArchivedAt   *int64                        `json:"archived_at,omitempty"`
}

func (c CustomerV1) Archived() bool { return c.ArchivedAt != nil }

func CustomerCoordinate(author, repository, id string) (string, error) {
	if err := validateRepositoryCoordinate(repository); err != nil {
		return "", fmt.Errorf("customer repository: %w", err)
	}
	if !teamPolicyIdentifier(id) {
		return "", fmt.Errorf("customer id must be a canonical lowercase identifier no longer than %d bytes", MaxCustomerIdentifierBytes)
	}
	return EntityCoordinate(EntityCustomer, author, repository, id)
}

func ParseCustomerCoordinate(coordinate string) (author, repository, id string, err error) {
	parts := strings.SplitN(coordinate, ":", 3)
	_, repository, id, err = parseEntityCoordinate(coordinate, EntityCustomer)
	if err != nil {
		return "", "", "", fmt.Errorf("invalid customer coordinate: %w", err)
	}
	if len(parts) != 3 || !lowerHexID(parts[1]) || !teamPolicyIdentifier(id) {
		return "", "", "", fmt.Errorf("invalid customer coordinate")
	}
	return parts[1], repository, id, nil
}

func CustomerCoordinateRepository(coordinate string) (string, error) {
	_, repository, _, err := ParseCustomerCoordinate(coordinate)
	return repository, err
}

func CanonicalCustomerV1(input CustomerV1) (CustomerV1, error) {
	out := input
	if out.Schema != SchemaCustomerV1 {
		return CustomerV1{}, fmt.Errorf("customer schema must be %s", SchemaCustomerV1)
	}
	if !teamPolicyIdentifier(out.ID) {
		return CustomerV1{}, fmt.Errorf("id must be a canonical lowercase identifier no longer than %d bytes", MaxCustomerIdentifierBytes)
	}
	if err := validateRepositoryCoordinate(out.Repository); err != nil {
		return CustomerV1{}, fmt.Errorf("repository: %w", err)
	}
	if err := validatePolicyCoordinate(out.Policy, out.Repository); err != nil {
		return CustomerV1{}, fmt.Errorf("policy: %w", err)
	}
	if !lowerHexID(out.PolicyEventID) {
		return CustomerV1{}, fmt.Errorf("policy_event_id must be a lowercase event ID")
	}
	if out.PreviousEventID != "" && !lowerHexID(out.PreviousEventID) {
		return CustomerV1{}, fmt.Errorf("previous_event_id must be a lowercase event ID")
	}
	if !out.Action.Valid() {
		return CustomerV1{}, fmt.Errorf("action must be create, update, archive, link-request, or unlink-request")
	}
	if (out.PreviousEventID == "") != (out.Action == CustomerActionCreate) {
		return CustomerV1{}, fmt.Errorf("only a root revision may use action create")
	}
	_, repository, id, err := ParseCustomerCoordinate(out.CustomerCoordinate)
	if err != nil {
		return CustomerV1{}, fmt.Errorf("customer_coordinate: %w", err)
	}
	if repository != out.Repository || id != out.ID {
		return CustomerV1{}, fmt.Errorf("customer_coordinate does not match the customer repository and id")
	}
	if !teamPolicyDisplayName(out.Name) {
		return CustomerV1{}, fmt.Errorf("name must be canonical non-empty UTF-8 no longer than %d bytes", MaxCustomerNameBytes)
	}
	// Tier follows configured workflow state IDs: it is a bounded canonical
	// lowercase identifier, not a globally frozen business vocabulary.
	if !teamPolicyIdentifier(out.Tier) || len(out.Tier) > MaxCustomerTierBytes {
		return CustomerV1{}, fmt.Errorf("tier must be a canonical lowercase identifier no longer than %d bytes", MaxCustomerTierBytes)
	}
	if out.ArchivedAt != nil && *out.ArchivedAt <= 0 {
		return CustomerV1{}, fmt.Errorf("archived_at must be a positive Unix timestamp")
	}
	if out.ExternalRefs, err = canonicalCustomerExternalRefs(out.ExternalRefs); err != nil {
		return CustomerV1{}, err
	}
	if out.Contacts, err = canonicalCustomerContacts(out.Contacts); err != nil {
		return CustomerV1{}, err
	}
	if out.RequestLinks, err = canonicalCustomerRequestLinks(out.Repository, out.RequestLinks); err != nil {
		return CustomerV1{}, err
	}
	return out, nil
}

func ValidateCustomer(payload CustomerV1) error {
	canonical, err := CanonicalCustomerV1(payload)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(canonical, payload) {
		return fmt.Errorf("customer is not canonically ordered")
	}
	return nil
}

func ValidateCustomerRevisionSuccession(previous, next CustomerV1) error {
	if previous.CustomerCoordinate != next.CustomerCoordinate || previous.ID != next.ID || previous.Repository != next.Repository {
		return fmt.Errorf("customer revision changes its identity")
	}
	if previous.Archived() {
		return fmt.Errorf("customer is archived and accepts no further revisions")
	}
	if next.Action == CustomerActionCreate {
		return fmt.Errorf("a successor may not use action create")
	}
	before, after := previous, next
	before.PreviousEventID, after.PreviousEventID = "", ""
	before.Action, after.Action = "", ""
	switch next.Action {
	case CustomerActionUpdate:
		if !reflect.DeepEqual(previous.RequestLinks, next.RequestLinks) || next.Archived() {
			return fmt.Errorf("customer update may not change request links or archive state")
		}
	case CustomerActionArchive:
		if !next.Archived() {
			return fmt.Errorf("customer archive requires archived_at")
		}
		before.ArchivedAt, after.ArchivedAt = nil, nil
		if !reflect.DeepEqual(before, after) {
			return fmt.Errorf("customer archive may change only archived_at")
		}
	case CustomerActionLinkRequest, CustomerActionUnlinkRequest:
		before.RequestLinks, after.RequestLinks = nil, nil
		if !reflect.DeepEqual(before, after) {
			return fmt.Errorf("customer link revision may change only request_links")
		}
		added, removed := customerLinkDelta(previous.RequestLinks, next.RequestLinks)
		if next.Action == CustomerActionLinkRequest && (added != 1 || removed != 0) {
			return fmt.Errorf("customer link-request must add exactly one request link")
		}
		if next.Action == CustomerActionUnlinkRequest && (added != 0 || removed != 1) {
			return fmt.Errorf("customer unlink-request must remove exactly one request link")
		}
	}
	return nil
}

func customerLinkDelta(previous, next []CustomerRequestLinkV1) (added, removed int) {
	old := make(map[CustomerRequestLinkV1]struct{}, len(previous))
	current := make(map[CustomerRequestLinkV1]struct{}, len(next))
	for _, link := range previous {
		old[link] = struct{}{}
	}
	for _, link := range next {
		current[link] = struct{}{}
		if _, ok := old[link]; !ok {
			added++
		}
	}
	for link := range old {
		if _, ok := current[link]; !ok {
			removed++
		}
	}
	return added, removed
}

func BuildCustomerEntity(payload CustomerV1) (CollaborationEntity, error) {
	canonical, err := CanonicalCustomerV1(payload)
	if err != nil {
		return CollaborationEntity{}, err
	}
	return buildTeamPolicyEntity(EntityCustomer, canonical.Repository, canonical.ID, canonical)
}

func DecodeCustomer(entity CollaborationEntity) (CustomerV1, error) {
	if entity.Schema != SchemaCollaborationEntityV1 || entity.Type != EntityCustomer {
		return CustomerV1{}, fmt.Errorf("entity is not a customer entity")
	}
	var payload CustomerV1
	if err := strictFormulaDecode(entity.Data, &payload); err != nil {
		return CustomerV1{}, fmt.Errorf("decode customer: %w", err)
	}
	if err := ValidateCustomer(payload); err != nil {
		return CustomerV1{}, err
	}
	if entity.Scope != payload.Repository || entity.ID != payload.ID {
		return CustomerV1{}, fmt.Errorf("customer entity identity does not match data")
	}
	return payload, nil
}

func canonicalCustomerExternalRefs(input []CustomerExternalReferenceV1) ([]CustomerExternalReferenceV1, error) {
	if len(input) == 0 {
		return nil, nil
	}
	if len(input) > MaxCustomerExternalReferences {
		return nil, fmt.Errorf("external_refs must contain at most %d entries", MaxCustomerExternalReferences)
	}
	out := append([]CustomerExternalReferenceV1(nil), input...)
	for _, ref := range out {
		if !boundedCustomerText(ref.Label, MaxCustomerExternalRefLabelBytes) || !boundedCustomerText(ref.Value, MaxCustomerExternalRefValueBytes) {
			return nil, fmt.Errorf("external_refs require bounded canonical label and value strings")
		}
		if parsed, err := url.Parse(ref.Value); err == nil && parsed.User != nil {
			return nil, fmt.Errorf("external_refs must not contain URL credentials")
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Label != out[j].Label {
			return out[i].Label < out[j].Label
		}
		return out[i].Value < out[j].Value
	})
	for i := 1; i < len(out); i++ {
		if out[i] == out[i-1] {
			return nil, fmt.Errorf("external_refs contains a duplicate")
		}
	}
	return out, nil
}

func canonicalCustomerContacts(input []CustomerContactV1) ([]CustomerContactV1, error) {
	if len(input) == 0 {
		return nil, nil
	}
	if len(input) > MaxCustomerContacts {
		return nil, fmt.Errorf("contacts must contain at most %d entries", MaxCustomerContacts)
	}
	out := append([]CustomerContactV1(nil), input...)
	for _, contact := range out {
		if contact.PubKey == "" && contact.Label == "" {
			return nil, fmt.Errorf("contacts require a pubkey, label, or both")
		}
		if contact.PubKey != "" && !lowerHexID(contact.PubKey) {
			return nil, fmt.Errorf("contact pubkey must be a lowercase public key")
		}
		if contact.Label != "" && !boundedCustomerText(contact.Label, MaxCustomerContactLabelBytes) {
			return nil, fmt.Errorf("contact label is not canonical or exceeds %d bytes", MaxCustomerContactLabelBytes)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].PubKey != out[j].PubKey {
			return out[i].PubKey < out[j].PubKey
		}
		return out[i].Label < out[j].Label
	})
	for i := 1; i < len(out); i++ {
		if out[i] == out[i-1] {
			return nil, fmt.Errorf("contacts contains a duplicate")
		}
	}
	return out, nil
}

func canonicalCustomerRequestLinks(repository string, input []CustomerRequestLinkV1) ([]CustomerRequestLinkV1, error) {
	if len(input) == 0 {
		return nil, nil
	}
	if len(input) > MaxCustomerRequestLinks {
		return nil, fmt.Errorf("request_links must contain at most %d entries", MaxCustomerRequestLinks)
	}
	out := append([]CustomerRequestLinkV1(nil), input...)
	for _, link := range out {
		if !link.Kind.Valid() {
			return nil, fmt.Errorf("request link kind must be task or intake")
		}
		if link.Ref == "" || link.Ref != strings.TrimSpace(link.Ref) || !utf8.ValidString(link.Ref) || strings.ContainsRune(link.Ref, '\x00') || strings.ContainsAny(link.Ref, "\r\n") {
			return nil, fmt.Errorf("request link ref must be canonical non-empty UTF-8")
		}
		switch link.Kind {
		case CustomerRequestTask:
			if len(link.Ref) > 256 {
				return nil, fmt.Errorf("task request link exceeds 256 bytes")
			}
		case CustomerRequestIntake:
			_, anchor, _, err := ParseIntakeRequestCoordinate(link.Ref)
			if err != nil {
				return nil, fmt.Errorf("intake request link: %w", err)
			}
			if anchor != repository {
				return nil, fmt.Errorf("intake request link is not anchored in repository %s", repository)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].Ref < out[j].Ref
	})
	for i := 1; i < len(out); i++ {
		if out[i] == out[i-1] {
			return nil, fmt.Errorf("request_links contains a duplicate")
		}
	}
	return out, nil
}

func boundedCustomerText(value string, max int) bool {
	return value != "" && len(value) <= max && value == strings.TrimSpace(value) && utf8.ValidString(value) && !strings.ContainsRune(value, '\x00')
}
