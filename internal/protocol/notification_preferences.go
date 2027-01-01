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

// A principal's notification preferences are their own signed statement about
// what they want to hear about and where, not a row somebody wrote for them in
// a service database.
//
// That is the same reason the per-user view intent is a separate entity: a
// shared repository has one policy and many readers, so keeping a mute in the
// policy would make silencing your own notifications a rewrite of everybody
// else's. The consequence that matters is not tidiness -- it is that a
// relay-direct client can read its own preferences, evaluate the rules itself,
// and produce the same inbox a worker would have produced for it.
const (
	SchemaNotificationPreferencesV1                       = "manifest.notification-preferences.v1"
	SchemaNotificationPreferencesSealedV1                 = "manifest.notification-preferences-sealed.v1"
	SchemaNotificationPreferencesInterestsV1              = "manifest.notification-preferences-interests.v1"
	SchemaNotificationPreferencesSealedV2                 = "manifest.notification-preferences-sealed.v2"
	SchemaNotificationPreferencesInterestsV2              = "manifest.notification-preferences-interests.v2"
	SchemaNotificationPreferencesOwnerInterestsV1         = "manifest.notification-preferences-owner-interests.v1"
	SchemaNotificationPreferencesOwnerInterestsContentsV1 = "manifest.notification-preferences-owner-interests-contents.v1"
)

// Frozen preference bounds. They are small on purpose: preferences are read on
// every derivation, by every path, for every recipient of every source event.
const (
	MaxNotificationRoutes            = 8
	MaxNotificationMutes             = 128
	MaxNotificationTaskSubscriptions = 512
	MaxNotificationProjectFollows    = 256
	// MaxNotificationRuleFilters is the frozen V1 vocabulary size. An empty
	// list means all rules, including rules added by later evaluators, but a V1
	// document may explicitly name only the original six.
	MaxNotificationRuleFilters = 6
	// MaxNotificationScheduleMinute is the last minute-of-day a declarative
	// schedule may name.
	MaxNotificationScheduleMinute = 1439
)

// NotificationPreferenceAction is the closed action vocabulary. There is one:
// a preference revision is always the complete state its owner wants, so a
// partial "add a mute" action would leave the meaning of the fields it omitted
// undefined.
type NotificationPreferenceAction string

const NotificationPreferenceActionSet NotificationPreferenceAction = "set"

func (a NotificationPreferenceAction) Valid() bool { return a == NotificationPreferenceActionSet }

// NotificationScheduleModeV1 is the closed declarative schedule vocabulary.
//
// Only immediate and paused execute in this workstream. daily and weekly are
// accepted and frozen so a preference written today keeps its meaning when a
// digest scheduler lands, but they deliver nothing now and derivation says so
// with a stable omission rather than quietly behaving like immediate. A
// declarative field that silently means something else is worse than a field
// that is honestly not implemented yet.
type NotificationScheduleModeV1 string

const (
	NotificationScheduleImmediate NotificationScheduleModeV1 = "immediate"
	NotificationSchedulePaused    NotificationScheduleModeV1 = "paused"
	NotificationScheduleDaily     NotificationScheduleModeV1 = "daily"
	NotificationScheduleWeekly    NotificationScheduleModeV1 = "weekly"
)

var notificationScheduleModes = map[NotificationScheduleModeV1]struct{}{
	NotificationScheduleImmediate: {}, NotificationSchedulePaused: {},
	NotificationScheduleDaily: {}, NotificationScheduleWeekly: {},
}

func (m NotificationScheduleModeV1) Valid() bool {
	_, ok := notificationScheduleModes[m]
	return ok
}

// Executable reports whether this workstream delivers under a schedule mode.
func (m NotificationScheduleModeV1) Executable() bool { return m == NotificationScheduleImmediate }

// NotificationScheduleModes returns the complete sorted schedule vocabulary.
func NotificationScheduleModes() []NotificationScheduleModeV1 {
	out := make([]NotificationScheduleModeV1, 0, len(notificationScheduleModes))
	for mode := range notificationScheduleModes {
		out = append(out, mode)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// NotificationWeekdayV1 is the closed weekday vocabulary of a weekly schedule.
type NotificationWeekdayV1 string

const (
	NotificationMonday    NotificationWeekdayV1 = "mon"
	NotificationTuesday   NotificationWeekdayV1 = "tue"
	NotificationWednesday NotificationWeekdayV1 = "wed"
	NotificationThursday  NotificationWeekdayV1 = "thu"
	NotificationFriday    NotificationWeekdayV1 = "fri"
	NotificationSaturday  NotificationWeekdayV1 = "sat"
	NotificationSunday    NotificationWeekdayV1 = "sun"
)

var notificationWeekdays = map[NotificationWeekdayV1]int{
	NotificationMonday: 0, NotificationTuesday: 1, NotificationWednesday: 2,
	NotificationThursday: 3, NotificationFriday: 4, NotificationSaturday: 5,
	NotificationSunday: 6,
}

func (d NotificationWeekdayV1) Valid() bool {
	_, ok := notificationWeekdays[d]
	return ok
}

// NotificationWeekdays returns the vocabulary in week order, which is the only
// order a human reading a schedule would accept.
func NotificationWeekdays() []NotificationWeekdayV1 {
	out := make([]NotificationWeekdayV1, len(notificationWeekdays))
	for day, index := range notificationWeekdays {
		out[index] = day
	}
	return out
}

// NotificationScheduleV1 is the declarative delivery schedule of one route.
type NotificationScheduleV1 struct {
	Mode NotificationScheduleModeV1 `json:"mode"`
	// TimeZone, Minute, and Weekday are present exactly for the batched modes.
	// A zone is required there because "daily at 09:00" is not a fact until
	// somebody says whose morning it is.
	TimeZone string                `json:"time_zone,omitempty"`
	Minute   *int32                `json:"minute,omitempty"`
	Weekday  NotificationWeekdayV1 `json:"weekday,omitempty"`
}

// NotificationRouteV1 is one destination the owner wants notifications on.
type NotificationRouteV1 struct {
	Channel NotificationChannelV1 `json:"channel"`
	// TargetRef is the opaque adapter reference for every channel but inbox.
	// Together with Channel it is the route's identity, so two webhooks are two
	// routes rather than one route that means two things.
	TargetRef string `json:"target_ref,omitempty"`
	Enabled   bool   `json:"enabled"`
	// Rules restricts the route. An empty list means every rule in the frozen
	// vocabulary, including rules added in a later revision -- which is why a
	// reader must treat "empty" as "all" rather than expanding it on write.
	Rules    []NotificationRuleV1   `json:"rules,omitempty"`
	Schedule NotificationScheduleV1 `json:"schedule"`
}

// NotificationMuteSubjectTypeV1 is the closed vocabulary of what a mute
// silences.
type NotificationMuteSubjectTypeV1 string

const (
	NotificationMuteAll     NotificationMuteSubjectTypeV1 = "all"
	NotificationMuteTask    NotificationMuteSubjectTypeV1 = "task"
	NotificationMuteProject NotificationMuteSubjectTypeV1 = "project"
	NotificationMuteView    NotificationMuteSubjectTypeV1 = "view"
	NotificationMuteTeam    NotificationMuteSubjectTypeV1 = "team"
	NotificationMuteActor   NotificationMuteSubjectTypeV1 = "actor"
)

var notificationMuteSubjectTypes = map[NotificationMuteSubjectTypeV1]struct{}{
	NotificationMuteAll: {}, NotificationMuteTask: {}, NotificationMuteProject: {},
	NotificationMuteView: {}, NotificationMuteTeam: {}, NotificationMuteActor: {},
}

func (t NotificationMuteSubjectTypeV1) Valid() bool {
	_, ok := notificationMuteSubjectTypes[t]
	return ok
}

// NotificationMuteSubjectTypes returns the complete sorted mute vocabulary.
func NotificationMuteSubjectTypes() []NotificationMuteSubjectTypeV1 {
	out := make([]NotificationMuteSubjectTypeV1, 0, len(notificationMuteSubjectTypes))
	for subjectType := range notificationMuteSubjectTypes {
		out = append(out, subjectType)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// NotificationMuteV1 silences matching notifications before any route is
// considered. A mute beats a route on purpose: turning something off is the
// statement a person expects to win.
type NotificationMuteV1 struct {
	SubjectType NotificationMuteSubjectTypeV1 `json:"subject_type"`
	Subject     string                        `json:"subject,omitempty"`
	Rules       []NotificationRuleV1          `json:"rules,omitempty"`
}

// NotificationPreferencesSealedV1 is the public frame for interest fields
// encrypted to the policy-pinned notification coordinator.
type NotificationPreferencesSealedV1 struct {
	Schema        string `json:"schema"`
	Recipient     string `json:"recipient"`
	PolicyEventID string `json:"policy_event_id,omitempty"`
	Ciphertext    string `json:"ciphertext"`
}

// NotificationPreferencesInterestsV1 is the bound plaintext carried inside a
// NotificationPreferencesSealedV1 NIP-44 payload.
type NotificationPreferencesInterestsV1 struct {
	Schema            string               `json:"schema"`
	Owner             string               `json:"owner"`
	Repository        string               `json:"repository"`
	PolicyEventID     string               `json:"policy_event_id"`
	Mutes             []NotificationMuteV1 `json:"mutes,omitempty"`
	TaskSubscriptions []string             `json:"task_subscriptions,omitempty"`
	ProjectFollows    []string             `json:"project_follows,omitempty"`
}

// NotificationPreferencesSealedV2 is the public frame for interest fields
// encrypted to the policy-pinned notification coordinator. The seal binds
// (owner, repository, recipient) and drops policy_event_id so a policy revision
// rotation does not orphan or invalidate an existing seal.
type NotificationPreferencesSealedV2 struct {
	Schema     string `json:"schema"`
	Recipient  string `json:"recipient"`
	Ciphertext string `json:"ciphertext"`
}

// NotificationPreferencesInterestsV2 is the bound plaintext carried inside a
// NotificationPreferencesSealedV2 NIP-44 payload.
type NotificationPreferencesInterestsV2 struct {
	Schema            string               `json:"schema"`
	Owner             string               `json:"owner"`
	Repository        string               `json:"repository"`
	Recipient         string               `json:"recipient"`
	Mutes             []NotificationMuteV1 `json:"mutes,omitempty"`
	TaskSubscriptions []string             `json:"task_subscriptions,omitempty"`
	ProjectFollows    []string             `json:"project_follows,omitempty"`
}

// NotificationPreferencesOwnerInterestsV1 is the self-sealed "owner_interests"
// frame. The owner encrypts their full in-protocol interests to their own
// public key so only they can read them, satisfying the multi-device sync
// requirement without disclosing interests to the coordinator.
type NotificationPreferencesOwnerInterestsV1 struct {
	Schema     string `json:"schema"`
	Recipient  string `json:"recipient"`
	Ciphertext string `json:"ciphertext"`
}

// NotificationPreferencesOwnerInterestsContentsV1 is the bound plaintext
// carried inside a self-sealed owner_interests NIP-44 payload.
type NotificationPreferencesOwnerInterestsContentsV1 struct {
	Schema            string               `json:"schema"`
	Owner             string               `json:"owner"`
	Repository        string               `json:"repository"`
	Mutes             []NotificationMuteV1 `json:"mutes,omitempty"`
	TaskSubscriptions []string             `json:"task_subscriptions,omitempty"`
	ProjectFollows    []string             `json:"project_follows,omitempty"`
}

// NotificationPreferencesV1 is the closed typed payload of a kind-30910
// notification-preferences entity. Every revision carries the complete state:
// a revision that dropped the mutes would silently unmute everything.
type NotificationPreferencesV1 struct {
	Schema     string `json:"schema"`
	Repository string `json:"repository"`
	// Owner is the root principal. It equals the entity coordinate's author.
	Owner  string                       `json:"owner"`
	Action NotificationPreferenceAction `json:"action"`

	Policy          string `json:"policy"`
	PolicyEventID   string `json:"policy_event_id"`
	PreviousEventID string `json:"previous_event_id,omitempty"`

	// Enabled is the master switch. Disabling it is not the same as deleting
	// the entity: an absent entity means the default applies, and the default
	// is enabled.
	Enabled           bool                                     `json:"enabled"`
	Routes            []NotificationRouteV1                    `json:"routes,omitempty"`
	Mutes             []NotificationMuteV1                     `json:"mutes,omitempty"`
	TaskSubscriptions []string                                 `json:"task_subscriptions,omitempty"`
	ProjectFollows    []string                                 `json:"project_follows,omitempty"`
	Sealed            *NotificationPreferencesSealedV1         `json:"sealed_interests,omitempty"`
	OwnerInterests    *NotificationPreferencesOwnerInterestsV1 `json:"owner_interests,omitempty"`
}

// NotificationPreferencesEntityID is the fixed entity id. A principal has one
// preference document per repository, and the principal is already carried once
// by the coordinate's author -- repeating it in the id would make two
// coordinates for one document.
const NotificationPreferencesEntityID = "current"

// DefaultNotificationPreferencesV1 is the virtual preference document that
// applies when a principal has published none: enabled, one immediate inbox
// route, no mutes, no subscriptions, no follows.
//
// It is a real constructible payload rather than an implicit branch so that its
// digest can be pinned into a rule revision. "This was derived under the
// default" is then a checkable statement instead of a missing field.
func DefaultNotificationPreferencesV1(repository, owner, policy, policyEventID string) (NotificationPreferencesV1, error) {
	return CanonicalNotificationPreferencesV1(NotificationPreferencesV1{
		Schema:        SchemaNotificationPreferencesV1,
		Repository:    repository,
		Owner:         owner,
		Action:        NotificationPreferenceActionSet,
		Policy:        policy,
		PolicyEventID: policyEventID,
		Enabled:       true,
		Routes: []NotificationRouteV1{{
			Channel:  NotificationChannelInbox,
			Enabled:  true,
			Schedule: NotificationScheduleV1{Mode: NotificationScheduleImmediate},
		}},
	})
}

// NotificationPreferencesDValue builds
// notification-prefs:<encoded-repository>:current.
//
// The document is anchored at the repository rather than at the owner so a
// relay-direct client finds its own preferences in the repository round it
// already runs, exactly as it finds its own view intents.
func NotificationPreferencesDValue(repository string) (string, error) {
	if err := validateRepositoryCoordinate(repository); err != nil {
		return "", fmt.Errorf("notification preferences repository: %w", err)
	}
	return EntityDValue(EntityNotificationPreferences, repository, NotificationPreferencesEntityID)
}

// NotificationPreferencesCoordinate builds the addressable kind-30910
// coordinate of one owner's preferences in one repository.
func NotificationPreferencesCoordinate(owner, repository string) (string, error) {
	if _, err := NotificationPreferencesDValue(repository); err != nil {
		return "", err
	}
	return EntityCoordinate(EntityNotificationPreferences, owner, repository, NotificationPreferencesEntityID)
}

// ParseNotificationPreferencesCoordinate decomposes a preferences coordinate
// into its owner and anchor repository.
//
// Unlike the owner-scoped policy coordinates (see
// parseOwnerScopedEntityCoordinate), the author here is the preference owner --
// any repository member holds their own preferences -- so this deliberately
// does not prove the author is the repository owner. It proves only that the
// author is a well-formed public key and that the repository scope is valid.
func ParseNotificationPreferencesCoordinate(coordinate string) (owner, repository string, err error) {
	owner, repository, id, err := parseEntityCoordinate(coordinate, EntityNotificationPreferences)
	if err != nil {
		return "", "", err
	}
	if err := validateRepositoryCoordinate(repository); err != nil {
		return "", "", fmt.Errorf("notification preferences coordinate scope: %w", err)
	}
	if id != NotificationPreferencesEntityID {
		return "", "", fmt.Errorf("notification preferences coordinate id must be %s", NotificationPreferencesEntityID)
	}
	if !lowerHexID(owner) {
		return "", "", fmt.Errorf("notification preferences coordinate owner must be a lowercase public key")
	}
	return owner, repository, nil
}

// CanonicalNotificationPreferencesV1 validates a preference payload and returns
// its canonical form: every collection sorted and duplicate-free, so two
// clients that mean the same thing produce the same bytes and the same digest.
func CanonicalNotificationPreferencesV1(input NotificationPreferencesV1) (NotificationPreferencesV1, error) {
	payload := input
	if payload.Schema != SchemaNotificationPreferencesV1 {
		return NotificationPreferencesV1{}, fmt.Errorf("notification preferences schema must be %s", SchemaNotificationPreferencesV1)
	}
	if !payload.Action.Valid() {
		return NotificationPreferencesV1{}, fmt.Errorf("action must be set")
	}
	if err := validateRepositoryCoordinate(payload.Repository); err != nil {
		return NotificationPreferencesV1{}, fmt.Errorf("repository: %w", err)
	}
	if err := validatePolicyCoordinate(payload.Policy, payload.Repository); err != nil {
		return NotificationPreferencesV1{}, fmt.Errorf("policy: %w", err)
	}
	if !lowerHexID(payload.PolicyEventID) {
		return NotificationPreferencesV1{}, fmt.Errorf("policy_event_id must be a lowercase event ID")
	}
	if !lowerHexID(payload.Owner) {
		return NotificationPreferencesV1{}, fmt.Errorf("owner must be a lowercase public key")
	}
	if payload.PreviousEventID != "" && !lowerHexID(payload.PreviousEventID) {
		return NotificationPreferencesV1{}, fmt.Errorf("previous_event_id must be a lowercase event ID")
	}

	routes, err := canonicalNotificationRoutes(payload.Routes)
	if err != nil {
		return NotificationPreferencesV1{}, err
	}
	payload.Routes = routes
	if payload.Enabled && len(payload.Routes) == 0 {
		// Enabled with nowhere to go is a preference that cannot be satisfied.
		// Saying "enabled" and delivering nothing is the failure mode this
		// refusal exists to prevent.
		return NotificationPreferencesV1{}, fmt.Errorf("enabled preferences must declare at least one route")
	}

	hasSealed := payload.Sealed != nil || payload.OwnerInterests != nil
	if hasSealed {
		if len(payload.Mutes) != 0 || len(payload.TaskSubscriptions) != 0 || len(payload.ProjectFollows) != 0 {
			return NotificationPreferencesV1{}, fmt.Errorf("sealed_interests and owner_interests are exclusive with plaintext mutes, task_subscriptions, and project_follows")
		}
		if payload.Sealed != nil {
			if err := ValidateNotificationPreferencesSealed(payload.Sealed.Schema, payload.Sealed.PolicyEventID, payload.Sealed.Recipient, payload.Sealed.Ciphertext); err != nil {
				return NotificationPreferencesV1{}, err
			}
		}
		if payload.OwnerInterests != nil {
			if err := ValidateNotificationOwnerInterests(payload.OwnerInterests); err != nil {
				return NotificationPreferencesV1{}, err
			}
		}
		payload.Mutes, payload.TaskSubscriptions, payload.ProjectFollows = nil, nil, nil
		return payload, nil
	}

	mutes, err := canonicalNotificationMutes(payload.Mutes)
	if err != nil {
		return NotificationPreferencesV1{}, err
	}
	payload.Mutes = mutes

	subscriptions, err := sortedUniqueTaskIdentifiers(payload.TaskSubscriptions)
	if err != nil {
		return NotificationPreferencesV1{}, fmt.Errorf("task_subscriptions: %w", err)
	}
	if len(subscriptions) > MaxNotificationTaskSubscriptions {
		return NotificationPreferencesV1{}, fmt.Errorf("task_subscriptions exceed %d", MaxNotificationTaskSubscriptions)
	}
	payload.TaskSubscriptions = subscriptions

	follows, err := sortedUniqueStrings(payload.ProjectFollows)
	if err != nil {
		return NotificationPreferencesV1{}, fmt.Errorf("project_follows: %w", err)
	}
	if len(follows) > MaxNotificationProjectFollows {
		return NotificationPreferencesV1{}, fmt.Errorf("project_follows exceed %d", MaxNotificationProjectFollows)
	}
	for _, follow := range follows {
		repository, err := ProjectCoordinateRepository(follow)
		if err != nil {
			return NotificationPreferencesV1{}, fmt.Errorf("project_follows: %w", err)
		}
		if repository != payload.Repository {
			return NotificationPreferencesV1{}, fmt.Errorf("project follow %s is not anchored in repository %s", follow, payload.Repository)
		}
	}
	payload.ProjectFollows = follows
	return payload, nil
}

// ValidateNotificationPreferencesSealed checks the keyless public frame.
// It accepts both v1 and v2 schemas.
func ValidateNotificationPreferencesSealed(schema, policyEventID, recipient, ciphertext string) error {
	switch schema {
	case SchemaNotificationPreferencesSealedV1:
		if !lowerHexID(policyEventID) {
			return fmt.Errorf("sealed_interests policy_event_id must be a lowercase event ID")
		}
	case SchemaNotificationPreferencesSealedV2:
		if policyEventID != "" {
			return fmt.Errorf("sealed_interests v2 forbids policy_event_id")
		}
	default:
		return fmt.Errorf("sealed_interests schema must be %s or %s", SchemaNotificationPreferencesSealedV1, SchemaNotificationPreferencesSealedV2)
	}
	if !lowerHexID(recipient) {
		return fmt.Errorf("sealed_interests recipient must be a lowercase public key")
	}
	if !validSealedCiphertext(ciphertext) {
		return fmt.Errorf("sealed_interests ciphertext must be a NIP-44 v2 payload")
	}
	return nil
}

// ValidateNotificationOwnerInterests checks the keyless public frame for
// self-sealed owner interests.
func ValidateNotificationOwnerInterests(sealed *NotificationPreferencesOwnerInterestsV1) error {
	if sealed == nil {
		return fmt.Errorf("owner_interests is required")
	}
	if sealed.Schema != SchemaNotificationPreferencesOwnerInterestsV1 {
		return fmt.Errorf("owner_interests schema must be %s", SchemaNotificationPreferencesOwnerInterestsV1)
	}
	if !lowerHexID(sealed.Recipient) {
		return fmt.Errorf("owner_interests recipient must be a lowercase public key")
	}
	if !validSealedCiphertext(sealed.Ciphertext) {
		return fmt.Errorf("owner_interests ciphertext must be a NIP-44 v2 payload")
	}
	return nil
}

// ValidateNotificationPreferences reports whether a payload is valid and
// already canonical.
func ValidateNotificationPreferences(payload NotificationPreferencesV1) error {
	canonical, err := CanonicalNotificationPreferencesV1(payload)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(canonical, payload) {
		return fmt.Errorf("notification preferences are not canonically ordered")
	}
	return nil
}

// ValidateNotificationPreferencesSuccession enforces the cross-revision
// invariants a successor must satisfy. Preferences have no terminal state: a
// principal may mute and unmute forever.
func ValidateNotificationPreferencesSuccession(previous, next NotificationPreferencesV1) error {
	if previous.Owner != next.Owner {
		return fmt.Errorf("notification preferences revision changes its owner")
	}
	if previous.Repository != next.Repository {
		return fmt.Errorf("notification preferences revision changes its repository")
	}
	if next.PreviousEventID == "" {
		return fmt.Errorf("notification preferences revision must name the revision it replaces")
	}
	return nil
}

// BuildNotificationPreferencesEntity constructs the kind-30910 preferences
// entity. Its generic scope is the anchor repository and its generic id is
// current, so `d` is notification-prefs:<encoded-repository>:current.
func BuildNotificationPreferencesEntity(payload NotificationPreferencesV1) (CollaborationEntity, error) {
	canonical, err := CanonicalNotificationPreferencesV1(payload)
	if err != nil {
		return CollaborationEntity{}, err
	}
	return buildTeamPolicyEntity(EntityNotificationPreferences, canonical.Repository, NotificationPreferencesEntityID, canonical)
}

// DecodeNotificationPreferences strictly decodes a preferences entity and
// proves its generic identity agrees with its typed payload.
func DecodeNotificationPreferences(entity CollaborationEntity) (NotificationPreferencesV1, error) {
	if entity.Schema != SchemaCollaborationEntityV1 {
		return NotificationPreferencesV1{}, fmt.Errorf("unsupported collaboration entity schema %q", entity.Schema)
	}
	if entity.Type != EntityNotificationPreferences {
		return NotificationPreferencesV1{}, fmt.Errorf("entity is not a notification preferences document")
	}
	var payload NotificationPreferencesV1
	if err := strictFormulaDecode(entity.Data, &payload); err != nil {
		return NotificationPreferencesV1{}, fmt.Errorf("decode notification preferences: %w", err)
	}
	if err := ValidateNotificationPreferences(payload); err != nil {
		return NotificationPreferencesV1{}, err
	}
	if entity.Scope != payload.Repository || entity.ID != NotificationPreferencesEntityID {
		return NotificationPreferencesV1{}, fmt.Errorf("notification preferences entity identity does not match data")
	}
	return payload, nil
}

// NotificationPreferencesDigest is the stable identity of one canonical
// preference payload. It is what a rule revision commits to, including for the
// virtual default.
func NotificationPreferencesDigest(payload NotificationPreferencesV1) (string, error) {
	canonical, err := CanonicalNotificationPreferencesV1(payload)
	if err != nil {
		return "", err
	}
	encoded, err := json.Marshal(canonical)
	if err != nil {
		return "", fmt.Errorf("encode notification preferences: %w", err)
	}
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:]), nil
}

// AppliesTo reports whether a route's rule filter covers a rule, regardless of
// whether the route is switched on. It is separate from RouteMatches because
// "this route is off" and "this route was never about that rule" are different
// answers, and a caller that conflated them could not say why nothing was
// delivered.
func (r NotificationRouteV1) AppliesTo(rule NotificationRuleV1) bool {
	return notificationRuleFilterMatches(r.Rules, rule)
}

// RouteMatches reports whether a route is enabled for a rule.
func (r NotificationRouteV1) RouteMatches(rule NotificationRuleV1) bool {
	return r.Enabled && r.AppliesTo(rule)
}

// MuteMatches reports whether a mute silences one rule about one subject.
//
// The subject arguments are the notification's own facts, never anything read
// out of an untrusted payload: task is the task it is about, project the
// project coordinate, view the view coordinate, team the team coordinate, and
// actor the resolved root principal who caused it.
func (m NotificationMuteV1) MuteMatches(rule NotificationRuleV1, task, project, view, team, actor string) bool {
	if !notificationRuleFilterMatches(m.Rules, rule) {
		return false
	}
	switch m.SubjectType {
	case NotificationMuteAll:
		return true
	case NotificationMuteTask:
		return task != "" && m.Subject == task
	case NotificationMuteProject:
		return project != "" && m.Subject == project
	case NotificationMuteView:
		return view != "" && m.Subject == view
	case NotificationMuteTeam:
		return team != "" && m.Subject == team
	case NotificationMuteActor:
		return actor != "" && m.Subject == actor
	default:
		return false
	}
}

func notificationRuleFilterMatches(filter []NotificationRuleV1, rule NotificationRuleV1) bool {
	if len(filter) == 0 {
		return true
	}
	for _, candidate := range filter {
		if candidate == rule {
			return true
		}
	}
	return false
}

func canonicalNotificationRoutes(input []NotificationRouteV1) ([]NotificationRouteV1, error) {
	if len(input) == 0 {
		return nil, nil
	}
	if len(input) > MaxNotificationRoutes {
		return nil, fmt.Errorf("routes exceed %d", MaxNotificationRoutes)
	}
	routes := append([]NotificationRouteV1(nil), input...)
	for index := range routes {
		route := routes[index]
		if !route.Channel.Valid() {
			return nil, fmt.Errorf("route channel %q is unknown", route.Channel)
		}
		if route.Channel.RequiresTargetRef() {
			if !OpaqueReference(route.TargetRef, MaxNotificationTargetRefBytes) {
				return nil, fmt.Errorf("route channel %q requires an opaque lowercase target_ref no longer than %d bytes", route.Channel, MaxNotificationTargetRefBytes)
			}
		} else if route.TargetRef != "" {
			return nil, fmt.Errorf("route channel %q addresses the owner and forbids a target_ref", route.Channel)
		}
		rules, err := canonicalNotificationRuleFilter(route.Rules)
		if err != nil {
			return nil, fmt.Errorf("route %s: %w", route.Channel, err)
		}
		route.Rules = rules
		schedule, err := canonicalNotificationSchedule(route.Schedule)
		if err != nil {
			return nil, fmt.Errorf("route %s schedule: %w", route.Channel, err)
		}
		route.Schedule = schedule
		routes[index] = route
	}
	sort.SliceStable(routes, func(i, j int) bool {
		if routes[i].Channel != routes[j].Channel {
			return routes[i].Channel < routes[j].Channel
		}
		return routes[i].TargetRef < routes[j].TargetRef
	})
	for index := 1; index < len(routes); index++ {
		if routes[index-1].Channel == routes[index].Channel && routes[index-1].TargetRef == routes[index].TargetRef {
			return nil, fmt.Errorf("route %s is declared twice", routes[index].Channel)
		}
	}
	return routes, nil
}

func canonicalNotificationMutes(input []NotificationMuteV1) ([]NotificationMuteV1, error) {
	if len(input) == 0 {
		return nil, nil
	}
	if len(input) > MaxNotificationMutes {
		return nil, fmt.Errorf("mutes exceed %d", MaxNotificationMutes)
	}
	mutes := append([]NotificationMuteV1(nil), input...)
	for index := range mutes {
		mute := mutes[index]
		if !mute.SubjectType.Valid() {
			return nil, fmt.Errorf("mute subject_type %q is unknown", mute.SubjectType)
		}
		switch mute.SubjectType {
		case NotificationMuteAll:
			if mute.Subject != "" {
				return nil, fmt.Errorf("an all mute forbids a subject")
			}
		case NotificationMuteTask:
			if !validIdentifier(mute.Subject) {
				return nil, fmt.Errorf("a task mute subject must be a canonical task identifier")
			}
		case NotificationMuteProject:
			if _, _, _, _, err := ParseProjectCoordinate(mute.Subject); err != nil {
				return nil, fmt.Errorf("a project mute subject: %w", err)
			}
		case NotificationMuteView:
			if _, _, _, _, _, _, err := ParseSavedViewCoordinate(mute.Subject); err != nil {
				return nil, fmt.Errorf("a view mute subject: %w", err)
			}
		case NotificationMuteTeam:
			if _, _, err := ParseTeamCoordinate(mute.Subject); err != nil {
				return nil, fmt.Errorf("a team mute subject: %w", err)
			}
		case NotificationMuteActor:
			if !lowerHexID(mute.Subject) {
				return nil, fmt.Errorf("an actor mute subject must be a lowercase public key")
			}
		}
		rules, err := canonicalNotificationRuleFilter(mute.Rules)
		if err != nil {
			return nil, fmt.Errorf("mute %s: %w", mute.SubjectType, err)
		}
		mute.Rules = rules
		mutes[index] = mute
	}
	sort.SliceStable(mutes, func(i, j int) bool {
		if mutes[i].SubjectType != mutes[j].SubjectType {
			return mutes[i].SubjectType < mutes[j].SubjectType
		}
		if mutes[i].Subject != mutes[j].Subject {
			return mutes[i].Subject < mutes[j].Subject
		}
		return strings.Join(ruleStrings(mutes[i].Rules), ",") < strings.Join(ruleStrings(mutes[j].Rules), ",")
	})
	for index := 1; index < len(mutes); index++ {
		if reflect.DeepEqual(mutes[index-1], mutes[index]) {
			return nil, fmt.Errorf("mute %s is declared twice", mutes[index].SubjectType)
		}
	}
	return mutes, nil
}

func canonicalNotificationRuleFilter(input []NotificationRuleV1) ([]NotificationRuleV1, error) {
	if len(input) == 0 {
		return nil, nil
	}
	if len(input) > MaxNotificationRuleFilters {
		return nil, fmt.Errorf("rule filter exceeds %d rules", MaxNotificationRuleFilters)
	}
	rules := append([]NotificationRuleV1(nil), input...)
	sort.Slice(rules, func(i, j int) bool { return rules[i] < rules[j] })
	for index, rule := range rules {
		if !NotificationRuleValidForEvaluator(NotificationEvaluatorRevisionV1, rule) {
			return nil, fmt.Errorf("notification preferences v1 cannot filter rule %q", rule)
		}
		if index > 0 && rules[index-1] == rule {
			return nil, fmt.Errorf("rule %q is repeated", rule)
		}
	}
	return rules, nil
}

func canonicalNotificationSchedule(input NotificationScheduleV1) (NotificationScheduleV1, error) {
	schedule := input
	if !schedule.Mode.Valid() {
		return NotificationScheduleV1{}, fmt.Errorf("mode must be one of immediate, paused, daily, or weekly")
	}
	switch schedule.Mode {
	case NotificationScheduleImmediate, NotificationSchedulePaused:
		if schedule.TimeZone != "" || schedule.Minute != nil || schedule.Weekday != "" {
			return NotificationScheduleV1{}, fmt.Errorf("mode %q forbids time_zone, minute, and weekday", schedule.Mode)
		}
	case NotificationScheduleDaily, NotificationScheduleWeekly:
		if _, err := savedViewLocation(schedule.TimeZone); err != nil {
			return NotificationScheduleV1{}, fmt.Errorf("time_zone: %w", err)
		}
		if schedule.Minute == nil || *schedule.Minute < 0 || *schedule.Minute > MaxNotificationScheduleMinute {
			return NotificationScheduleV1{}, fmt.Errorf("minute must be 0..%d", MaxNotificationScheduleMinute)
		}
		if schedule.Mode == NotificationScheduleWeekly {
			if !schedule.Weekday.Valid() {
				return NotificationScheduleV1{}, fmt.Errorf("a weekly schedule must name a weekday")
			}
		} else if schedule.Weekday != "" {
			return NotificationScheduleV1{}, fmt.Errorf("a daily schedule forbids a weekday")
		}
	}
	return schedule, nil
}

func ruleStrings(rules []NotificationRuleV1) []string {
	out := make([]string, 0, len(rules))
	for _, rule := range rules {
		out = append(out, string(rule))
	}
	return out
}

func sortedUniqueStrings(values []string) ([]string, error) {
	if len(values) == 0 {
		return nil, nil
	}
	out := append([]string(nil), values...)
	sort.Strings(out)
	for index, value := range out {
		if value == "" {
			return nil, fmt.Errorf("collection contains an empty value")
		}
		if index > 0 && out[index-1] == value {
			return nil, fmt.Errorf("collection repeats %q", value)
		}
	}
	return out, nil
}

func sortedUniqueTaskIdentifiers(values []string) ([]string, error) {
	out, err := sortedUniqueStrings(values)
	if err != nil {
		return nil, err
	}
	for _, value := range out {
		if !validIdentifier(value) {
			return nil, fmt.Errorf("%q is not a canonical task identifier", value)
		}
	}
	return out, nil
}
