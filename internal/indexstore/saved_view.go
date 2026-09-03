package indexstore

import (
	"encoding/json"
	"fmt"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// SavedViewKey is the logical identity of one saved-view projection: the
// repository it is anchored in, the scope token it is addressed at, and the
// composed entity id.
//
// Those are exactly the components a kind-30910 `d` value is built from, minus
// the author. Two roots signed by different authors for one scope token and one
// entity id produce the same `d`, so a relay can only ever serve one of them;
// modelling them as two rows would let a workspace report a view as current that
// no relay could hand anybody. They are competing roots of one row instead.
//
// Repository is carried alongside ScopeToken rather than derived from it because
// a team token is a kind-30910 coordinate whose anchor repository needs two
// lookups to recover, and every generation-scoped read is keyed by repository.
type SavedViewKey struct {
	Repository string `json:"repository"`
	ScopeToken string `json:"scope_token"`
	// EntityID is the composed `<scope>.<view-id>`, which is what makes a
	// personal and a repository view of one name two identities rather than one
	// row two authorization rules both claim.
	EntityID string `json:"entity_id"`
}

// SavedViewKeyForCoordinate derives the projection key a stable view coordinate
// resolves under.
func SavedViewKeyForCoordinate(coordinate string) (SavedViewKey, error) {
	_, scope, scopeToken, repository, _, id, err := protocol.ParseSavedViewCoordinate(coordinate)
	if err != nil {
		return SavedViewKey{}, err
	}
	entityID, err := protocol.SavedViewEntityID(scope, id)
	if err != nil {
		return SavedViewKey{}, err
	}
	return SavedViewKey{Repository: repository, ScopeToken: scopeToken, EntityID: entityID}, nil
}

// SavedViewRecord is the generation-scoped projection of one caller-signed
// saved-view revision. The typed payload and its canonical JSON are both
// retained: the typed form is what evaluation and query paths read, and the
// canonical bytes are what a digest and an equality check are taken over.
type SavedViewRecord struct {
	Key                             SavedViewKey         `json:"key"`
	Coordinate                      string               `json:"coordinate"`
	ProjectionGeneration            string               `json:"projection_generation"`
	View                            protocol.SavedViewV1 `json:"view"`
	ViewJSON                        json.RawMessage      `json:"view_json"`
	EventID                         string               `json:"event_id"`
	PreviousEventID                 string               `json:"previous_event_id,omitempty"`
	Author                          string               `json:"author"`
	CreatedAt                       int64                `json:"created_at"`
	Policy                          string               `json:"policy"`
	PolicyEventID                   string               `json:"policy_event_id"`
	CanonicalDataDigest             string               `json:"canonical_data_digest"`
	AuthorizationEvidenceCoordinate string               `json:"authorization_evidence_coordinate,omitempty"`
	Completeness                    Completeness         `json:"completeness"`
	Reason                          ReasonCode           `json:"reason,omitempty"`
	ProjectionDigest                string               `json:"projection_digest"`
	RowRevision                     uint64               `json:"row_revision"`
}

// Deleted reports whether the projected revision is the terminal tombstone.
func (r SavedViewRecord) Deleted() bool { return r.View.Deleted() }

// SavedViewQuery selects projected views or retained revisions. An empty
// ScopeToken lists every view in the repository; an exact EventID selects one
// retained revision rather than the current projection.
type SavedViewQuery struct {
	Repository string `json:"repository"`
	// ScopeToken restricts to one discovery anchor: the repository coordinate
	// for personal and repository views, a team coordinate for team views.
	ScopeToken string `json:"scope_token,omitempty"`
	// Scope restricts to one view scope. Personal and repository views share an
	// anchor, so a caller listing "the repository's shared views" needs this to
	// mean anything.
	Scope protocol.ViewScope `json:"scope,omitempty"`
	// Owner restricts to one root principal. It is a listing filter, never an
	// authorization: visibility is decided above this layer.
	Owner      string `json:"owner,omitempty"`
	Team       string `json:"team,omitempty"`
	Coordinate string `json:"coordinate,omitempty"`
	EventID    string `json:"event_id,omitempty"`
	// IncludeDeleted admits tombstones. They stay readable -- a caller holding a
	// stale coordinate has to be able to learn the identity is spent -- so
	// excluding them is a default rather than a rule.
	IncludeDeleted bool `json:"include_deleted,omitempty"`
	Limit          int  `json:"limit,omitempty"`
}

// CanonicalSavedViewRecord validates and normalizes one saved-view row. The
// typed payload, its canonical JSON, the stable coordinate, and the projection
// key must all describe one view; a row that disagrees with itself is refused
// rather than stored.
func CanonicalSavedViewRecord(input SavedViewRecord) (SavedViewRecord, error) {
	out := input
	canonical, err := protocol.CanonicalSavedViewV1(input.View)
	if err != nil {
		return SavedViewRecord{}, err
	}
	key, err := SavedViewKeyForCoordinate(canonical.ViewCoordinate)
	if err != nil {
		return SavedViewRecord{}, err
	}
	if key != input.Key {
		return SavedViewRecord{}, fmt.Errorf("saved view identity does not match projection key")
	}
	if canonical.Repository != input.Key.Repository {
		return SavedViewRecord{}, fmt.Errorf("saved view repository does not match projection key")
	}
	if canonical.ScopeToken != input.Key.ScopeToken {
		return SavedViewRecord{}, fmt.Errorf("saved view scope token does not match projection key")
	}
	if input.Coordinate != "" && input.Coordinate != canonical.ViewCoordinate {
		return SavedViewRecord{}, fmt.Errorf("saved view coordinate disagrees with its payload")
	}
	out.Coordinate = canonical.ViewCoordinate
	if !lowerHexEventID(input.EventID) {
		return SavedViewRecord{}, fmt.Errorf("saved view event id must be a lowercase event ID")
	}
	if input.PreviousEventID != "" && input.PreviousEventID != canonical.PreviousEventID {
		return SavedViewRecord{}, fmt.Errorf("saved view previous event disagrees with its payload")
	}
	out.PreviousEventID = canonical.PreviousEventID
	if input.Policy != "" && input.Policy != canonical.Policy {
		return SavedViewRecord{}, fmt.Errorf("saved view policy disagrees with its payload")
	}
	if input.PolicyEventID != "" && input.PolicyEventID != canonical.PolicyEventID {
		return SavedViewRecord{}, fmt.Errorf("saved view policy revision disagrees with its payload")
	}
	out.Policy, out.PolicyEventID = canonical.Policy, canonical.PolicyEventID
	out.View = canonical
	if out.ViewJSON, err = canonicalPayloadJSON(canonical, input.ViewJSON, "saved view"); err != nil {
		return SavedViewRecord{}, err
	}
	out.CanonicalDataDigest = DigestBytes(out.ViewJSON)
	if out.Completeness == "" {
		out.Completeness = CompletenessComplete
	}
	deleted := "0"
	if canonical.Deleted() {
		deleted = "1"
	}
	out.ProjectionDigest = teamPolicyDigest("saved-view", out.Key, out.EventID, out.Author, out.CreatedAt,
		out.CanonicalDataDigest, out.AuthorizationEvidenceCoordinate, out.Completeness, out.Reason, []string{
			"coordinate=" + out.Coordinate,
			"scope=" + string(canonical.Scope),
			"owner=" + canonical.Owner,
			"team=" + canonical.Team,
			"visibility=" + string(canonical.Visibility),
			"action=" + string(canonical.Action),
			"deleted=" + deleted,
			"previous=" + out.PreviousEventID,
			"policy=" + out.Policy + "@" + out.PolicyEventID,
		})
	return out, nil
}

// Clone returns a defensive copy. Callers of a read transaction must never be
// able to mutate projected state through a returned slice or pointer.
func (r SavedViewRecord) Clone() SavedViewRecord {
	out := r
	out.ViewJSON = append(json.RawMessage(nil), r.ViewJSON...)
	out.View = cloneSavedView(r.View)
	return out
}

// cloneSavedView deep-copies the pointer and slice structures a view payload
// carries. They are pointers so "absent" and "empty" stay distinguishable on
// the wire, which means a shallow copy would hand a reader a shared filter tree.
func cloneSavedView(in protocol.SavedViewV1) protocol.SavedViewV1 {
	out := in
	out.Filter = cloneViewExpression(in.Filter)
	out.Sort = append([]protocol.ViewSortV1(nil), in.Sort...)
	if in.Group != nil {
		group := *in.Group
		out.Group = &group
	}
	if in.Display != nil {
		display := *in.Display
		display.Columns = append([]protocol.ViewColumn(nil), in.Display.Columns...)
		out.Display = &display
	}
	return out
}

func cloneViewExpression(in *protocol.ViewExpressionV1) *protocol.ViewExpressionV1 {
	if in == nil {
		return nil
	}
	out := *in
	if in.Predicate != nil {
		predicate := *in.Predicate
		predicate.Values = append([]string(nil), in.Predicate.Values...)
		predicate.Numbers = append([]int32(nil), in.Predicate.Numbers...)
		predicate.Terms = append([]string(nil), in.Predicate.Terms...)
		predicate.Relations = append([]protocol.ViewGraphRelation(nil), in.Predicate.Relations...)
		if in.Predicate.From != nil {
			from := *in.Predicate.From
			from.At = cloneQueryInt64(in.Predicate.From.At)
			from.RelativeDays = cloneInt32(in.Predicate.From.RelativeDays)
			predicate.From = &from
		}
		if in.Predicate.To != nil {
			to := *in.Predicate.To
			to.At = cloneQueryInt64(in.Predicate.To.At)
			to.RelativeDays = cloneInt32(in.Predicate.To.RelativeDays)
			predicate.To = &to
		}
		out.Predicate = &predicate
	}
	if in.Children != nil {
		out.Children = make([]protocol.ViewExpressionV1, len(in.Children))
		for index := range in.Children {
			child := cloneViewExpression(&in.Children[index])
			out.Children[index] = *child
		}
	}
	return &out
}

// ViewUserIntentKey is the logical identity of one principal's intent about one
// view: the repository it is anchored in, the owner it belongs to, and the
// deterministic intent id.
//
// The owner is part of the key here, unlike every other family, and it has to
// be. Every principal's intent about one view carries the same `d` value, so
// the replaceable identity is genuinely (author, d): two owners are two events
// a relay serves side by side rather than two claims on one row.
type ViewUserIntentKey struct {
	Repository string `json:"repository"`
	Owner      string `json:"owner"`
	IntentID   string `json:"intent_id"`
}

// ViewUserIntentKeyForCoordinate derives the projection key an intent
// coordinate resolves under.
func ViewUserIntentKeyForCoordinate(coordinate string) (ViewUserIntentKey, error) {
	owner, repository, intentID, err := protocol.ParseViewUserIntentCoordinate(coordinate)
	if err != nil {
		return ViewUserIntentKey{}, err
	}
	return ViewUserIntentKey{Repository: repository, Owner: owner, IntentID: intentID}, nil
}

// ViewUserIntentRecord is the generation-scoped projection of one signed intent
// revision.
type ViewUserIntentRecord struct {
	Key                             ViewUserIntentKey         `json:"key"`
	ProjectionGeneration            string                    `json:"projection_generation"`
	Intent                          protocol.ViewUserIntentV1 `json:"intent"`
	IntentJSON                      json.RawMessage           `json:"intent_json"`
	EventID                         string                    `json:"event_id"`
	PreviousEventID                 string                    `json:"previous_event_id,omitempty"`
	Author                          string                    `json:"author"`
	CreatedAt                       int64                     `json:"created_at"`
	Policy                          string                    `json:"policy"`
	PolicyEventID                   string                    `json:"policy_event_id"`
	CanonicalDataDigest             string                    `json:"canonical_data_digest"`
	AuthorizationEvidenceCoordinate string                    `json:"authorization_evidence_coordinate,omitempty"`
	Completeness                    Completeness              `json:"completeness"`
	Reason                          ReasonCode                `json:"reason,omitempty"`
	ProjectionDigest                string                    `json:"projection_digest"`
	RowRevision                     uint64                    `json:"row_revision"`
}

// ViewUserIntentQuery selects projected intents or retained revisions.
type ViewUserIntentQuery struct {
	Repository     string `json:"repository"`
	Owner          string `json:"owner,omitempty"`
	IntentID       string `json:"intent_id,omitempty"`
	ViewCoordinate string `json:"view_coordinate,omitempty"`
	EventID        string `json:"event_id,omitempty"`
	// FavoritesOnly and SubscribedOnly are listing filters over the projected
	// state, not over the action: an intent's current state is what a reader
	// acts on, and the action only says how it got there.
	FavoritesOnly  bool `json:"favorites_only,omitempty"`
	SubscribedOnly bool `json:"subscribed_only,omitempty"`
	Limit          int  `json:"limit,omitempty"`
}

// Favorited reports the projected favorite state.
func (r ViewUserIntentRecord) Favorited() bool { return r.Intent.Favorite }

// Subscribed reports the projected subscription state.
func (r ViewUserIntentRecord) Subscribed() bool {
	return r.Intent.Subscription != nil && r.Intent.Subscription.Enabled
}

// CanonicalViewUserIntentRecord validates and normalizes one intent row.
func CanonicalViewUserIntentRecord(input ViewUserIntentRecord) (ViewUserIntentRecord, error) {
	out := input
	canonical, err := protocol.CanonicalViewUserIntentV1(input.Intent)
	if err != nil {
		return ViewUserIntentRecord{}, err
	}
	key := ViewUserIntentKey{Repository: canonical.Repository, Owner: canonical.Owner, IntentID: canonical.IntentID}
	if key != input.Key {
		return ViewUserIntentRecord{}, fmt.Errorf("view intent identity does not match projection key")
	}
	if !lowerHexEventID(input.EventID) {
		return ViewUserIntentRecord{}, fmt.Errorf("view intent event id must be a lowercase event ID")
	}
	if input.PreviousEventID != "" && input.PreviousEventID != canonical.PreviousEventID {
		return ViewUserIntentRecord{}, fmt.Errorf("view intent previous event disagrees with its payload")
	}
	out.PreviousEventID = canonical.PreviousEventID
	if input.Policy != "" && input.Policy != canonical.Policy {
		return ViewUserIntentRecord{}, fmt.Errorf("view intent policy disagrees with its payload")
	}
	if input.PolicyEventID != "" && input.PolicyEventID != canonical.PolicyEventID {
		return ViewUserIntentRecord{}, fmt.Errorf("view intent policy revision disagrees with its payload")
	}
	out.Policy, out.PolicyEventID = canonical.Policy, canonical.PolicyEventID
	out.Intent = canonical
	if out.IntentJSON, err = canonicalPayloadJSON(canonical, input.IntentJSON, "view intent"); err != nil {
		return ViewUserIntentRecord{}, err
	}
	out.CanonicalDataDigest = DigestBytes(out.IntentJSON)
	if out.Completeness == "" {
		out.Completeness = CompletenessComplete
	}
	favorite, subscribed := "0", "0"
	if out.Favorited() {
		favorite = "1"
	}
	if out.Subscribed() {
		subscribed = "1"
	}
	target := ""
	pin := ""
	if canonical.Subscription != nil {
		target = string(canonical.Subscription.Target.Type) + ":" +
			canonical.Subscription.Target.Principal + canonical.Subscription.Target.ChannelRef
		pin = canonical.Subscription.ViewEventID
	}
	out.ProjectionDigest = teamPolicyDigest("view-user-intent", out.Key, out.EventID, out.Author, out.CreatedAt,
		out.CanonicalDataDigest, out.AuthorizationEvidenceCoordinate, out.Completeness, out.Reason, []string{
			"view=" + canonical.ViewCoordinate,
			"action=" + string(canonical.Action),
			"favorite=" + favorite,
			"subscribed=" + subscribed,
			"target=" + target,
			"pin=" + pin,
			"previous=" + out.PreviousEventID,
			"policy=" + out.Policy + "@" + out.PolicyEventID,
		})
	return out, nil
}

// Clone returns a defensive copy.
func (r ViewUserIntentRecord) Clone() ViewUserIntentRecord {
	out := r
	out.IntentJSON = append(json.RawMessage(nil), r.IntentJSON...)
	if r.Intent.Subscription != nil {
		subscription := *r.Intent.Subscription
		out.Intent.Subscription = &subscription
	}
	return out
}
