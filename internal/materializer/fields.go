package materializer

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/chebizarro/nostrig/internal/protocol"
)

type scalarKind uint8

const (
	scalarRequiredString scalarKind = iota
	scalarOptionalString
	scalarPriority
	scalarNonNegativeInt32
	scalarUnixSeconds
	scalarBool
	scalarMetadata
)

var scalarFields = map[string]scalarKind{
	"title": scalarRequiredString,

	"created_by":  scalarOptionalString,
	"description": scalarOptionalString, "issue_type": scalarOptionalString,
	"assignee": scalarOptionalString, "owner": scalarOptionalString,
	"blocker_description": scalarOptionalString, "acceptance_criteria": scalarOptionalString,
	"notes": scalarOptionalString, "team_id": scalarOptionalString,
	"design": scalarOptionalString, "parent_id": scalarOptionalString,
	"cycle_id": scalarOptionalString, "duplicate_of": scalarOptionalString,
	"superseded_by": scalarOptionalString, "template_id": scalarOptionalString,
	"recurrence_rule": scalarOptionalString, "project": scalarOptionalString,
	"epic": scalarOptionalString, "queue": scalarOptionalString,
	"branch": scalarOptionalString,

	"priority":        scalarPriority,
	"estimate_points": scalarNonNegativeInt32,

	"created_at": scalarUnixSeconds, "updated_at": scalarUnixSeconds, "due_at": scalarUnixSeconds,
	"defer_until": scalarUnixSeconds, "archived_at": scalarUnixSeconds,
	"recover_until": scalarUnixSeconds, "expires_at": scalarUnixSeconds,
	"next_occurrence": scalarUnixSeconds,

	"pinned": scalarBool, "hooked": scalarBool, "assignee_soft": scalarBool,
}

func normalizeScalar(field string, raw json.RawMessage, clear bool) (json.RawMessage, bool, Rejection) {
	kind, ok := scalarFields[field]
	if !ok && strings.HasPrefix(field, "metadata/") {
		key := strings.TrimPrefix(field, "metadata/")
		if !validMetadataKey(key) {
			return nil, false, reject(CodeInvalidField, false, "metadata key is empty or invalid")
		}
		kind, ok = scalarMetadata, true
	}
	if !ok {
		return nil, false, reject(CodeInvalidField, false, "field %q is not a direct scalar field", field)
	}
	if clear {
		if kind == scalarRequiredString {
			return nil, false, reject(CodeInvalidField, false, "field %q cannot be cleared", field)
		}
		return json.RawMessage("null"), true, Rejection{}
	}

	canonical, err := canonicalJSON(raw)
	if err != nil {
		return nil, false, reject(CodeInvalidValue, false, "field %q value: %v", field, err)
	}
	// A sealed value arrives as a typed object where a string is expected. It
	// is accepted for exactly the fields the split allows and refused for every
	// other, and the refusal is structural rather than cryptographic: this
	// runs on nodes that hold no epoch key and must still decide.
	//
	// The check is deliberately ordered before the string decode so that a
	// sealed record offered for a non-sealable field is rejected as a sealing
	// violation -- naming the rule it broke -- rather than as "requires a
	// string", which would send an implementer looking for a type bug.
	if sealed, isSealed := decodeSealedScalar(canonical); isSealed {
		if err := protocol.ValidateSealedTaskField(field, sealed); err != nil {
			return nil, false, reject(CodeInvalidValue, false, "%v", err)
		}
		return canonical, false, Rejection{}
	}
	switch kind {
	case scalarRequiredString, scalarOptionalString, scalarMetadata:
		var value string
		if err := json.Unmarshal(canonical, &value); err != nil {
			return nil, false, reject(CodeInvalidValue, false, "field %q requires a string", field)
		}
		if kind == scalarRequiredString && value == "" {
			return nil, false, reject(CodeInvalidValue, false, "field %q requires a non-empty string", field)
		}
		canonical, _ = json.Marshal(value)
	case scalarPriority:
		value, err := decodeInteger(canonical)
		if err != nil || !((value >= 0 && value <= 4) || value == 9) {
			return nil, false, reject(CodeInvalidValue, false, "field %q requires priority 0..4 or 9", field)
		}
		canonical, _ = json.Marshal(value)
	case scalarNonNegativeInt32:
		value, err := decodeInteger(canonical)
		if err != nil || value < 0 || value > int64(^uint32(0)>>1) {
			return nil, false, reject(CodeInvalidValue, false, "field %q requires a non-negative int32", field)
		}
		canonical, _ = json.Marshal(value)
	case scalarUnixSeconds:
		value, err := decodeInteger(canonical)
		if err != nil {
			return nil, false, reject(CodeInvalidValue, false, "field %q requires Unix seconds", field)
		}
		canonical, _ = json.Marshal(value)
	case scalarBool:
		var value bool
		if err := json.Unmarshal(canonical, &value); err != nil {
			return nil, false, reject(CodeInvalidValue, false, "field %q requires a boolean", field)
		}
		canonical, _ = json.Marshal(value)
	default:
		panic("unknown scalar kind")
	}
	return canonical, false, Rejection{}
}

func decodeInteger(raw json.RawMessage) (int64, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var number json.Number
	if err := decoder.Decode(&number); err != nil {
		return 0, err
	}
	return number.Int64()
}

// decodeSealedScalar reports whether a canonical scalar value is a sealed
// record, and returns it.
//
// The discriminator is the schema string and nothing else. A JSON object is not
// a valid value for any scalar field, so an object bearing the sealed schema is
// unambiguous, and an object bearing anything else falls through to the ordinary
// type rejection rather than being silently treated as sealed.
func decodeSealedScalar(raw json.RawMessage) (*protocol.SealedContentV1, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, false
	}
	var probe struct {
		Schema string `json:"schema"`
	}
	if err := json.Unmarshal(trimmed, &probe); err != nil || probe.Schema != protocol.SchemaSealedContentV1 {
		return nil, false
	}
	var sealed protocol.SealedContentV1
	if err := json.Unmarshal(trimmed, &sealed); err != nil {
		return nil, false
	}
	return &sealed, true
}

func validMetadataKey(key string) bool {
	return key != "" && len(key) <= 256 && strings.TrimSpace(key) == key &&
		!strings.ContainsAny(key, "\x00\r\n") && utf8.ValidString(key)
}

func applyScalarValue(task *protocol.TaskStateV3, field string, raw json.RawMessage, clear bool) error {
	kind, ok := scalarFields[field]
	metadataKey := ""
	if !ok && strings.HasPrefix(field, "metadata/") {
		kind, ok = scalarMetadata, true
		metadataKey = strings.TrimPrefix(field, "metadata/")
	}
	if !ok {
		return fmt.Errorf("unknown scalar field %q", field)
	}
	if clear {
		// Clearing drops the sealed record too. A field/clear that left the
		// ciphertext behind would leave the task still carrying the content the
		// clear was asked to remove.
		if task.SealedContent != nil {
			delete(task.SealedContent, field)
			if len(task.SealedContent) == 0 {
				task.SealedContent = nil
			}
		}
		switch kind {
		case scalarOptionalString:
			setStringField(task, field, "")
		case scalarPriority:
			task.Priority = nil
		case scalarNonNegativeInt32:
			task.EstimatePoints = nil
		case scalarUnixSeconds:
			setTimeField(task, field, nil)
		case scalarBool:
			setBoolField(task, field, false)
		case scalarMetadata:
			delete(task.Metadata, metadataKey)
			if len(task.Metadata) == 0 {
				task.Metadata = nil
			}
		default:
			return fmt.Errorf("field %q cannot be cleared", field)
		}
		return nil
	}

	// A sealed winner projects as ciphertext held beside the task rather than
	// as prose inside it. The plaintext field is cleared, not left stale: a
	// reader that sees both a sealed record and a leftover plaintext title
	// would have no way to know which one was current, and the stale one would
	// be the leak.
	if sealed, isSealed := decodeSealedScalar(raw); isSealed {
		if err := protocol.ValidateSealedTaskField(field, sealed); err != nil {
			return err
		}
		if task.SealedContent == nil {
			task.SealedContent = make(map[string]*protocol.SealedContentV1)
		}
		copied := *sealed
		task.SealedContent[field] = &copied
		setStringField(task, field, "")
		return nil
	}
	// A plaintext winner supersedes any sealed value the field previously held,
	// for the same reason in the other direction.
	if task.SealedContent != nil {
		delete(task.SealedContent, field)
		if len(task.SealedContent) == 0 {
			task.SealedContent = nil
		}
	}

	switch kind {
	case scalarRequiredString, scalarOptionalString:
		var value string
		if err := json.Unmarshal(raw, &value); err != nil {
			return err
		}
		setStringField(task, field, value)
	case scalarPriority:
		value, err := decodeInteger(raw)
		if err != nil {
			return err
		}
		converted := int32(value)
		task.Priority = &converted
	case scalarNonNegativeInt32:
		value, err := decodeInteger(raw)
		if err != nil {
			return err
		}
		converted := int32(value)
		task.EstimatePoints = &converted
	case scalarUnixSeconds:
		value, err := decodeInteger(raw)
		if err != nil {
			return err
		}
		setTimeField(task, field, &value)
	case scalarBool:
		var value bool
		if err := json.Unmarshal(raw, &value); err != nil {
			return err
		}
		setBoolField(task, field, value)
	case scalarMetadata:
		var value string
		if err := json.Unmarshal(raw, &value); err != nil {
			return err
		}
		if task.Metadata == nil {
			task.Metadata = make(map[string]string)
		}
		task.Metadata[metadataKey] = value
	}
	return nil
}

func setStringField(task *protocol.TaskStateV3, field, value string) {
	switch field {
	case "title":
		task.Title = value
	case "description":
		task.Description = value
	case "issue_type":
		task.IssueType = value
	case "created_by":
		task.CreatedBy = value
	case "assignee":
		task.Assignee = value
	case "owner":
		task.Owner = value
	case "blocker_description":
		task.BlockerDescription = value
	case "acceptance_criteria":
		task.AcceptanceCriteria = value
	case "notes":
		task.Notes = value
	case "team_id":
		task.TeamID = value
	case "design":
		task.Design = value
	case "parent_id":
		task.ParentID = value
		task.Epic = value
	case "cycle_id":
		task.CycleID = value
	case "duplicate_of":
		task.DuplicateOf = value
	case "superseded_by":
		task.SupersededBy = value
	case "template_id":
		task.TemplateID = value
	case "recurrence_rule":
		task.RecurrenceRule = value
	case "project":
		task.Project = value
	case "epic":
		task.Epic = value
	case "queue":
		task.Queue = value
	case "branch":
		task.Branch = value
	}
}

func setTimeField(task *protocol.TaskStateV3, field string, value *int64) {
	switch field {
	case "created_at":
		task.CreatedAt = value
	case "updated_at":
		task.UpdatedAt = value
	case "due_at":
		task.DueAt = value
	case "defer_until":
		task.DeferUntil = value
	case "archived_at":
		task.ArchivedAt = value
	case "recover_until":
		task.RecoverUntil = value
	case "expires_at":
		task.ExpiresAt = value
	case "next_occurrence":
		task.NextOccurrence = value
	}
}

func setBoolField(task *protocol.TaskStateV3, field string, value bool) {
	switch field {
	case "pinned":
		task.Pinned = value
	case "hooked":
		task.Hooked = value
	case "assignee_soft":
		task.AssigneeSoft = value
	}
}
