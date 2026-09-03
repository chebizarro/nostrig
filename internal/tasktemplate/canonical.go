package tasktemplate

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// CanonicalRecurrenceRequest validates a request and returns its canonical
// form: templates sorted by coordinate, prior instances sorted by
// (coordinate, instant), duplicates refused.
//
// Canonicalizing rather than demanding canonical input is deliberate and is the
// opposite of the rule for signed payloads: a run assembles these facts from
// whatever order a store returned them in, and the guarantee that matters is
// that two runners holding the same facts in different orders produce the same
// plan and the same digest.
func CanonicalRecurrenceRequest(input RecurrenceRequest) (RecurrenceRequest, error) {
	request := input
	if request.At <= 0 {
		return RecurrenceRequest{}, refuse(ReasonFactsInvalid, "a recurrence request must name an explicit positive evaluation instant")
	}
	templates := append([]RecurrenceTemplate(nil), request.Templates...)
	sort.SliceStable(templates, func(i, j int) bool { return templates[i].Coordinate < templates[j].Coordinate })
	for index, candidate := range templates {
		if _, _, _, _, _, err := protocol.ParseTemplateCoordinate(candidate.Coordinate); err != nil {
			return RecurrenceRequest{}, refuse(ReasonTemplateInvalid, "template coordinate: %v", err)
		}
		if index > 0 && templates[index-1].Coordinate == candidate.Coordinate {
			// Two revisions of one coordinate in one run would produce two
			// occurrence series for one template, under two different keys.
			return RecurrenceRequest{}, refuse(ReasonTemplateInvalid, "template %q appears twice; a run considers exactly one revision per coordinate", candidate.Coordinate)
		}
		if err := protocol.ValidateTemplate(candidate.Template); err != nil {
			return RecurrenceRequest{}, refuse(ReasonTemplateInvalid, "template %q: %v", candidate.Coordinate, err)
		}
	}
	if len(templates) == 0 {
		templates = nil
	}
	request.Templates = templates

	prior := append([]PriorInstance(nil), request.Prior...)
	sort.SliceStable(prior, func(i, j int) bool {
		if prior[i].TemplateCoordinate != prior[j].TemplateCoordinate {
			return prior[i].TemplateCoordinate < prior[j].TemplateCoordinate
		}
		return prior[i].OccurrenceUTC < prior[j].OccurrenceUTC
	})
	for index, instance := range prior {
		if _, _, _, _, _, err := protocol.ParseTemplateCoordinate(instance.TemplateCoordinate); err != nil {
			return RecurrenceRequest{}, refuse(ReasonFactsInvalid, "prior instance coordinate: %v", err)
		}
		if index > 0 && prior[index-1].TemplateCoordinate == instance.TemplateCoordinate &&
			prior[index-1].OccurrenceUTC == instance.OccurrenceUTC {
			return RecurrenceRequest{}, refuse(ReasonFactsInvalid, "prior instances repeat occurrence %d of %q", instance.OccurrenceUTC, instance.TemplateCoordinate)
		}
	}
	if len(prior) == 0 {
		prior = nil
	}
	request.Prior = prior
	return request, nil
}

// RecurrenceRequestDigest is the stable identity of one canonical request, so a
// port can hash the same bytes this implementation does.
func RecurrenceRequestDigest(input RecurrenceRequest) (string, error) {
	canonical, err := CanonicalRecurrenceRequest(input)
	if err != nil {
		return "", err
	}
	return digestJSON(canonical)
}

// buildEvidence records what an instantiation resolved, against what, and to
// what, so the answer can be recomputed rather than believed.
func buildEvidence(repository string, revision TemplateRevision, workflowEventID string, input, result any) (InstantiationEvidence, error) {
	digest, err := protocol.TemplateDigest(revision.Template)
	if err != nil {
		return InstantiationEvidence{}, refuse(ReasonTemplateInvalid, "template digest: %v", err)
	}
	inputDigest, err := digestJSON(input)
	if err != nil {
		return InstantiationEvidence{}, err
	}
	resultDigest, err := digestJSON(result)
	if err != nil {
		return InstantiationEvidence{}, err
	}
	return InstantiationEvidence{
		Schema:             SchemaTemplateEvaluationV1,
		Repository:         repository,
		TemplateCoordinate: revision.Coordinate,
		TemplateEventID:    revision.EventID,
		TemplateDigest:     digest,
		Variant:            revision.Template.Variant,
		WorkflowEventID:    workflowEventID,
		InputDigest:        inputDigest,
		ResultDigest:       resultDigest,
	}, nil
}

func answersDigest(answers []FormAnswer) (string, error) {
	if len(answers) == 0 {
		return digestJSON([]FormAnswer{})
	}
	return digestJSON(answers)
}

func digestJSON(value any) (string, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return "", fmt.Errorf("encode evaluation value: %w", err)
	}
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:]), nil
}

func formatInt(value int64) string { return strconv.FormatInt(value, 10) }
