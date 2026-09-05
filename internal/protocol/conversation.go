package protocol

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	SchemaConversationMutationV1 = "manifest.conversation-mutation.v1"
	MaxConversationReferences    = 64
	MaxConversationLabelBytes    = 128
	MaxConversationURLBytes      = 2048
)

type ConversationKind string

const (
	ConversationKindEmail ConversationKind = "email"
	ConversationKindSlack ConversationKind = "slack"
	ConversationKindURL   ConversationKind = "url"
)

func (k ConversationKind) Valid() bool {
	return k == ConversationKindEmail || k == ConversationKindSlack || k == ConversationKindURL
}

type ConversationTargetKind string

const (
	ConversationTargetTask   ConversationTargetKind = "task"
	ConversationTargetIntake ConversationTargetKind = "intake"
)

func (k ConversationTargetKind) Valid() bool {
	return k == ConversationTargetTask || k == ConversationTargetIntake
}

// ConversationReferenceV1 is public reference metadata only. Readers must
// render URL as an outbound anchor and must never dereference it implicitly.
type ConversationReferenceV1 struct {
	Kind  ConversationKind `json:"kind"`
	Label string           `json:"label"`
	URL   string           `json:"url"`
}

// ConversationMutationV1 is the typed value of conversation/link and
// conversation/unlink. ReferenceID is SHA-256 of the normalized URL, so links
// deduplicate independently of presentation label or kind.
type ConversationMutationV1 struct {
	Schema                 string                   `json:"schema"`
	TargetKind             ConversationTargetKind   `json:"target_kind"`
	Target                 string                   `json:"target"`
	ReferenceID            string                   `json:"reference_id"`
	Reference              *ConversationReferenceV1 `json:"reference,omitempty"`
	Origins                string                   `json:"origins,omitempty"`
	OriginsEventID         string                   `json:"origins_event_id,omitempty"`
	Customer               string                   `json:"customer,omitempty"`
	CustomerEventID        string                   `json:"customer_event_id,omitempty"`
	PreviousFrontierDigest string                   `json:"previous_frontier_digest"`
}

func CanonicalConversationReferenceV1(input ConversationReferenceV1) (ConversationReferenceV1, error) {
	out := input
	if !out.Kind.Valid() {
		return ConversationReferenceV1{}, fmt.Errorf("conversation reference kind must be email, slack, or url")
	}
	if out.Label == "" || out.Label != strings.TrimSpace(out.Label) || len(out.Label) > MaxConversationLabelBytes || !utf8.ValidString(out.Label) || strings.ContainsAny(out.Label, "\x00\r\n") {
		return ConversationReferenceV1{}, fmt.Errorf("conversation reference label is invalid or exceeds %d bytes", MaxConversationLabelBytes)
	}
	normalized, err := NormalizeConversationURL(out.URL)
	if err != nil {
		return ConversationReferenceV1{}, err
	}
	out.URL = normalized
	return out, nil
}

func ConversationReferenceID(reference ConversationReferenceV1) (string, error) {
	canonical, err := CanonicalConversationReferenceV1(reference)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256([]byte(canonical.URL))
	return hex.EncodeToString(digest[:]), nil
}

// NormalizeConversationURL performs syntax-only canonicalization. It never
// resolves a hostname or performs an outbound request.
func NormalizeConversationURL(raw string) (string, error) {
	if raw == "" || raw != strings.TrimSpace(raw) || len(raw) > MaxConversationURLBytes || !utf8.ValidString(raw) || strings.ContainsAny(raw, "\x00\r\n\\\t ") {
		return "", fmt.Errorf("conversation URL is invalid or exceeds %d bytes", MaxConversationURLBytes)
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.IsAbs() == false || parsed.Opaque != "" || parsed.Host == "" {
		return "", fmt.Errorf("conversation URL must be an absolute HTTPS URL")
	}
	if !strings.EqualFold(parsed.Scheme, "https") {
		return "", fmt.Errorf("conversation URL must use HTTPS")
	}
	if parsed.User != nil {
		return "", fmt.Errorf("conversation URL contains credentials")
	}
	if parsed.Fragment != "" {
		return "", fmt.Errorf("conversation URL must not contain a fragment")
	}
	hostname := strings.ToLower(parsed.Hostname())
	if hostname == "" || strings.HasSuffix(hostname, ".") {
		return "", fmt.Errorf("conversation URL host is invalid")
	}
	port := parsed.Port()
	if port != "" {
		value, parseErr := strconv.Atoi(port)
		if parseErr != nil || value < 1 || value > 65535 {
			return "", fmt.Errorf("conversation URL port is invalid")
		}
		if port == "443" {
			port = ""
		}
	}
	for key := range parsed.Query() {
		lower := strings.ToLower(key)
		if strings.Contains(lower, "token") || strings.Contains(lower, "key") || strings.Contains(lower, "secret") || strings.Contains(lower, "signature") {
			return "", fmt.Errorf("conversation URL contains a prohibited query parameter")
		}
	}
	if port != "" {
		parsed.Host = net.JoinHostPort(hostname, port)
	} else if strings.Contains(hostname, ":") {
		parsed.Host = "[" + hostname + "]"
	} else {
		parsed.Host = hostname
	}
	parsed.Scheme = "https"
	parsed.RawQuery = parsed.Query().Encode()
	parsed.ForceQuery = false
	parsed.Path = strings.TrimRight(parsed.Path, "/")
	parsed.RawPath = ""
	return parsed.String(), nil
}

func ConversationURLOrigin(raw string) (string, error) {
	normalized, err := NormalizeConversationURL(raw)
	if err != nil {
		return "", err
	}
	parsed, _ := url.Parse(normalized)
	return "https://" + parsed.Host, nil
}

func CanonicalConversationMutationPayload(operation *Operation) (ConversationMutationV1, json.RawMessage, error) {
	if operation == nil || operation.Domain != DomainConversation || (operation.Op != OpConversationLink && operation.Op != OpConversationUnlink) {
		return ConversationMutationV1{}, nil, fmt.Errorf("operation is not a conversation mutation")
	}
	if operation.BaseCheckpoint != "" || operation.Workflow != "" || operation.WorkflowEventID != "" || operation.Field != "" || operation.ElementID != "" || len(operation.ObservedAdds) != 0 || operation.EdgeID != "" || operation.Edge != nil || operation.Import != nil {
		return ConversationMutationV1{}, nil, fmt.Errorf("conversation mutation forbids task field, set, dependency, checkpoint, workflow, and import selectors")
	}
	var payload ConversationMutationV1
	if err := strictFormulaDecode(operation.Value, &payload); err != nil {
		return ConversationMutationV1{}, nil, fmt.Errorf("decode conversation mutation: %w", err)
	}
	if payload.Schema != SchemaConversationMutationV1 {
		return ConversationMutationV1{}, nil, fmt.Errorf("conversation mutation schema must be %s", SchemaConversationMutationV1)
	}
	if !payload.TargetKind.Valid() {
		return ConversationMutationV1{}, nil, fmt.Errorf("conversation target kind must be task or intake")
	}
	if !lowerHexID(payload.ReferenceID) {
		return ConversationMutationV1{}, nil, fmt.Errorf("conversation reference_id must be a lowercase SHA-256")
	}
	if !lowerHexID(payload.PreviousFrontierDigest) {
		return ConversationMutationV1{}, nil, fmt.Errorf("conversation previous_frontier_digest must be a lowercase SHA-256")
	}
	if payload.PreviousFrontierDigest != FrontierDigest(operation.Parents) {
		return ConversationMutationV1{}, nil, fmt.Errorf("conversation previous_frontier_digest does not match parents")
	}
	switch payload.TargetKind {
	case ConversationTargetTask:
		if !validIdentifier(payload.Target) || operation.TaskID != payload.Target || len(operation.Targets) != 0 {
			return ConversationMutationV1{}, nil, fmt.Errorf("task conversation target does not match task_id")
		}
	case ConversationTargetIntake:
		if operation.TaskID != "" || len(operation.Targets) != 1 || operation.Targets[0] != payload.Target {
			return ConversationMutationV1{}, nil, fmt.Errorf("intake conversation target does not match operation targets")
		}
		_, repository, _, err := ParseIntakeRequestCoordinate(payload.Target)
		if err != nil || repository != operation.Repository {
			return ConversationMutationV1{}, nil, fmt.Errorf("intake conversation target is invalid or belongs to another repository")
		}
	}
	if operation.Op == OpConversationLink {
		if payload.Reference == nil || payload.Origins == "" || !lowerHexID(payload.OriginsEventID) {
			return ConversationMutationV1{}, nil, fmt.Errorf("conversation/link requires reference and signed origins revision")
		}
		canonical, err := CanonicalConversationReferenceV1(*payload.Reference)
		if err != nil {
			return ConversationMutationV1{}, nil, err
		}
		payload.Reference = &canonical
		id, _ := ConversationReferenceID(canonical)
		if payload.ReferenceID != id {
			return ConversationMutationV1{}, nil, fmt.Errorf("conversation reference_id does not match normalized URL")
		}
		_, repository, err := ParseConversationOriginsCoordinate(payload.Origins)
		if err != nil || repository != operation.Repository {
			return ConversationMutationV1{}, nil, fmt.Errorf("conversation origins coordinate is invalid or belongs to another repository")
		}
		if payload.TargetKind == ConversationTargetTask {
			if payload.Customer == "" || !lowerHexID(payload.CustomerEventID) {
				return ConversationMutationV1{}, nil, fmt.Errorf("task conversation link requires a customer revision")
			}
			_, repository, _, err := ParseCustomerCoordinate(payload.Customer)
			if err != nil || repository != operation.Repository {
				return ConversationMutationV1{}, nil, fmt.Errorf("conversation customer coordinate is invalid or belongs to another repository")
			}
		} else if payload.Customer != "" || payload.CustomerEventID != "" {
			return ConversationMutationV1{}, nil, fmt.Errorf("intake conversation link forbids customer evidence")
		}
	} else if payload.Reference != nil || payload.Origins != "" || payload.OriginsEventID != "" || payload.Customer != "" || payload.CustomerEventID != "" {
		return ConversationMutationV1{}, nil, fmt.Errorf("conversation/unlink forbids reference and configuration evidence")
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return ConversationMutationV1{}, nil, err
	}
	return payload, encoded, nil
}

func DecodeConversationMutation(operation Operation) (ConversationMutationV1, error) {
	payload, _, err := CanonicalConversationMutationPayload(&operation)
	return payload, err
}

func BuildConversationOperation(op OperationName, repository, policy, policyEventID string, parents []string, payload ConversationMutationV1) (Operation, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return Operation{}, err
	}
	operation := Operation{Schema: SchemaOperationV1, Domain: DomainConversation, Op: op, Repository: repository, Policy: policy, PolicyEventID: policyEventID, Parents: append([]string(nil), parents...), Value: body}
	sort.Strings(operation.Parents)
	if payload.TargetKind == ConversationTargetTask {
		operation.TaskID = payload.Target
	} else {
		operation.Targets = []string{payload.Target}
	}
	_, canonical, err := CanonicalConversationMutationPayload(&operation)
	if err != nil {
		return Operation{}, err
	}
	operation.Value = canonical
	return operation, nil
}
