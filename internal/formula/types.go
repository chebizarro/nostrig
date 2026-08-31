package formula

import (
	"context"
	"encoding/json"

	"github.com/chebizarro/nostrig/internal/protocol"
)

const (
	SchemaProtoV1       = "manifest.formula-proto.v1"
	MaxSourceBytes      = 256 << 10
	MaxProtoBytes       = 192 << 10
	MaxDocumentDepth    = 32
	MaxDocumentNodes    = 65536
	MaxCompositionDepth = 8
)

type SourceFormat string

const (
	FormatJSON SourceFormat = "json"
	FormatYAML SourceFormat = "yaml"
)

// SourceFormula is never serialized into a Nostr event. It differs from the
// wire schema only by permitting a local component path.
type SourceFormula struct {
	Schema       string                         `json:"schema"`
	FormulaID    string                         `json:"formula_id"`
	Revision     string                         `json:"revision,omitempty"`
	Name         string                         `json:"name"`
	Description  string                         `json:"description,omitempty"`
	Category     protocol.FormulaCategory       `json:"category"`
	Variables    []protocol.FormulaVariableV1   `json:"variables,omitempty"`
	Steps        []protocol.FormulaStepV1       `json:"steps"`
	Dependencies []protocol.FormulaDependencyV1 `json:"dependencies,omitempty"`
	Components   []SourceComponent              `json:"components,omitempty"`
	Origin       string                         `json:"-"`
}

type SourceComponent struct {
	Alias             string                     `json:"alias"`
	Path              string                     `json:"path,omitempty"`
	FormulaCoordinate string                     `json:"formula_coordinate,omitempty"`
	Revision          string                     `json:"revision,omitempty"`
	Bindings          map[string]json.RawMessage `json:"bindings,omitempty"`
}

type FormulaReference struct {
	Origin     string
	Path       string
	Coordinate string
	Revision   string
}

type ResolvedFormula struct {
	Source     SourceFormula
	Coordinate string
	Revision   string
}

type Resolver interface {
	ResolveFormula(ctx context.Context, reference FormulaReference) (ResolvedFormula, error)
}

type RevisionProvenance struct {
	Alias      string `json:"alias"`
	FormulaID  string `json:"formula_id"`
	Revision   string `json:"revision"`
	Coordinate string `json:"formula_coordinate,omitempty"`
}

type ProtoV1 struct {
	Schema          string                         `json:"schema"`
	ProtoDigest     string                         `json:"proto_digest"`
	FormulaID       string                         `json:"formula_id"`
	FormulaRevision string                         `json:"formula_revision"`
	Category        protocol.FormulaCategory       `json:"category"`
	Provenance      []RevisionProvenance           `json:"provenance"`
	Variables       []protocol.FormulaVariableV1   `json:"variables"`
	Bindings        map[string]json.RawMessage     `json:"bindings"`
	Steps           []protocol.FormulaStepV1       `json:"steps"`
	Dependencies    []protocol.FormulaDependencyV1 `json:"dependencies"`
}

type ValidationIssue struct {
	Code   string `json:"code"`
	Path   string `json:"path,omitempty"`
	Detail string `json:"detail"`
}

type ValidationCounts struct {
	Variables    int `json:"variables"`
	Steps        int `json:"steps"`
	Dependencies int `json:"dependencies"`
	Components   int `json:"components"`
}

type ValidationReport struct {
	Source             string                   `json:"source"`
	FormulaID          string                   `json:"formula_id,omitempty"`
	Revision           string                   `json:"revision,omitempty"`
	Category           protocol.FormulaCategory `json:"category,omitempty"`
	Counts             ValidationCounts         `json:"counts"`
	ComponentRevisions []RevisionProvenance     `json:"component_revisions"`
	Warnings           []ValidationIssue        `json:"warnings"`
	Errors             []ValidationIssue        `json:"errors"`
}
