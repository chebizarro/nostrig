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

// A view user intent is one principal's own state about one saved view: whether
// they favorited it, and whether they subscribed to it. It is authored by that
// principal, keyed by that principal, and readable by anyone who can read the
// view -- so a favorite is never a rewrite of somebody else's view, and a
// subscription is a signed statement rather than a row in a service database.
//
// This entity carries intent only. It never records deliveries, inbox state,
// read marks, or cursors: those belong to the notification workstream, which
// consumes this intent and the deterministic membership evidence beside it.
const SchemaViewUserIntentV1 = "manifest.view-user-intent.v1"

// Frozen intent bounds.
const (
	// MaxViewChannelRefBytes bounds an opaque delivery-channel reference. The
	// field is a reference and nothing else: the schema is closed, so there is
	// no place in it for a URL, a webhook, or a token.
	MaxViewChannelRefBytes = 128
)

// ViewIntentAction is the closed vocabulary of what an intent revision does. It
// is signed rather than inferred because it selects the registry method a grant
// must scope to, and because "I subscribed" and "I unsubscribed" are different
// statements that leave the same fields behind.
type ViewIntentAction string

const (
	ViewIntentFavorite    ViewIntentAction = "favorite"
	ViewIntentUnfavorite  ViewIntentAction = "unfavorite"
	ViewIntentSubscribe   ViewIntentAction = "subscribe"
	ViewIntentUnsubscribe ViewIntentAction = "unsubscribe"
)

var viewIntentActions = map[ViewIntentAction]struct{}{
	ViewIntentFavorite: {}, ViewIntentUnfavorite: {},
	ViewIntentSubscribe: {}, ViewIntentUnsubscribe: {},
}

func (a ViewIntentAction) Valid() bool {
	_, ok := viewIntentActions[a]
	return ok
}

// Root reports whether an action may open an intent lineage. Turning something
// off that was never on is not a statement anybody made, so an unfavorite or an
// unsubscribe always succeeds a revision.
func (a ViewIntentAction) Root() bool {
	return a == ViewIntentFavorite || a == ViewIntentSubscribe
}

// ViewIntentActions returns the complete sorted vocabulary.
func ViewIntentActions() []ViewIntentAction {
	out := make([]ViewIntentAction, 0, len(viewIntentActions))
	for action := range viewIntentActions {
		out = append(out, action)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// ViewSubscriptionTargetType is the closed vocabulary of who a subscription is
// for.
type ViewSubscriptionTargetType string

const (
	// ViewTargetPrincipal delivers to the intent's own owner. It needs nothing
	// beyond the right to read the view.
	ViewTargetPrincipal ViewSubscriptionTargetType = "principal"
	// ViewTargetSlackChannel names an opaque channel reference some external
	// adapter resolves. Nothing about that adapter is in this payload.
	ViewTargetSlackChannel ViewSubscriptionTargetType = "slack-channel"
)

func (t ViewSubscriptionTargetType) Valid() bool {
	return t == ViewTargetPrincipal || t == ViewTargetSlackChannel
}

// ViewSubscriptionTargetTypes returns the complete sorted vocabulary.
func ViewSubscriptionTargetTypes() []ViewSubscriptionTargetType {
	return []ViewSubscriptionTargetType{ViewTargetPrincipal, ViewTargetSlackChannel}
}

// ViewSubscriptionTargetV1 is where a subscription's notifications would go.
type ViewSubscriptionTargetV1 struct {
	Type ViewSubscriptionTargetType `json:"type"`
	// Principal is the recipient public key of a principal target. It equals
	// the intent owner: one principal cannot subscribe another.
	Principal string `json:"principal,omitempty"`
	// ChannelRef is an opaque lowercase channel reference. It is not a URL and
	// carries no secret.
	ChannelRef string `json:"channel_ref,omitempty"`
}

// ViewSubscriptionV1 is the subscription half of an intent.
type ViewSubscriptionV1 struct {
	Enabled bool                     `json:"enabled"`
	Target  ViewSubscriptionTargetV1 `json:"target"`
	// ViewEventID pins the exact view revision that was subscribed to. A
	// membership delta is only meaningful against one question, so a consumer
	// that finds the view has moved on must re-derive rather than assume.
	ViewEventID string `json:"view_event_id"`
}

// ViewUserIntentV1 is the closed typed payload of a kind-30910 view-user-intent
// entity. Every revision carries the complete intent state: a favorite action
// that dropped the subscription half would silently unsubscribe.
type ViewUserIntentV1 struct {
	Schema     string `json:"schema"`
	Repository string `json:"repository"`
	// Owner is the root principal. It equals the intent coordinate's author.
	Owner string `json:"owner"`
	// ViewCoordinate names the saved view this intent is about. It is not a
	// dependency: a deleted or unreadable view makes the intent inert, not
	// invalid.
	ViewCoordinate string `json:"view_coordinate"`
	// IntentID is the deterministic identity: the lowercase SHA-256 of
	// ViewCoordinate, so one principal has exactly one intent per view and two
	// clients never invent two.
	IntentID string           `json:"intent_id"`
	Action   ViewIntentAction `json:"action"`

	Policy          string `json:"policy"`
	PolicyEventID   string `json:"policy_event_id"`
	PreviousEventID string `json:"previous_event_id,omitempty"`

	Favorite     bool                `json:"favorite,omitempty"`
	Subscription *ViewSubscriptionV1 `json:"subscription,omitempty"`
}

// ViewUserIntentID returns the deterministic intent identity for a view
// coordinate.
func ViewUserIntentID(viewCoordinate string) (string, error) {
	if _, _, _, _, _, _, err := ParseSavedViewCoordinate(viewCoordinate); err != nil {
		return "", fmt.Errorf("view_coordinate: %w", err)
	}
	digest := sha256.Sum256([]byte(viewCoordinate))
	return hex.EncodeToString(digest[:]), nil
}

// ViewUserIntentDValue builds view-intent:<encoded-repository>:<intent-id>.
//
// The intent is anchored at the repository rather than at the view it names, so
// a relay-direct client discovers every one of its own intents in the repository
// round it already runs, including intents about team views it has not
// discovered yet.
func ViewUserIntentDValue(repository, intentID string) (string, error) {
	if err := validateRepositoryCoordinate(repository); err != nil {
		return "", fmt.Errorf("view intent repository: %w", err)
	}
	if !lowerHexID(intentID) {
		return "", fmt.Errorf("view intent id must be a lowercase SHA-256 digest")
	}
	return EntityDValue(EntityViewUserIntent, repository, intentID)
}

// ViewUserIntentCoordinate builds the addressable kind-30910 coordinate of one
// owner's intent about one view.
func ViewUserIntentCoordinate(owner, repository, intentID string) (string, error) {
	if _, err := ViewUserIntentDValue(repository, intentID); err != nil {
		return "", err
	}
	return EntityCoordinate(EntityViewUserIntent, owner, repository, intentID)
}

// ParseViewUserIntentCoordinate decomposes an intent coordinate into its owner,
// anchor repository, and intent id.
func ParseViewUserIntentCoordinate(coordinate string) (owner, repository, intentID string, err error) {
	parts := strings.SplitN(coordinate, ":", 3)
	repository, intentID, err = parseEntityCoordinate(coordinate, EntityViewUserIntent)
	if err != nil {
		return "", "", "", err
	}
	if err := validateRepositoryCoordinate(repository); err != nil {
		return "", "", "", fmt.Errorf("view intent coordinate scope: %w", err)
	}
	if !lowerHexID(intentID) {
		return "", "", "", fmt.Errorf("view intent coordinate id is not a SHA-256 digest")
	}
	owner = parts[1]
	if !lowerHexID(owner) {
		return "", "", "", fmt.Errorf("view intent coordinate owner must be a lowercase public key")
	}
	return owner, repository, intentID, nil
}

// CanonicalViewUserIntentV1 validates an intent payload and returns its
// canonical form.
func CanonicalViewUserIntentV1(input ViewUserIntentV1) (ViewUserIntentV1, error) {
	payload := input
	if payload.Schema != SchemaViewUserIntentV1 {
		return ViewUserIntentV1{}, fmt.Errorf("view user intent schema must be %s", SchemaViewUserIntentV1)
	}
	if !payload.Action.Valid() {
		return ViewUserIntentV1{}, fmt.Errorf("action must be one of favorite, unfavorite, subscribe, or unsubscribe")
	}
	if err := validateRepositoryCoordinate(payload.Repository); err != nil {
		return ViewUserIntentV1{}, fmt.Errorf("repository: %w", err)
	}
	if err := validatePolicyCoordinate(payload.Policy, payload.Repository); err != nil {
		return ViewUserIntentV1{}, fmt.Errorf("policy: %w", err)
	}
	if !lowerHexID(payload.PolicyEventID) {
		return ViewUserIntentV1{}, fmt.Errorf("policy_event_id must be a lowercase event ID")
	}
	if !lowerHexID(payload.Owner) {
		return ViewUserIntentV1{}, fmt.Errorf("owner must be a lowercase public key")
	}
	viewRepository, err := SavedViewCoordinateRepository(payload.ViewCoordinate)
	if err != nil {
		return ViewUserIntentV1{}, fmt.Errorf("view_coordinate: %w", err)
	}
	if viewRepository != payload.Repository {
		return ViewUserIntentV1{}, fmt.Errorf("view_coordinate is not anchored in repository %s", payload.Repository)
	}
	intentID, err := ViewUserIntentID(payload.ViewCoordinate)
	if err != nil {
		return ViewUserIntentV1{}, err
	}
	if payload.IntentID != intentID {
		return ViewUserIntentV1{}, fmt.Errorf("intent_id is not the digest of view_coordinate")
	}
	if payload.PreviousEventID != "" && !lowerHexID(payload.PreviousEventID) {
		return ViewUserIntentV1{}, fmt.Errorf("previous_event_id must be a lowercase event ID")
	}
	if payload.PreviousEventID == "" && !payload.Action.Root() {
		return ViewUserIntentV1{}, fmt.Errorf("a %s revision must name the previous_event_id it replaces", payload.Action)
	}

	switch payload.Action {
	case ViewIntentFavorite:
		if !payload.Favorite {
			return ViewUserIntentV1{}, fmt.Errorf("a favorite revision must set favorite")
		}
	case ViewIntentUnfavorite:
		if payload.Favorite {
			return ViewUserIntentV1{}, fmt.Errorf("an unfavorite revision must clear favorite")
		}
	case ViewIntentSubscribe:
		if payload.Subscription == nil || !payload.Subscription.Enabled {
			return ViewUserIntentV1{}, fmt.Errorf("a subscribe revision must carry an enabled subscription")
		}
	case ViewIntentUnsubscribe:
		if payload.Subscription == nil || payload.Subscription.Enabled {
			// The target is retained so a reader can see what was turned off;
			// dropping it would make "never subscribed" and "unsubscribed"
			// indistinguishable.
			return ViewUserIntentV1{}, fmt.Errorf("an unsubscribe revision must carry a disabled subscription")
		}
	}

	if payload.Subscription != nil {
		subscription := *payload.Subscription
		if !lowerHexID(subscription.ViewEventID) {
			return ViewUserIntentV1{}, fmt.Errorf("subscription.view_event_id must be a lowercase event ID")
		}
		target := subscription.Target
		if !target.Type.Valid() {
			return ViewUserIntentV1{}, fmt.Errorf("subscription.target.type must be principal or slack-channel")
		}
		switch target.Type {
		case ViewTargetPrincipal:
			if target.ChannelRef != "" {
				return ViewUserIntentV1{}, fmt.Errorf("a principal target must not carry a channel_ref")
			}
			if target.Principal != payload.Owner {
				return ViewUserIntentV1{}, fmt.Errorf("a principal target must be the intent owner")
			}
		case ViewTargetSlackChannel:
			if target.Principal != "" {
				return ViewUserIntentV1{}, fmt.Errorf("a slack-channel target must not carry a principal")
			}
			if !viewChannelReference(target.ChannelRef) {
				return ViewUserIntentV1{}, fmt.Errorf("subscription.target.channel_ref must be an opaque lowercase reference no longer than %d bytes", MaxViewChannelRefBytes)
			}
		}
		subscription.Target = target
		payload.Subscription = &subscription
	}
	return payload, nil
}

// ValidateViewUserIntent reports whether an intent is valid and already
// canonical.
func ValidateViewUserIntent(payload ViewUserIntentV1) error {
	canonical, err := CanonicalViewUserIntentV1(payload)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(canonical, payload) {
		return fmt.Errorf("view user intent is not canonically ordered")
	}
	return nil
}

// ValidateViewUserIntentSuccession enforces the cross-revision invariants an
// intent successor must satisfy. An intent has no terminal state: a principal
// may favorite, unfavorite, and favorite again forever.
func ValidateViewUserIntentSuccession(previous, next ViewUserIntentV1) error {
	if previous.Owner != next.Owner {
		return fmt.Errorf("view user intent revision changes its owner")
	}
	if previous.ViewCoordinate != next.ViewCoordinate || previous.IntentID != next.IntentID {
		return fmt.Errorf("view user intent revision changes the view it is about")
	}
	if previous.Repository != next.Repository {
		return fmt.Errorf("view user intent revision changes its repository")
	}
	if next.PreviousEventID == "" {
		return fmt.Errorf("view user intent revision must name the revision it replaces")
	}
	return nil
}

// BuildViewUserIntentEntity constructs the kind-30910 intent entity. Its
// generic scope is the anchor repository and its generic id is the intent
// digest, so `d` is view-intent:<encoded-repository>:<intent-id>.
func BuildViewUserIntentEntity(payload ViewUserIntentV1) (CollaborationEntity, error) {
	canonical, err := CanonicalViewUserIntentV1(payload)
	if err != nil {
		return CollaborationEntity{}, err
	}
	return buildTeamPolicyEntity(EntityViewUserIntent, canonical.Repository, canonical.IntentID, canonical)
}

// DecodeViewUserIntent strictly decodes an intent entity and proves that its
// generic identity agrees with its typed payload.
func DecodeViewUserIntent(entity CollaborationEntity) (ViewUserIntentV1, error) {
	if entity.Schema != SchemaCollaborationEntityV1 {
		return ViewUserIntentV1{}, fmt.Errorf("unsupported collaboration entity schema %q", entity.Schema)
	}
	if entity.Type != EntityViewUserIntent {
		return ViewUserIntentV1{}, fmt.Errorf("entity is not a view user intent")
	}
	var payload ViewUserIntentV1
	if err := strictFormulaDecode(entity.Data, &payload); err != nil {
		return ViewUserIntentV1{}, fmt.Errorf("decode view user intent: %w", err)
	}
	if err := ValidateViewUserIntent(payload); err != nil {
		return ViewUserIntentV1{}, err
	}
	if entity.Scope != payload.Repository || entity.ID != payload.IntentID {
		return ViewUserIntentV1{}, fmt.Errorf("view user intent entity identity does not match data")
	}
	return payload, nil
}

// ViewUserIntentDigest is the stable identity of one canonical intent payload.
func ViewUserIntentDigest(payload ViewUserIntentV1) (string, error) {
	canonical, err := CanonicalViewUserIntentV1(payload)
	if err != nil {
		return "", err
	}
	encoded, err := json.Marshal(canonical)
	if err != nil {
		return "", fmt.Errorf("encode view user intent: %w", err)
	}
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:]), nil
}

// viewChannelReference bounds an opaque delivery-channel reference to a shape
// that cannot express a URL, a credential, or whitespace.
func viewChannelReference(value string) bool {
	if value == "" || len(value) > MaxViewChannelRefBytes {
		return false
	}
	for index := 0; index < len(value); index++ {
		c := value[index]
		switch {
		case c >= 'a' && c <= 'z':
		case c >= '0' && c <= '9':
		case c == '.' || c == '_' || c == '-' || c == '/':
			if index == 0 {
				return false
			}
		default:
			return false
		}
	}
	return true
}
