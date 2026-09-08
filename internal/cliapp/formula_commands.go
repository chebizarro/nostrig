package cliapp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/chebizarro/nostrig/internal/formula"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/statepath"
	"github.com/chebizarro/nostrig/internal/workspace"
)

// PublishedFormulaPrefix marks a formula coordinate rather than a local path.
const PublishedFormulaPrefix = "30910:"

// FormulaSourceRequest describes where a formula comes from and how it binds.
type FormulaSourceRequest struct {
	// Path is a local file, "-" for stdin, or a published coordinate.
	Path string
	// Format is required for stdin, where there is no extension to infer from.
	Format string
	// Variables are name=json-value bindings.
	Variables []string
	// Root bounds the directory local component paths may reference.
	Root string
}

// LoadedFormula is a source formula plus everything needed to cook it.
type LoadedFormula struct {
	Source   formula.SourceFormula
	Bindings map[string]json.RawMessage
	Resolver formula.Resolver
}

// LoadFormulaSource reads and binds a local formula.
//
// Component resolution is confined to an explicit root so cooking a formula
// can never read files outside the directory the caller authorized.
func LoadFormulaSource(ctx context.Context, stdin io.Reader, request FormulaSourceRequest) (LoadedFormula, error) {
	if err := ctx.Err(); err != nil {
		return LoadedFormula{}, err
	}
	source, _, err := formula.ReadSource(request.Path, request.Format, stdin)
	if err != nil {
		return LoadedFormula{}, err
	}
	bindings, err := ParseFormulaVariables(request.Variables)
	if err != nil {
		return LoadedFormula{}, err
	}
	root, err := formula.FormulaRoot(source, request.Root)
	if err != nil {
		return LoadedFormula{}, err
	}
	return LoadedFormula{Source: source, Bindings: bindings, Resolver: formula.FileResolver{Root: root}}, nil
}

// LoadPublishedFormula resolves an exact published formula revision from the
// local index. The revision is mandatory: cooking "whatever is current" would
// make the resulting proto digest unreproducible.
func LoadPublishedFormula(ctx context.Context, store indexstore.Store, repository, coordinate, revision string, variables []string) (LoadedFormula, error) {
	if strings.TrimSpace(revision) == "" {
		return LoadedFormula{}, Usage("formula_revision_required",
			fmt.Errorf("--revision is required for a published formula coordinate"))
	}
	published := formula.PublishedResolver{Store: store, Repository: repository}
	resolved, err := published.ResolveFormula(ctx, formula.FormulaReference{
		Coordinate: strings.TrimSpace(coordinate), Revision: strings.TrimSpace(revision),
	})
	if err != nil {
		return LoadedFormula{}, Incomplete("formula_unresolved", "", err)
	}
	bindings, err := ParseFormulaVariables(variables)
	if err != nil {
		return LoadedFormula{}, err
	}
	return LoadedFormula{Source: resolved.Source, Bindings: bindings, Resolver: published}, nil
}

// ParseFormulaVariables decodes name=json-value bindings.
//
// Each binding must contain exactly one JSON value: accepting trailing content
// would silently drop part of what the caller wrote.
func ParseFormulaVariables(values []string) (map[string]json.RawMessage, error) {
	output := make(map[string]json.RawMessage, len(values))
	for _, value := range values {
		name, encoded, ok := strings.Cut(value, "=")
		name = strings.TrimSpace(name)
		if !ok || name == "" || encoded == "" {
			return nil, fmt.Errorf("--var must use name=json-value")
		}
		if _, duplicate := output[name]; duplicate {
			return nil, fmt.Errorf("duplicate --var %q", name)
		}
		decoder := json.NewDecoder(strings.NewReader(encoded))
		decoder.UseNumber()
		var typed any
		if err := decoder.Decode(&typed); err != nil {
			return nil, fmt.Errorf("--var %s must contain valid JSON", name)
		}
		if err := decoder.Decode(&struct{}{}); err != io.EOF {
			return nil, fmt.Errorf("--var %s must contain one JSON value", name)
		}
		canonical, err := json.Marshal(typed)
		if err != nil {
			return nil, fmt.Errorf("encode --var %s: %w", name, err)
		}
		output[name] = canonical
	}
	return output, nil
}

// Cook produces the deterministic proto for a loaded formula.
//
// Both binaries call exactly this function, so `manifest molecule cook` and
// `bd cook` yield the same proto digest for the same inputs.
func Cook(ctx context.Context, loaded LoadedFormula) (formula.ProtoV1, error) {
	proto, err := formula.Cook(ctx, loaded.Source, loaded.Bindings, loaded.Resolver)
	if err != nil {
		if ctx.Err() != nil {
			return formula.ProtoV1{}, err
		}
		return formula.ProtoV1{}, Usage(ReasonFormulaCookFailed, err)
	}
	return proto, nil
}

// WriteCookedProto persists a proto atomically, either to an explicit path or
// to the workspace's shared proto store.
func WriteCookedProto(outputPath string, proto formula.ProtoV1) (string, error) {
	if strings.TrimSpace(outputPath) != "" {
		absolute, err := filepath.Abs(outputPath)
		if err != nil {
			return "", err
		}
		if err := formula.WriteProtoAtomic(absolute, proto); err != nil {
			return "", err
		}
		return absolute, nil
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	discovery, err := workspace.Discover(cwd)
	if err != nil {
		return "", fmt.Errorf("discover workspace for proto artifact: %w", err)
	}
	store := formula.FileArtifactStore{Root: filepath.Join(discovery.Root, statepath.CanonicalDir, "protos")}
	return store.Put(proto)
}

// LoadCookedProto resolves a cooked proto artifact by path or by digest.
//
// It is the exact inverse of WriteCookedProto and shares its discovery, so a
// proto either binary cooked is one either binary can pour. A path is tried
// first and a digest is resolved from the workspace proto store, because a
// digest is meaningless outside the store that holds it.
//
// Pouring needs the proto itself, not a name for it: molecule/pour decodes the
// artifact, and the category it validates against comes from that decoding.
func LoadCookedProto(input string) (formula.ProtoV1, error) {
	input = strings.TrimSpace(input)
	if input == "" {
		return formula.ProtoV1{}, fmt.Errorf("a proto file or digest is required")
	}
	if body, err := os.ReadFile(input); err == nil {
		return formula.DecodeProto(body)
	}
	cwd, err := os.Getwd()
	if err != nil {
		return formula.ProtoV1{}, err
	}
	discovery, err := workspace.Discover(cwd)
	if err != nil {
		// The failure names only what the caller supplied: a digest is a key
		// into a workspace's proto store, so with no workspace there is nothing
		// it could name, and reporting the directory that was searched would
		// say where this process happened to be rather than what went wrong.
		return formula.ProtoV1{}, fmt.Errorf(
			"no proto artifact at %q, and no Manifest workspace to resolve it as a proto digest from", input)
	}
	return (formula.FileArtifactStore{Root: filepath.Join(discovery.Root, statepath.CanonicalDir, "protos")}).Get(input)
}

// MoleculeShow reads one indexed molecule run offline.
func (r *Runtime) MoleculeShow(ctx context.Context, store indexstore.Store, repository, identifier string, allowIncomplete bool) (formula.PublishedRun, error) {
	result, err := (formula.RunService{Store: store, Repository: repository}).Get(ctx, strings.TrimSpace(identifier))
	if err != nil {
		return formula.PublishedRun{}, err
	}
	if !result.Found {
		return formula.PublishedRun{}, NotFound("molecule_run_not_found",
			fmt.Errorf("molecule run %q was not found", identifier))
	}
	if result.Completeness != indexstore.CompletenessComplete && !allowIncomplete {
		return formula.PublishedRun{}, Incomplete("molecule_evidence_incomplete",
			"rerun with --allow-incomplete for explicitly qualified output",
			fmt.Errorf("molecule index evidence is incomplete"))
	}
	return result, nil
}
