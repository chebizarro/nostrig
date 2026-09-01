package main

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/bdcompat"
	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/spf13/cobra"
)

// memoryQueryFlags are the shared read options for the memory commands.
type memoryQueryFlags struct {
	tags     []string
	search   string
	limit    int
	scope    string
	scopeRef string
	owner    string
}

func addMemoryQueryFlags(cmd *cobra.Command, flags *memoryQueryFlags) {
	set := cmd.Flags()
	set.StringArrayVar(&flags.tags, "tag", nil, "Filter by tag; repeat to require several")
	set.StringVar(&flags.search, "search", "", "Lexical search over memory bodies")
	set.IntVar(&flags.limit, "limit", 0, "Maximum memories to return")
	set.StringVar(&flags.scope, "scope", "", "Memory scope: personal, agent, team, or repository")
	set.StringVar(&flags.scopeRef, "scope-ref", "", "Scope reference for agent or team scope")
	set.StringVar(&flags.owner, "owner", "", "Owner pubkey")
}

// runMemoryQuery performs one signed authorized read and renders its payload.
//
// Memory reads are signed ContextVM queries rather than index reads: the
// coordinator decides what the caller is authorized to see, so the shell must
// not answer from a local projection.
func runMemoryQuery(cmd *cobra.Command, options *globalOptions, command, operation string,
	params map[string]any, text func(io.Writer, json.RawMessage) error) error {

	raw, _, err := options.runtime().ExecuteQuery(cmd.Context(), cliapp.MutationRequest{
		CLIOperation: operation, Params: params, Recipient: options.recipient,
		Relays: options.relays, Timeout: options.timeout,
	})
	if err != nil {
		return bdcompat.WithCommand(command, err)
	}
	// The native payload is carried verbatim inside the compatibility envelope
	// rather than being re-shaped, so no field is lost in translation.
	var payload any
	if json.Unmarshal(raw, &payload) != nil {
		payload = json.RawMessage(raw)
	}
	return emit(cmd, options, command, payload, func(w io.Writer) error { return text(w, raw) })
}

func memoryQueryParams(options *globalOptions, cmd *cobra.Command, flags memoryQueryFlags,
	extra map[string]any) (map[string]any, error) {

	config, err := options.resolveWorkspace(cmd)
	if err != nil {
		return nil, err
	}
	return cliapp.MemoryQuery{
		Repository: config.RepositoryAddr, Tags: flags.tags, Search: flags.search,
		Limit: flags.limit, Scope: flags.scope, ScopeRef: flags.scopeRef, Owner: flags.owner,
	}.Params(extra)
}

func newMemoriesCmd(options *globalOptions) *cobra.Command {
	flags := memoryQueryFlags{}
	cmd := &cobra.Command{Use: "memories", Short: "List durable memories", Args: noArgs()}
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		params, err := memoryQueryParams(options, cmd, flags, nil)
		if err != nil {
			return bdcompat.WithCommand("memories", err)
		}
		return runMemoryQuery(cmd, options, "memories", cliapp.OpMemoryList, params, writeMemoryTable)
	}
	addMemoryQueryFlags(cmd, &flags)
	return cmd
}

func newRecallCmd(options *globalOptions) *cobra.Command {
	flags := memoryQueryFlags{}
	cmd := &cobra.Command{Use: "recall <key>", Short: "Recall one durable memory by key", Args: exactArgs(1)}
	cmd.RunE = func(cmd *cobra.Command, positional []string) error {
		params, err := memoryQueryParams(options, cmd, flags, map[string]any{"keys": []string{positional[0]}})
		if err != nil {
			return bdcompat.WithCommand("recall", err)
		}
		return runMemoryQuery(cmd, options, "recall", cliapp.OpMemoryRecall, params, writeMemoryTable)
	}
	addMemoryQueryFlags(cmd, &flags)
	return cmd
}

// defaultPrimeBudget is the documented default context budget for bd prime.
const defaultPrimeBudget = 2048

func newPrimeCmd(options *globalOptions) *cobra.Command {
	flags := memoryQueryFlags{}
	var budget int
	var noMemory bool
	cmd := &cobra.Command{
		Use:   "prime",
		Short: "Emit Manifest agent guidance and primed memory context",
		Args:  noArgs(),
	}
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		// Guidance is Manifest-specific and never claims bd semantics Manifest
		// does not implement.
		if noMemory {
			return emit(cmd, options, "prime",
				map[string]any{"guidance": primeGuidance(), "memories": []any{}},
				func(w io.Writer) error { return writeGuidance(w, primeGuidance()) })
		}
		params, err := memoryQueryParams(options, cmd, flags, map[string]any{"budget_tokens": budget})
		if err != nil {
			return bdcompat.WithCommand("prime", err)
		}
		raw, _, err := options.runtime().ExecuteQuery(cmd.Context(), cliapp.MutationRequest{
			CLIOperation: cliapp.OpMemoryPrime, Params: params, Recipient: options.recipient,
			Relays: options.relays, Timeout: options.timeout,
		})
		if err != nil {
			return bdcompat.WithCommand("prime", err)
		}
		var memories any
		if json.Unmarshal(raw, &memories) != nil {
			memories = json.RawMessage(raw)
		}
		payload := map[string]any{"guidance": primeGuidance(), "memories": memories}
		return emit(cmd, options, "prime", payload, func(w io.Writer) error {
			if err := writeGuidance(w, primeGuidance()); err != nil {
				return err
			}
			return writeMemoryTable(w, raw)
		})
	}
	addMemoryQueryFlags(cmd, &flags)
	cmd.Flags().IntVar(&budget, "budget", defaultPrimeBudget, "Context budget in tokens")
	cmd.Flags().BoolVar(&noMemory, "no-memory", false, "Emit guidance only and skip the memory query")
	return cmd
}

// primeGuidance is Manifest-appropriate agent guidance. It deliberately points
// at Manifest concepts rather than repeating Beads workflow advice that would
// not apply here.
func primeGuidance() []string {
	return []string{
		"Manifest state is signed Nostr events reconciled into a local index; there is no Dolt database.",
		"Reads are served from the local index and are qualified by evidence; use --allow-incomplete to accept unproven output.",
		"Mutations are signed, coordinated commands: bd claim requires online coordination and never edits local state.",
		"Every mutation is based on the task's current revision; a competing write returns a conflict rather than being rebased.",
		".beads/issues.jsonl is a sync-maintained compatibility projection and is never read as task authority.",
		"Commands without a landed Manifest backend fail with exit 9 and name a native alternative.",
	}
}

func writeGuidance(w io.Writer, lines []string) error {
	for _, line := range lines {
		if _, err := fmt.Fprintf(w, "guidance\t%s\n", cell(line)); err != nil {
			return err
		}
	}
	return nil
}

// writeMemoryTable renders whichever memory collection the payload carries,
// without assuming a shape the coordinator did not promise.
func writeMemoryTable(w io.Writer, raw json.RawMessage) error {
	var envelope struct {
		Memories []struct {
			MemoryID  string   `json:"memory_id"`
			Key       string   `json:"key"`
			Title     string   `json:"title"`
			Body      string   `json:"body"`
			Tags      []string `json:"tags"`
			CreatedAt *int64   `json:"created_at"`
		} `json:"memories"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		_, writeErr := w.Write(append([]byte(strings.TrimSpace(string(raw))), '\n'))
		return writeErr
	}
	if _, err := fmt.Fprintln(w, "key\tmemory_id\tcreated_at\ttags\ttitle"); err != nil {
		return err
	}
	for _, memory := range envelope.Memories {
		created := "-"
		if memory.CreatedAt != nil {
			created = time.Unix(*memory.CreatedAt, 0).UTC().Format(time.RFC3339)
		}
		title := memory.Title
		if title == "" {
			title = memory.Body
		}
		if _, err := fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n",
			memory.Key, memory.MemoryID, created,
			strings.Join(memory.Tags, ","), cell(title)); err != nil {
			return err
		}
	}
	return nil
}
