package cliapp

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// IdentifierKind records how an identifier was matched. It is presentation
// metadata: the canonical task key is authoritative either way.
type IdentifierKind string

const (
	// IdentifierCanonical means the value was already a canonical task ID.
	IdentifierCanonical IdentifierKind = "canonical"
	// IdentifierDisplayAlias means a permanent display alias matched.
	IdentifierDisplayAlias IdentifierKind = "display_alias"
	// IdentifierAlias means an imported or provisional alias matched.
	IdentifierAlias IdentifierKind = "alias"
)

// ResolveTaskIdentifierRequest asks for exactly one canonical task.
type ResolveTaskIdentifierRequest struct {
	Repository string
	// Generation pins resolution to one active generation. Empty means the
	// resolver reads the repository's active generation itself, inside the
	// same transaction, so a lookup can never straddle two generations.
	Generation string
	Identifier string
}

// ResolvedTaskIdentifier is one canonical task plus the display metadata a
// Beads-facing renderer needs. Canonical IDs never change, so Key is always
// the value used for any subsequent read or mutation.
type ResolvedTaskIdentifier struct {
	Key          indexstore.TaskKey
	Generation   string
	Kind         IdentifierKind
	Input        string
	DisplayAlias string
	Aliases      []string
}

// ResolveTaskIdentifier resolves a canonical ID, a permanent display alias, or
// an imported/provisional alias to exactly one task.
//
// Resolution is exact and never guesses: it performs no title matching, no
// prefix matching, and no hierarchical parsing. A dotted identifier such as
// bd-a3f8.1.1 is an opaque alias string looked up verbatim, so hierarchy
// semantics stay owned by the projection that minted the alias.
//
// Ambiguity fails closed as a conflict rather than picking a winner.
func (r *Runtime) ResolveTaskIdentifier(ctx context.Context, store indexstore.Store, request ResolveTaskIdentifierRequest) (ResolvedTaskIdentifier, error) {
	repository := strings.TrimSpace(request.Repository)
	identifier := strings.TrimPrefix(strings.TrimSpace(request.Identifier), "task:")
	if store == nil {
		return ResolvedTaskIdentifier{}, Outcome(ErrorInternal, "store_required", "", fmt.Errorf("index store is required"))
	}
	if repository == "" {
		return ResolvedTaskIdentifier{}, Usage("repository_required", fmt.Errorf("repository is required to resolve a task identifier"))
	}
	if identifier == "" {
		return ResolvedTaskIdentifier{}, Usage("identifier_required", fmt.Errorf("task identifier is required"))
	}

	resolved := ResolvedTaskIdentifier{Input: identifier}
	err := store.View(ctx, func(tx indexstore.ReadTx) error {
		generation := strings.TrimSpace(request.Generation)
		if generation == "" {
			active, found, err := tx.ActiveGeneration(ctx, repository)
			if err != nil {
				return err
			}
			if !found || strings.TrimSpace(active) == "" {
				return Incomplete("generation_missing",
					"run the Manifest indexer so the repository has an active generation",
					fmt.Errorf("repository %s has no active projection generation", repository))
			}
			generation = active
		}
		resolved.Generation = generation

		key, found, err := tx.ResolveTaskIdentifier(ctx, generation, repository, identifier)
		if err != nil {
			if errors.Is(err, indexstore.ErrAmbiguousAlias) {
				return ambiguousIdentifier(identifier, err)
			}
			return err
		}
		if !found {
			return NotFound("task_not_found", fmt.Errorf("no task matches identifier %q", identifier))
		}
		resolved.Key = key
		resolved.Kind = IdentifierCanonical
		if key.TaskID != identifier {
			resolved.Kind = IdentifierAlias
		}

		record, found, err := tx.Task(ctx, key, generation)
		if err != nil {
			return err
		}
		if !found {
			// The alias index and the projection disagree; that is an index
			// integrity problem, not a missing task.
			return Integrity("alias_projection_mismatch", fmt.Errorf(
				"identifier %q resolved to task %s, which is absent from generation %s", identifier, key.TaskID, generation))
		}
		state, err := indexer.DecodeTaskState(record)
		if err != nil {
			return err
		}
		resolved.Aliases = normalizeIdentifierAliases(state.Aliases)
		resolved.DisplayAlias = displayAliasFor(ctx, tx, repository, key.TaskID, state, resolved.Aliases)
		if resolved.Kind == IdentifierAlias && resolved.DisplayAlias == identifier {
			resolved.Kind = IdentifierDisplayAlias
		}
		return nil
	})
	if err != nil {
		return ResolvedTaskIdentifier{}, err
	}
	return resolved, nil
}

// ResolveTaskIdentifiers resolves several identifiers in one transaction and
// against one generation, so a multi-task command cannot mix generations.
func (r *Runtime) ResolveTaskIdentifiers(ctx context.Context, store indexstore.Store, repository string, identifiers []string) ([]ResolvedTaskIdentifier, error) {
	out := make([]ResolvedTaskIdentifier, 0, len(identifiers))
	generation := ""
	for _, identifier := range identifiers {
		resolved, err := r.ResolveTaskIdentifier(ctx, store, ResolveTaskIdentifierRequest{
			Repository: repository, Generation: generation, Identifier: identifier,
		})
		if err != nil {
			return nil, err
		}
		generation = resolved.Generation
		out = append(out, resolved)
	}
	return out, nil
}

func ambiguousIdentifier(identifier string, err error) error {
	outcome := &OutcomeError{
		Kind: ErrorConflict, Code: "ambiguous_alias", Ambiguous: true,
		Remediation: "use the canonical task ID; the alias matches more than one task",
		Err:         fmt.Errorf("identifier %q is ambiguous: %w", identifier, err),
	}
	return outcome
}

// displayAliasFor resolves the permanent display alias in authority order.
//
// The coordinator's durable reservation wins because it is the only
// non-generation-scoped proof that an alias belongs to a task. Otherwise the
// task's own certified metadata key is used. Falling back to an arbitrary
// member of the alias set is last resort and deliberately not treated as
// certified: an imported alias must never be presented as a permanent one just
// because it sorts first.
func displayAliasFor(ctx context.Context, tx indexstore.ReadTx, repository, taskID string, state protocol.TaskStateV3, aliases []string) string {
	reservation, found, err := tx.DisplayAliasReservation(ctx, repository, taskID)
	if err == nil && found && strings.TrimSpace(reservation.Alias) != "" {
		return reservation.Alias
	}
	if certified := strings.TrimSpace(state.Metadata[protocol.DisplayAliasMetadataKey]); certified != "" {
		return certified
	}
	if len(aliases) > 0 {
		return aliases[0]
	}
	return ""
}

func normalizeIdentifierAliases(aliases []string) []string {
	seen := make(map[string]struct{}, len(aliases))
	out := make([]string, 0, len(aliases))
	for _, alias := range aliases {
		alias = strings.TrimSpace(alias)
		if alias == "" {
			continue
		}
		if _, ok := seen[alias]; ok {
			continue
		}
		seen[alias] = struct{}{}
		out = append(out, alias)
	}
	sort.Strings(out)
	return out
}
