package materializer

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/chebizarro/nostrig/internal/protocol"
)

type setVersion struct {
	ref   VersionRef
	value json.RawMessage
}

type orSetElement struct {
	adds    map[string]setVersion
	removed map[string]string // add dot -> removing event ID
}

type orSet struct {
	elements map[string]*orSetElement
}

var stringSetFields = map[string]struct{}{
	"skills": {}, "spec_ids": {}, "project_ids": {}, "label_ids": {}, "labels": {},
	"commits": {}, "pull_requests": {}, "customer_request_refs": {},
	"intake_request_refs": {}, "aliases": {},
}

func cloneORSets(input map[string]*orSet) map[string]*orSet {
	output := make(map[string]*orSet, len(input))
	for field, set := range input {
		clonedSet := &orSet{elements: make(map[string]*orSetElement, len(set.elements))}
		for elementID, element := range set.elements {
			clonedElement := &orSetElement{
				adds:    make(map[string]setVersion, len(element.adds)),
				removed: make(map[string]string, len(element.removed)),
			}
			for dot, version := range element.adds {
				version.value = cloneRaw(version.value)
				clonedElement.adds[dot] = version
			}
			for dot, remover := range element.removed {
				clonedElement.removed[dot] = remover
			}
			clonedSet.elements[elementID] = clonedElement
		}
		output[field] = clonedSet
	}
	return output
}

func normalizeSetValue(field string, raw json.RawMessage) (json.RawMessage, Rejection) {
	if _, ok := stringSetFields[field]; ok {
		canonical, err := canonicalJSON(raw)
		if err != nil {
			return nil, reject(CodeInvalidValue, false, "set field %q value: %v", field, err)
		}
		var value string
		if err := json.Unmarshal(canonical, &value); err != nil || value == "" {
			return nil, reject(CodeInvalidValue, false, "set field %q requires a non-empty string", field)
		}
		if field == "aliases" && (strings.TrimSpace(value) != value || len(value) > 256 || strings.ContainsAny(value, "\x00\r\n")) {
			return nil, reject(CodeInvalidValue, false, "alias must be trimmed and at most 256 bytes")
		}
		canonical, _ = json.Marshal(value)
		return canonical, Rejection{}
	}
	if field == "evidence" {
		var artifact protocol.TaskArtifact
		if err := decodePayload(raw, &artifact); err != nil {
			return nil, reject(CodeInvalidValue, false, "evidence value: %v", err)
		}
		if err := validateArtifact(artifact); err != nil {
			return nil, reject(CodeInvalidValue, false, "evidence value: %v", err)
		}
		canonical, _ := json.Marshal(artifact)
		return canonical, Rejection{}
	}
	return nil, reject(CodeInvalidField, false, "field %q is not an observed-remove set", field)
}

// MaxArtifactReferenceBytes bounds a reference-only artifact's identifier. It
// names something outside this protocol; it is not a place to carry content.
const MaxArtifactReferenceBytes = 512

// validateArtifact accepts the two artifact forms and nothing between them.
//
// A **content-addressed** artifact carries a URL and the SHA-256 of what that
// URL serves. That rule is unchanged and unweakened: whenever an artifact
// claims a location, it must also claim the digest that makes the location
// verifiable.
//
// A **reference** artifact carries neither, and names something the protocol
// does not host -- a commit, a test run, a review record, an event ID. The
// legacy `*_evidence_ids` parameters have always recorded exactly this, and V3
// had no form for it, so every mutation carrying one was refused under strict
// shadow equivalence (nostrig-i6q). The alternative was to synthesize a URL and
// a hash for something that has neither, which would have made a content
// address that addresses no content -- the one outcome worse than not
// representing it.
//
// The two forms are told apart structurally rather than by `kind`, which is a
// category (`evidence`, `acceptance`, `execution`) and not a shape. A partial
// content address -- a URL with no digest, or a digest with no URL -- is
// neither form and stays invalid.
func validateArtifact(artifact protocol.TaskArtifact) error {
	url, sha := strings.TrimSpace(artifact.URL), strings.TrimSpace(artifact.SHA256)
	if url == "" && sha == "" {
		return validateArtifactReference(artifact)
	}
	if url == "" {
		return fmt.Errorf("url is required")
	}
	if len(artifact.SHA256) != 64 || strings.ToLower(artifact.SHA256) != artifact.SHA256 {
		return fmt.Errorf("sha256 must be 64 lowercase hex characters")
	}
	if _, err := hex.DecodeString(artifact.SHA256); err != nil {
		return fmt.Errorf("sha256 must be 64 lowercase hex characters")
	}
	return nil
}

func validateArtifactReference(artifact protocol.TaskArtifact) error {
	reference := strings.TrimSpace(artifact.Reference)
	if reference == "" {
		return fmt.Errorf("an artifact requires either a content address (url and sha256) or a reference")
	}
	if reference != artifact.Reference || len(reference) > MaxArtifactReferenceBytes ||
		strings.ContainsAny(reference, "\x00\r\n") || !utf8.ValidString(reference) {
		return fmt.Errorf("reference must be canonical UTF-8 of at most %d bytes", MaxArtifactReferenceBytes)
	}
	// A size claims a body, and a reference artifact has none here.
	if artifact.SizeBytes != 0 {
		return fmt.Errorf("a reference artifact has no size")
	}
	return nil
}

func addSetValue(sets map[string]*orSet, node *operationNode, field, elementID string, value json.RawMessage) {
	set := sets[field]
	if set == nil {
		set = &orSet{elements: make(map[string]*orSetElement)}
		sets[field] = set
	}
	element := set.elements[elementID]
	if element == nil {
		element = &orSetElement{adds: make(map[string]setVersion), removed: make(map[string]string)}
		set.elements[elementID] = element
	}
	element.adds[node.context.EventID] = setVersion{ref: versionRef(node.context), value: cloneRaw(value)}
}

func removeSetDots(sets map[string]*orSet, nodes map[string]*operationNode, node *operationNode, field, elementID string, dots []string) *Rejection {
	set := sets[field]
	if set == nil || set.elements[elementID] == nil {
		rejection := reject(CodeInvalidCausalReference, false, "set element %q/%q has no observed adds", field, elementID)
		return &rejection
	}
	element := set.elements[elementID]
	for _, dot := range dots {
		add, exists := element.adds[dot]
		if !exists {
			rejection := reject(CodeInvalidCausalReference, false, "event %s is not an add dot for %q/%q", dot, field, elementID)
			return &rejection
		}
		if _, causal := node.ancestors[dot]; !causal {
			rejection := reject(CodeInvalidCausalReference, false, "remove does not causally descend from add dot %s", dot)
			return &rejection
		}
		parent := nodes[dot]
		isNamedSetAdd := parent != nil && parent.context.Operation.Op == protocol.OpSetAdd &&
			parent.context.Operation.Field == field && parent.context.Operation.ElementID == elementID
		isEvidenceAttach := parent != nil && field == "evidence" && elementID == dot &&
			parent.context.Operation.Op == protocol.OpEvidenceAttach
		if !isNamedSetAdd && !isEvidenceAttach {
			rejection := reject(CodeInvalidCausalReference, false, "event %s is not the named set add", dot)
			return &rejection
		}
		_ = add
	}
	for _, dot := range dots {
		element.removed[dot] = node.context.EventID
	}
	return nil
}

func liveSetCandidates(element *orSetElement, nodes map[string]*operationNode) []setVersion {
	live := make(map[string]setVersion)
	for dot, version := range element.adds {
		if _, removed := element.removed[dot]; !removed {
			live[dot] = version
		}
	}
	candidates := make([]setVersion, 0, len(live))
	for dot, version := range live {
		dominated := false
		for otherDot := range live {
			if dot == otherDot {
				continue
			}
			if other := nodes[otherDot]; other != nil {
				if _, ancestor := other.ancestors[dot]; ancestor {
					dominated = true
					break
				}
			}
		}
		if !dominated {
			candidates = append(candidates, version)
		}
	}
	sort.Slice(candidates, func(i, j int) bool { return compareVersion(candidates[i].ref, candidates[j].ref) > 0 })
	return candidates
}

func projectSets(task *protocol.TaskStateV3, sets map[string]*orSet, nodes map[string]*operationNode) error {
	fields := make([]string, 0, len(sets))
	for field := range sets {
		fields = append(fields, field)
	}
	sort.Strings(fields)
	for _, field := range fields {
		set := sets[field]
		elementIDs := make([]string, 0, len(set.elements))
		for elementID := range set.elements {
			elementIDs = append(elementIDs, elementID)
		}
		sort.Strings(elementIDs)
		if field == "evidence" {
			for _, elementID := range elementIDs {
				candidates := liveSetCandidates(set.elements[elementID], nodes)
				if len(candidates) == 0 {
					continue
				}
				var artifact protocol.TaskArtifact
				if err := json.Unmarshal(candidates[0].value, &artifact); err != nil {
					return err
				}
				task.Evidence = append(task.Evidence, artifact)
			}
			continue
		}
		values := make([]string, 0, len(elementIDs))
		seen := make(map[string]struct{})
		for _, elementID := range elementIDs {
			candidates := liveSetCandidates(set.elements[elementID], nodes)
			if len(candidates) == 0 {
				continue
			}
			var value string
			if err := json.Unmarshal(candidates[0].value, &value); err != nil {
				return err
			}
			if _, duplicate := seen[value]; duplicate {
				continue
			}
			seen[value] = struct{}{}
			values = append(values, value)
		}
		values = append(taskStrings(task, field), values...)
		setTaskStrings(task, field, canonicalStrings(values))
	}
	return nil
}

func taskStrings(task *protocol.TaskStateV3, field string) []string {
	switch field {
	case "skills":
		return append([]string(nil), task.Skills...)
	case "spec_ids":
		return append([]string(nil), task.SpecIDs...)
	case "project_ids":
		return append([]string(nil), task.ProjectIDs...)
	case "label_ids":
		return append([]string(nil), task.LabelIDs...)
	case "labels":
		return append([]string(nil), task.Labels...)
	case "commits":
		return append([]string(nil), task.Commits...)
	case "pull_requests":
		return append([]string(nil), task.PullRequests...)
	case "customer_request_refs":
		return append([]string(nil), task.CustomerRequestRefs...)
	case "intake_request_refs":
		return append([]string(nil), task.IntakeRequestRefs...)
	case "aliases":
		return append([]string(nil), task.Aliases...)
	default:
		return nil
	}
}

func setTaskStrings(task *protocol.TaskStateV3, field string, values []string) {
	if len(values) == 0 {
		values = nil
	}
	switch field {
	case "skills":
		task.Skills = values
	case "spec_ids":
		task.SpecIDs = values
	case "project_ids":
		task.ProjectIDs = values
	case "label_ids":
		task.LabelIDs = values
	case "labels":
		task.Labels = values
	case "commits":
		task.Commits = values
	case "pull_requests":
		task.PullRequests = values
	case "customer_request_refs":
		task.CustomerRequestRefs = values
	case "intake_request_refs":
		task.IntakeRequestRefs = values
	case "aliases":
		task.Aliases = values
	}
}

func setConflicts(sets map[string]*orSet, nodes map[string]*operationNode) []Conflict {
	var conflicts []Conflict
	for field, set := range sets {
		for elementID, element := range set.elements {
			candidates := liveSetCandidates(element, nodes)
			if len(candidates) < 2 {
				continue
			}
			winner := candidates[0]
			for _, loser := range candidates[1:] {
				if bytes.Equal(winner.value, loser.value) {
					continue
				}
				conflicts = append(conflicts, Conflict{
					Kind: ConflictSetElement, Field: "set/" + field + "/" + elementID,
					Winner: winner.ref, Loser: loser.ref,
					WinnerValue: cloneRaw(winner.value), LoserValue: cloneRaw(loser.value),
				})
			}
		}
	}
	return conflicts
}
