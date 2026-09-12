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
	// SchemaRetentionPolicyV1 is the per-repository retention window table that
	// authorizes index compaction.
	//
	// It is signed state rather than local configuration for the same reason the
	// abuse budget is, only more so: a retention window is the sole authority
	// under which retained signed history may be DELETED. A local setting that
	// could authorize deletion would mean any operator holding a copy of a
	// repository could destroy part of its history and no verifier could tell
	// whether they were allowed to. Signing it makes every compaction checkable
	// against a revision the owner published.
	SchemaRetentionPolicyV1 = "manifest.retention-policy.v1"
	// RetentionPolicyEntityID is the single replaceable lineage per repository.
	RetentionPolicyEntityID = "retention"
	// MaxRetentionWindows bounds the table at the closed family vocabulary.
	MaxRetentionWindows = 16
	// MinRetentionDays is the shortest window any signed policy may declare.
	//
	// A window of zero would authorize deleting history the moment it is
	// written, which is indistinguishable from not retaining it at all. The
	// floor exists so that a leaked owner key cannot publish a policy that
	// makes the next compaction erase everything: the worst it can do is
	// authorize deleting history older than this.
	MinRetentionDays = 30
	// MaxRetentionDays is the longest window expressible. Beyond it, an owner
	// means "keep forever", which is said by omitting the family.
	MaxRetentionDays = 36_500
)

// RetentionFamily is the closed vocabulary of prunable history.
//
// It is closed for the same reason the abuse-budget operation vocabulary is: a
// window naming a family an enforcer does not recognise would be a signed
// statement nobody can honour. It is deliberately SMALL -- the families here are
// the ones whose contribution to a current projection can be superseded by a
// retained checkpoint, which is what makes pruning them safe at all.
type RetentionFamily string

const (
	// RetentionFamilyBlob is the attachment blob stream. Its window measures the
	// citing operation's created_at, not the blob's upload time: a BUD-04 mirror
	// resets the latter and would silently extend or shorten every window.
	RetentionFamilyBlob RetentionFamily = "blob"
	// RetentionFamilyCommentOperation is the comment stream on tasks.
	RetentionFamilyCommentOperation RetentionFamily = "comment-operation"
	// RetentionFamilyTaskOperation is the task operation stream: the field
	// sets, lifecycle transitions, and relations that a task checkpoint folds
	// into a single signed state.
	RetentionFamilyTaskOperation RetentionFamily = "task-operation"
	// RetentionFamilyEntityRevision is the kind-30910 entity revision stream:
	// old revisions in replaceable lineages that are superseded by the
	// current projected winner. An old notification-preferences revision
	// exposing plaintext subscription history is prunable under this family,
	// and so is any other replaceable entity whose historical revisions
	// become a timeline leak once the current state has settled.
	RetentionFamilyEntityRevision RetentionFamily = "entity-revision"
)

// RetentionFamilies returns the closed vocabulary in canonical order.
func RetentionFamilies() []RetentionFamily {
	return []RetentionFamily{RetentionFamilyBlob, RetentionFamilyCommentOperation, RetentionFamilyTaskOperation, RetentionFamilyEntityRevision}
}

// ValidRetentionFamily reports whether a family is in the vocabulary.
func ValidRetentionFamily(family RetentionFamily) bool {
	for _, candidate := range RetentionFamilies() {
		if candidate == family {
			return true
		}
	}
	return false
}

// RetentionFamilyForDomain maps an operation domain onto a retention family,
// and reports whether that domain is prunable at all.
//
// Every domain not named here is unprunable by construction, which is the
// conservative direction: a domain this build does not know how to supersede
// with a checkpoint must never be deleted on the strength of a window that
// happened to mention it.
func RetentionFamilyForDomain(domain OperationDomain) (RetentionFamily, bool) {
	switch domain {
	case DomainTask:
		return RetentionFamilyTaskOperation, true
	case DomainComment:
		return RetentionFamilyCommentOperation, true
	default:
		return "", false
	}
}

// RetentionFamilyForEntity maps an entity type onto a retention family,
// and reports whether the entity type produces prunable revisions.
//
// Every entity type not named here has unprunable history by construction.
// Adding an entity type to the prunable family is a deliberate decision
// that must also teach the compaction sweep how to prove the projection is
// unchanged without the pruned revisions.
func RetentionFamilyForEntity(entityType EntityType) (RetentionFamily, bool) {
	switch entityType {
	case EntityNotificationPreferences:
		return RetentionFamilyEntityRevision, true
	default:
		return "", false
	}
}
// RetentionWindowV1 is one family's retention window.
type RetentionWindowV1 struct {
	Family RetentionFamily `json:"family"`
	// RetainDays is how long history of this family is kept before a compaction
	// may consider it. It is a floor on age, never a promise of deletion:
	// nothing is deleted unless a compaction also proves the projection is
	// unchanged without it.
	RetainDays int64 `json:"retain_days"`
	// EntityTypes narrows an entity-revision window to specific entity types.
	// An empty list means every replaceable entity type in the family. Naming
	// entity_types on a non-entity family is rejected.
	//
	// This lets a policy owner write different windows for different entities:
	// notification-preferences may retire after 30 days while cycles are kept
	// for 365, without losing the closed-vocabulary safety of the family model.
	EntityTypes []EntityType `json:"entity_types,omitempty"`
}

// RetentionPolicyV1 is the repository-wide signed retention table.
//
// A family absent from the table is kept FOREVER, and an absent policy keeps
// everything forever. Nothing inherits a default: inventing a retention window
// for a repository that never asked for one would start deleting signed history
// on the authority of nobody's signature, and deletion is the one operation no
// later correction can undo.
type RetentionPolicyV1 struct {
	Schema        string              `json:"schema"`
	Repository    string              `json:"repository"`
	Policy        string              `json:"policy"`
	PolicyEventID string              `json:"policy_event_id"`
	Windows       []RetentionWindowV1 `json:"windows,omitempty"`
}

func RetentionPolicyDValue(repository string) (string, error) {
	return EntityDValue(EntityRetentionPolicy, repository, RetentionPolicyEntityID)
}

func RetentionPolicyCoordinate(repository string) (string, error) {
	owner, err := RepositoryCoordinateOwner(repository)
	if err != nil {
		return "", err
	}
	return EntityCoordinate(EntityRetentionPolicy, owner, repository, RetentionPolicyEntityID)
}

func ParseRetentionPolicyCoordinate(coordinate string) (owner, repository string, err error) {
	parts := strings.SplitN(coordinate, ":", 3)
	repository, id, err := parseEntityCoordinate(coordinate, EntityRetentionPolicy)
	if err != nil {
		return "", "", err
	}
	if id != RetentionPolicyEntityID {
		return "", "", fmt.Errorf("retention policy coordinate id must be current")
	}
	owner, err = RepositoryCoordinateOwner(repository)
	if err != nil {
		return "", "", err
	}
	if len(parts) < 2 || parts[1] != owner {
		return "", "", fmt.Errorf("retention policy coordinate author is not repository owner")
	}
	return owner, repository, nil
}

func CanonicalRetentionPolicyV1(input RetentionPolicyV1) (RetentionPolicyV1, error) {
	out := input
	if out.Schema != SchemaRetentionPolicyV1 {
		return RetentionPolicyV1{}, fmt.Errorf("retention policy schema must be %s", SchemaRetentionPolicyV1)
	}
	if err := validateRepositoryCoordinate(out.Repository); err != nil {
		return RetentionPolicyV1{}, fmt.Errorf("repository: %w", err)
	}
	if err := validatePolicyCoordinate(out.Policy, out.Repository); err != nil {
		return RetentionPolicyV1{}, fmt.Errorf("policy: %w", err)
	}
	if !lowerHexID(out.PolicyEventID) {
		return RetentionPolicyV1{}, fmt.Errorf("policy_event_id must be a lowercase event ID")
	}
	if len(out.Windows) > MaxRetentionWindows {
		return RetentionPolicyV1{}, fmt.Errorf("retention policy must contain at most %d windows", MaxRetentionWindows)
	}
	windows := append([]RetentionWindowV1(nil), out.Windows...)
	for _, window := range windows {
		if !ValidRetentionFamily(window.Family) {
			return RetentionPolicyV1{}, fmt.Errorf("retention policy names unknown family %q", window.Family)
		}
		if window.RetainDays < MinRetentionDays || window.RetainDays > MaxRetentionDays {
			return RetentionPolicyV1{}, fmt.Errorf("retention policy %s retain_days must be between %d and %d",
				window.Family, MinRetentionDays, MaxRetentionDays)
		}
		if window.Family != RetentionFamilyEntityRevision && len(window.EntityTypes) > 0 {
			return RetentionPolicyV1{}, fmt.Errorf("retention policy family %s does not accept entity_types", window.Family)
		}
		for _, entityType := range window.EntityTypes {
			if !entityType.Valid() {
				return RetentionPolicyV1{}, fmt.Errorf("retention policy entity_type %q is not in the closed vocabulary", entityType)
			}
		}
	}
	sort.Slice(windows, func(i, j int) bool { return windows[i].Family < windows[j].Family })
	for index := 1; index < len(windows); index++ {
		prev, cur := windows[index-1], windows[index]
		if prev.Family != cur.Family {
			continue
		}
		// Non-entity families are unique per policy.
		if prev.Family != RetentionFamilyEntityRevision {
			return RetentionPolicyV1{}, fmt.Errorf("retention policy repeats family %s", cur.Family)
		}
		// Two entity-revision windows with no entity types on either side
		// means two family-wide windows, which is a duplicate.
		if len(prev.EntityTypes) == 0 && len(cur.EntityTypes) == 0 {
			return RetentionPolicyV1{}, fmt.Errorf("retention policy repeats family %s", cur.Family)
		}
		// A family-wide window and a per-type window coexist: the per-type
		// window narrows the family-wide one for those types.
		if len(prev.EntityTypes) == 0 || len(cur.EntityTypes) == 0 {
			continue
		}
		// Both have entity types: check for overlap.
		for _, pt := range prev.EntityTypes {
			for _, ct := range cur.EntityTypes {
				if pt == ct {
					return RetentionPolicyV1{}, fmt.Errorf("retention policy entity_type %q appears in multiple windows for family %s", pt, cur.Family)
				}
			}
		}
	}
	if len(windows) == 0 {
		windows = nil
	}
	out.Windows = windows
	return out, nil
}

func ValidateRetentionPolicy(payload RetentionPolicyV1) error {
	canonical, err := CanonicalRetentionPolicyV1(payload)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(canonical, payload) {
		return fmt.Errorf("retention policy windows are not canonically ordered")
	}
	return nil
}

func BuildRetentionPolicyEntity(payload RetentionPolicyV1) (CollaborationEntity, error) {
	canonical, err := CanonicalRetentionPolicyV1(payload)
	if err != nil {
		return CollaborationEntity{}, err
	}
	return buildTeamPolicyEntity(EntityRetentionPolicy, canonical.Repository, RetentionPolicyEntityID, canonical)
}

func DecodeRetentionPolicy(entity CollaborationEntity) (RetentionPolicyV1, error) {
	if entity.Schema != SchemaCollaborationEntityV1 || entity.Type != EntityRetentionPolicy || entity.ID != RetentionPolicyEntityID {
		return RetentionPolicyV1{}, fmt.Errorf("entity is not a retention policy")
	}
	var payload RetentionPolicyV1
	if err := strictFormulaDecode(entity.Data, &payload); err != nil {
		return RetentionPolicyV1{}, fmt.Errorf("decode retention policy: %w", err)
	}
	if err := ValidateRetentionPolicy(payload); err != nil {
		return RetentionPolicyV1{}, err
	}
	if entity.Scope != payload.Repository {
		return RetentionPolicyV1{}, fmt.Errorf("retention policy entity identity does not match data")
	}
	return payload, nil
}

func RetentionPolicyDigest(payload RetentionPolicyV1) (string, error) {
	canonical, err := CanonicalRetentionPolicyV1(payload)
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

// RetentionWindow returns one family's window. A missing family means the
// family is kept forever, never a default window.
//
// For entity-revision windows with entity_types, the returned window is the
// family-wide one rather than a per-type match. Call RetentionWindowForEntity
// to match entity types.
func RetentionWindow(payload RetentionPolicyV1, family RetentionFamily) (RetentionWindowV1, bool) {
	for _, window := range payload.Windows {
		if window.Family == family {
			return window, true
		}
	}
	return RetentionWindowV1{}, false
}

// RetentionWindowForEntity returns the window governing one entity type in
// the entity-revision family. A per-type window wins over a family-wide
// window, and a missing family means the type is kept forever.
func RetentionWindowForEntity(payload RetentionPolicyV1, entityType EntityType) (RetentionWindowV1, bool) {
	var familyWindow RetentionWindowV1
	var foundFamily bool
	for _, window := range payload.Windows {
		if window.Family != RetentionFamilyEntityRevision {
			continue
		}
		if len(window.EntityTypes) == 0 {
			familyWindow = window
			foundFamily = true
			continue
		}
		for _, candidate := range window.EntityTypes {
			if candidate == entityType {
				return window, true
			}
		}
	}
	if foundFamily {
		return familyWindow, true
	}
	return RetentionWindowV1{}, false
}
