package dependency

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Relation is the closed Phase-1 dependency vocabulary.
type Relation string

const (
	RelationBlocks         Relation = "blocks"
	RelationBlockedBy      Relation = "blocked-by"
	RelationTracks         Relation = "tracks"
	RelationRelated        Relation = "related"
	RelationParentChild    Relation = "parent-child"
	RelationDiscoveredFrom Relation = "discovered-from"
	RelationUntil          Relation = "until"
	RelationCausedBy       Relation = "caused-by"
	RelationValidates      Relation = "validates"
	RelationSupersedes     Relation = "supersedes"
)

var allRelations = []Relation{
	RelationBlockedBy, RelationBlocks, RelationCausedBy, RelationDiscoveredFrom,
	RelationParentChild, RelationRelated, RelationSupersedes, RelationTracks,
	RelationUntil, RelationValidates,
}

func (r Relation) Valid() bool {
	for _, candidate := range allRelations {
		if r == candidate {
			return true
		}
	}
	return false
}

// Relations returns the canonical closed relation set.
func Relations() []Relation { return append([]Relation(nil), allRelations...) }

// NormalizeRelation validates a canonical relation name.
func NormalizeRelation(value string) (Relation, error) {
	relation := Relation(value)
	if !relation.Valid() {
		return "", fmt.Errorf("unknown dependency relation %q", value)
	}
	return relation, nil
}

// GateMode is the closed dependency-gate vocabulary.
type GateMode string

const (
	GateNone         GateMode = "none"
	GateAllChild     GateMode = "all-child"
	GateAnyChild     GateMode = "any-child"
	GateHuman        GateMode = "human"
	GateTimer        GateMode = "timer"
	GateCI           GateMode = "ci"
	GateForge        GateMode = "forge"
	GateCrossProject GateMode = "cross-project"
)

var allGateModes = []GateMode{
	GateAllChild, GateAnyChild, GateCI, GateCrossProject, GateForge, GateHuman, GateNone, GateTimer,
}

func (g GateMode) Valid() bool {
	for _, candidate := range allGateModes {
		if g == candidate {
			return true
		}
	}
	return false
}

// GateModes returns the canonical closed gate-mode set.
func GateModes() []GateMode { return append([]GateMode(nil), allGateModes...) }

// NormalizeGateMode maps the protocol's omitted value to the explicit internal
// none mode and rejects every other unknown spelling.
func NormalizeGateMode(value string) (GateMode, error) {
	if value == "" {
		return GateNone, nil
	}
	mode := GateMode(value)
	if !mode.Valid() {
		return "", fmt.Errorf("unknown dependency gate mode %q", value)
	}
	return mode, nil
}

// TargetKind classifies dependency targets for traversal and resolver routing.
type TargetKind string

const (
	TargetLocalTask          TargetKind = "local_task"
	TargetExternalCapability TargetKind = "external_capability"
	TargetExternalCoordinate TargetKind = "external_coordinate"
)

// Target is a normalized dependency target.
type Target struct {
	Kind       TargetKind `json:"kind"`
	Canonical  string     `json:"canonical"`
	TaskID     string     `json:"task_id,omitempty"`
	Project    string     `json:"project,omitempty"`
	Capability string     `json:"capability,omitempty"`
}

// NormalizeTarget classifies local task IDs, explicit external capabilities,
// and Nostr addressable coordinates. No other colon-bearing form is accepted.
func NormalizeTarget(value string) (Target, error) {
	if value == "" || strings.TrimSpace(value) != value || !utf8.ValidString(value) || containsControl(value) {
		return Target{}, fmt.Errorf("dependency target must be non-empty canonical UTF-8")
	}
	if strings.HasPrefix(value, "task:") {
		id := strings.TrimPrefix(value, "task:")
		if !validTargetIdentifier(id) {
			return Target{}, fmt.Errorf("invalid local task target %q", value)
		}
		return Target{Kind: TargetLocalTask, Canonical: id, TaskID: id}, nil
	}
	if strings.HasPrefix(value, "external:") {
		parts := strings.Split(value, ":")
		if len(parts) != 3 || !validExternalIdentifier(parts[1]) || !validExternalIdentifier(parts[2]) {
			return Target{}, fmt.Errorf("external capability target must be external:<project>:<capability>")
		}
		return Target{
			Kind: TargetExternalCapability, Canonical: value,
			Project: parts[1], Capability: parts[2],
		}, nil
	}
	if strings.Contains(value, ":") {
		parts := strings.SplitN(value, ":", 3)
		kind, err := strconv.Atoi(parts[0])
		if len(parts) != 3 || err != nil || strconv.Itoa(kind) != parts[0] || kind < 30000 || kind >= 40000 ||
			!lowerHex(parts[1], 64) || parts[2] == "" || len(parts[2]) > 512 {
			return Target{}, fmt.Errorf("invalid external addressable coordinate %q", value)
		}
		return Target{Kind: TargetExternalCoordinate, Canonical: value}, nil
	}
	if !validTargetIdentifier(value) {
		return Target{}, fmt.Errorf("invalid local task target %q", value)
	}
	return Target{Kind: TargetLocalTask, Canonical: value, TaskID: value}, nil
}

func validTargetIdentifier(value string) bool {
	return value != "" && len(value) <= 256 && strings.TrimSpace(value) == value &&
		!strings.Contains(value, ":") && utf8.ValidString(value) && !containsControl(value)
}

func validExternalIdentifier(value string) bool {
	if !validTargetIdentifier(value) {
		return false
	}
	for _, r := range value {
		if unicode.IsSpace(r) {
			return false
		}
	}
	return true
}

func containsControl(value string) bool {
	for _, r := range value {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

func lowerHex(value string, length int) bool {
	if len(value) != length {
		return false
	}
	for _, r := range value {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}
