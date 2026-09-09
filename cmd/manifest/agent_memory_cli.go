package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
	cascontextvm "git.sharegap.net/cascadia/cascadia-go/contextvm"
	casnostr "git.sharegap.net/cascadia/cascadia-go/nostr"
	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/chebizarro/nostrig/internal/envutil"
	"github.com/chebizarro/nostrig/internal/indexstore"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskfabric"
	"github.com/spf13/cobra"
)

type memoryQueryOptions struct {
	repoAddr  string
	scope     string
	scopeRef  string
	owner     string
	tags      []string
	search    string
	recipient string
	relays    []string
	timeout   time.Duration
}

type memoryQueryEnvelope struct {
	Schema                string                    `json:"schema"`
	Repository            string                    `json:"repository"`
	GenerationID          string                    `json:"generation_id"`
	EvaluatedAt           time.Time                 `json:"evaluated_at"`
	Completeness          indexstore.Completeness   `json:"completeness"`
	MissingSeedProvenance bool                      `json:"missing_seed_provenance"`
	OmittedSealed         int                       `json:"omitted_sealed,omitempty"`
	Memories              []indexstore.MemoryRecord `json:"memories"`
}

type memoryRememberOptions struct {
	key, title, scope, agentID, team, owner                 string
	tags, sourceTasks, sourceEvents                         []string
	expiresAt, sensitivity, repoAddr, policy, policyEventID string
	mutation                                                mutationOptions
}

func newMemoryCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "memory", Short: "Remember, find, prime, and forget policy-scoped memory"}
	cmd.PersistentFlags().Bool("json", false, "Emit the stable machine-readable JSON schema")
	cmd.AddCommand(newMemoryRememberCmd(), newMemoryListCmd(), newMemoryRecallCmd(), newMemoryForgetCmd(), newMemoryPrimeCmd())
	return cmd
}

func newMemoryRememberCmd() *cobra.Command {
	opts := memoryRememberOptions{scope: string(protocol.MemoryScopePersonal), sensitivity: string(protocol.MemorySensitivityInternal),
		repoAddr: strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR")), mutation: defaultMutationOptions()}
	cmd := &cobra.Command{Use: "remember [body]", Short: "Append a full-state memory remember operation", Args: cobra.MaximumNArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		body := ""
		if len(args) == 1 {
			body = args[0]
		}
		return runMemoryRemember(cmd, opts, body, nil)
	}}
	cmd.Flags().StringVar(&opts.key, "key", "", "Stable memory key; omit for a deterministic content key")
	cmd.Flags().StringVar(&opts.title, "title", "", "Memory title")
	cmd.Flags().StringVar(&opts.scope, "scope", opts.scope, "Memory scope: personal, agent, team, or repository")
	cmd.Flags().StringVar(&opts.agentID, "agent-id", strings.TrimSpace(envutil.Get("MANIFEST_AGENT_ID")), "Agent scope identifier")
	cmd.Flags().StringVar(&opts.team, "team", "", "Canonical kind-30910 team coordinate")
	cmd.Flags().StringVar(&opts.owner, "owner", "", "Memory owner pubkey; defaults to the signer")
	cmd.Flags().StringSliceVar(&opts.tags, "tag", nil, "Memory tag (repeatable)")
	cmd.Flags().StringSliceVar(&opts.sourceTasks, "source-task", nil, "Source task ID (repeatable)")
	cmd.Flags().StringSliceVar(&opts.sourceEvents, "source-event", nil, "Source event ID (repeatable)")
	cmd.Flags().StringVar(&opts.expiresAt, "expires-at", "", "Expiration in RFC3339")
	// All five sensitivities are now offered. private, secret, and
	// encrypted-required seal title, body, and tags under the team epoch key
	// this workspace holds in custody, which means they additionally require
	// --scope team, --team, and an explicit --key. Each of those is refused
	// before a key is touched rather than after the operation is signed.
	cmd.Flags().StringVar(&opts.sensitivity, "sensitivity", opts.sensitivity,
		"Sensitivity: public or internal (plaintext), or private, secret, or encrypted-required "+
			"(sealed under the team epoch key; needs --scope team, --team, --key, and a synced key)")
	addMemoryMutationIdentityFlags(cmd, &opts.repoAddr, &opts.policy, &opts.policyEventID)
	addMutationFlags(cmd, &opts.mutation)
	return cmd
}

func runMemoryRemember(cmd *cobra.Command, opts memoryRememberOptions, body string, importMetadata *protocol.ImportMetadata) error {
	if strings.TrimSpace(opts.repoAddr) == "" || strings.TrimSpace(opts.policy) == "" || strings.TrimSpace(opts.policyEventID) == "" {
		return exitError(exitUsage, fmt.Errorf("--repo-addr, --policy, and --policy-event-id are required"))
	}
	ctx := cmd.Context()
	signer, _, err := signerFromOptions(ctx, signingOptions{}, true)
	if err != nil {
		return err
	}
	pubkey, err := publicKeyFromSigner(ctx, signer)
	if err != nil {
		return err
	}
	owner := strings.ToLower(strings.TrimSpace(opts.owner))
	if owner == "" {
		owner = strings.ToLower(pubkey)
	}
	scope := protocol.MemoryScope(strings.ToLower(strings.TrimSpace(opts.scope)))
	scopeRef := ""
	switch scope {
	case protocol.MemoryScopePersonal:
	case protocol.MemoryScopeAgent:
		scopeRef = strings.TrimSpace(opts.agentID)
	case protocol.MemoryScopeTeam:
		scopeRef = strings.TrimSpace(opts.team)
	case protocol.MemoryScopeRepository:
		scopeRef = strings.TrimSpace(opts.repoAddr)
	default:
		return exitError(exitUsage, fmt.Errorf("invalid --scope %q", opts.scope))
	}
	tags, tasks, events := sortedCLIValues(opts.tags), sortedCLIValues(opts.sourceTasks), sortedCLIValues(opts.sourceEvents)
	payload := protocol.MemoryAppendPayload{Schema: protocol.SchemaMemoryAppendV1, Action: protocol.MemoryActionRemember,
		Key: strings.TrimSpace(opts.key), Scope: scope, ScopeRef: scopeRef, Owner: owner, Title: opts.title, Body: body,
		Tags: tags, SourceTaskIDs: tasks, SourceEventIDs: events, Sensitivity: protocol.MemorySensitivity(strings.ToLower(strings.TrimSpace(opts.sensitivity)))}
	if strings.TrimSpace(opts.expiresAt) != "" {
		expires, parseErr := time.Parse(time.RFC3339, strings.TrimSpace(opts.expiresAt))
		if parseErr != nil {
			return exitError(exitUsage, fmt.Errorf("invalid --expires-at: %w", parseErr))
		}
		seconds := expires.Unix()
		payload.ExpiresAt = &seconds
	}
	if payload.Key == "" {
		// A sealed memory may not fall back to an auto key: the auto key is
		// "auto-" + sha256 over the very title and body about to be sealed, and
		// it is published in the clear. Refusing here rather than generating one
		// and letting the protocol reject it means the plaintext digest is never
		// computed at all.
		if payload.Sensitivity.RequiresSealing() {
			return exitError(exitUsage, fmt.Errorf(
				"sensitivity %q requires an explicit --key; an auto key is a public digest of the plaintext it hides",
				payload.Sensitivity))
		}
		payload.Key, err = protocol.GenerateMemoryKey(protocol.MemoryIdentitySeed{Repository: opts.repoAddr, Scope: scope, ScopeRef: scopeRef,
			Owner: owner, Title: payload.Title, Body: payload.Body, Tags: tags, SourceTaskIDs: tasks, SourceEventIDs: events})
	} else {
		payload.Key, err = protocol.NormalizeMemoryKey(payload.Key)
	}
	if err != nil {
		return exitError(exitUsage, err)
	}
	payload.MemoryID, err = protocol.MemoryID(opts.repoAddr, payload)
	if err != nil {
		return exitError(exitUsage, err)
	}
	// Sealing runs after the identity is fixed, because the binding carried
	// inside the ciphertext names the memory ID. That ordering is safe because
	// MemoryID derives from (repository, scope, scope_ref, owner, key) and never
	// from title or body, so clearing the plaintext afterwards cannot move the
	// record. A plaintext sensitivity returns the payload untouched.
	if payload.Sensitivity.RequiresSealing() {
		custodian, custodyErr := openEpochCustodian(ctx, signer)
		if custodyErr != nil {
			return custodyErr
		}
		// The local index is opened only on the sealing path. `grant sync-keys`
		// deliberately still needs none: a workspace must be able to take
		// custody of a key before it has ever indexed the repository, and only
		// the decision of which epoch to seal UNDER depends on signed state.
		store, epochs, epochErr := openTeamEpochSource(cmd, opts.repoAddr)
		if epochErr != nil {
			return epochErr
		}
		defer store.Close()
		payload, _, err = cliapp.SealMemoryPayload(ctx, custodian, epochs, opts.repoAddr, payload)
		if err != nil {
			return err
		}
	}
	return submitMemoryOperation(cmd, "memory-remember", opts.repoAddr, opts.policy, opts.policyEventID, nil, payload, importMetadata, opts.mutation, signer)
}

func newMemoryForgetCmd() *cobra.Command {
	var identifier, repoAddr, policy, policyEventID, scope, scopeRef, owner string
	opts := defaultMutationOptions()
	repoAddr = strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR"))
	cmd := &cobra.Command{Use: "forget <key-or-id>", Short: "Append a causal tombstone for the current memory", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		identifier = strings.TrimSpace(args[0])
		if repoAddr == "" || policy == "" || policyEventID == "" {
			return exitError(exitUsage, fmt.Errorf("--repo-addr, --policy, and --policy-event-id are required"))
		}
		query := memoryQueryOptions{repoAddr: repoAddr, scope: scope, scopeRef: scopeRef, owner: owner,
			recipient: opts.recipient, relays: opts.relays, timeout: opts.timeout}
		raw, err := runAgentQuery(cmd, "memory-recall", memoryQueryParams(query, map[string]any{"identifier": identifier}))
		if err != nil {
			return err
		}
		envelope, err := decodeMemoryEnvelope(raw, false)
		if err != nil {
			return err
		}
		if len(envelope.Memories) == 0 {
			return exitError(exitNotFound, fmt.Errorf("memory %s not found", identifier))
		}
		if len(envelope.Memories) != 1 {
			return exitError(exitConflict, fmt.Errorf("memory identifier is ambiguous; provide --scope and --scope-ref"))
		}
		record := envelope.Memories[0]
		signer, _, err := signerFromOptions(cmd.Context(), signingOptions{}, true)
		if err != nil {
			return err
		}
		payload := protocol.MemoryAppendPayload{Schema: protocol.SchemaMemoryAppendV1, Action: protocol.MemoryActionForget,
			MemoryID: record.Key.MemoryID, Key: record.Snapshot.Key, Scope: record.Snapshot.Scope, ScopeRef: record.Snapshot.ScopeRef, Owner: record.Snapshot.Owner}
		return submitMemoryOperation(cmd, "memory-forget", repoAddr, policy, policyEventID, record.Frontier, payload, nil, opts, signer)
	}}
	addMemoryMutationIdentityFlags(cmd, &repoAddr, &policy, &policyEventID)
	cmd.Flags().StringVar(&scope, "scope", "", "Disambiguating memory scope")
	cmd.Flags().StringVar(&scopeRef, "scope-ref", "", "Disambiguating scope reference")
	cmd.Flags().StringVar(&owner, "owner", "", "Disambiguating owner pubkey")
	addMutationFlags(cmd, &opts)
	return cmd
}

func submitMemoryOperation(cmd *cobra.Command, cliOperation, repository, policy, policyEventID string, parents []string,
	payload protocol.MemoryAppendPayload, importMetadata *protocol.ImportMetadata, opts mutationOptions, signer nip34.Signer) error {
	value, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	operation := protocol.Operation{Schema: protocol.SchemaOperationV1, Domain: protocol.DomainMemory, Op: protocol.OpMemoryAppend,
		Repository: repository, Policy: policy, PolicyEventID: policyEventID, Parents: sortedCLIValues(parents), Value: value, Import: importMetadata}
	operationEvent, err := nip34.BuildManifestOperationEvent(operation, time.Now().UTC())
	if err != nil {
		return exitError(exitUsage, err)
	}
	if err := signer.SignEvent(cmd.Context(), operationEvent); err != nil {
		return err
	}
	params := map[string]any{"repo_addr": repository, "operation_event": operationEvent}
	command, err := buildAgentCommand(cliOperation, opts, params)
	if err != nil {
		return err
	}
	return runSignedMemoryCommand(cmd, cliOperation, command, operationEvent, payload, opts, signer)
}

func newMemoryListCmd() *cobra.Command {
	opts := defaultMemoryQueryOptions()
	var allowIncomplete bool
	cmd := &cobra.Command{Use: "list", Short: "List authorized active-generation memories", RunE: func(cmd *cobra.Command, args []string) error {
		raw, err := runAgentQuery(cmd, "memory-list", memoryQueryParams(opts, nil))
		if err != nil {
			return err
		}
		envelope, err := decodeMemoryEnvelope(raw, allowIncomplete)
		if err != nil {
			return err
		}
		return emitMemoryList(cmd, raw, envelope)
	}}
	addMemoryQueryFlags(cmd, &opts, true, true)
	cmd.Flags().BoolVar(&allowIncomplete, "allow-incomplete", false, "Allow qualified incomplete list results")
	return cmd
}

func newMemoryRecallCmd() *cobra.Command {
	opts := defaultMemoryQueryOptions()
	cmd := &cobra.Command{Use: "recall <key-or-id>", Short: "Recall one unambiguous authorized memory", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		raw, err := runAgentQuery(cmd, "memory-recall", memoryQueryParams(opts, map[string]any{"identifier": strings.TrimSpace(args[0])}))
		if err != nil {
			return err
		}
		envelope, err := decodeMemoryEnvelope(raw, false)
		if err != nil {
			return err
		}
		if len(envelope.Memories) == 0 {
			return exitError(exitNotFound, fmt.Errorf("memory %s not found", args[0]))
		}
		if len(envelope.Memories) > 1 {
			return exitError(exitConflict, fmt.Errorf("memory identifier is ambiguous; provide --scope and --scope-ref"))
		}
		if agentJSON(cmd) {
			_, err = cmd.OutOrStdout().Write(append(raw, '\n'))
			return err
		}
		record := envelope.Memories[0]
		_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\t%s\t%s\n%s\n", record.Snapshot.Scope, record.Snapshot.Key, record.Key.MemoryID, record.Snapshot.Title, record.Snapshot.Body)
		return err
	}}
	addMemoryQueryFlags(cmd, &opts, false, false)
	return cmd
}

func newMemoryPrimeCmd() *cobra.Command {
	opts := defaultMemoryQueryOptions()
	var query string
	var maxBytes, maxTokens int
	cmd := &cobra.Command{Use: "prime", Short: "Pack deterministic authorized memory context within one explicit budget", RunE: func(cmd *cobra.Command, args []string) error {
		if (maxBytes > 0) == (maxTokens > 0) {
			return exitError(exitUsage, fmt.Errorf("exactly one of --max-bytes or --max-tokens is required"))
		}
		params := memoryQueryParams(opts, map[string]any{"query": query})
		if maxBytes > 0 {
			params["max_bytes"] = maxBytes
		} else {
			params["max_tokens"] = maxTokens
		}
		raw, err := runAgentQuery(cmd, "memory-prime", params)
		if err != nil {
			return err
		}
		var qualification struct {
			Completeness indexstore.Completeness `json:"completeness"`
			Missing      bool                    `json:"missing_seed_provenance"`
			Text         string                  `json:"text"`
		}
		if err := json.Unmarshal(raw, &qualification); err != nil {
			return fmt.Errorf("decode memory prime response: %w", err)
		}
		if qualification.Completeness != indexstore.CompletenessComplete || qualification.Missing {
			return exitError(exitIncomplete, fmt.Errorf("memory prime response is incomplete"))
		}
		if agentJSON(cmd) {
			_, err = cmd.OutOrStdout().Write(append(raw, '\n'))
			return err
		}
		_, err = fmt.Fprint(cmd.OutOrStdout(), qualification.Text)
		return err
	}}
	addMemoryQueryFlags(cmd, &opts, true, false)
	cmd.Flags().StringVar(&query, "query", "", "Lexical prime query")
	cmd.Flags().IntVar(&maxBytes, "max-bytes", 0, "Maximum rendered UTF-8 bytes")
	cmd.Flags().IntVar(&maxTokens, "max-tokens", 0, "Maximum non-whitespace text spans")
	return cmd
}

func defaultMemoryQueryOptions() memoryQueryOptions {
	return memoryQueryOptions{repoAddr: strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR")), recipient: strings.TrimSpace(envutil.Get("MANIFEST_RECIPIENT")), timeout: 30 * time.Second}
}

func addMemoryQueryFlags(cmd *cobra.Command, opts *memoryQueryOptions, includeTags, includeSearch bool) {
	cmd.Flags().StringVar(&opts.repoAddr, "repo-addr", opts.repoAddr, "Repository coordinate; defaults to MANIFEST_REPO_ADDR")
	cmd.Flags().StringVar(&opts.scope, "scope", "", "Memory scope")
	cmd.Flags().StringVar(&opts.scopeRef, "scope-ref", "", "Scope reference")
	cmd.Flags().StringVar(&opts.owner, "owner", "", "Owner pubkey")
	if includeTags {
		cmd.Flags().StringSliceVar(&opts.tags, "tag", nil, "Required tag with AND semantics (repeatable)")
	}
	if includeSearch {
		cmd.Flags().StringVar(&opts.search, "search", "", "Lexical key, title, body, and tag filter")
	}
	cmd.Flags().StringVar(&opts.recipient, "recipient", opts.recipient, "ContextVM server pubkey; defaults to MANIFEST_RECIPIENT")
	cmd.Flags().StringSliceVar(&opts.relays, "relay", nil, "Relay WebSocket URL (repeatable)")
	cmd.Flags().DurationVar(&opts.timeout, "response-timeout", opts.timeout, "Bound for publish and correlated response")
}

func addMemoryMutationIdentityFlags(cmd *cobra.Command, repoAddr, policy, policyEventID *string) {
	cmd.Flags().StringVar(repoAddr, "repo-addr", *repoAddr, "Repository coordinate; defaults to MANIFEST_REPO_ADDR")
	cmd.Flags().StringVar(policy, "policy", "", "Current repository policy coordinate")
	cmd.Flags().StringVar(policyEventID, "policy-event-id", "", "Current signed policy event ID")
}

func memoryQueryParams(opts memoryQueryOptions, extra map[string]any) map[string]any {
	params := map[string]any{"repo_addr": strings.TrimSpace(opts.repoAddr)}
	if opts.scope != "" {
		params["scope"] = strings.TrimSpace(opts.scope)
	}
	if opts.scopeRef != "" {
		params["scope_ref"] = strings.TrimSpace(opts.scopeRef)
	}
	if opts.owner != "" {
		params["owner"] = strings.ToLower(strings.TrimSpace(opts.owner))
	}
	if tags := sortedCLIValues(opts.tags); len(tags) > 0 {
		params["tags"] = tags
	}
	if opts.search != "" {
		params["search"] = strings.TrimSpace(opts.search)
	}
	for key, value := range extra {
		params[key] = value
	}
	return params
}

func sortedCLIValues(values []string) []string {
	values = cleanStrings(values)
	sort.Strings(values)
	return values
}

func decodeMemoryEnvelope(raw json.RawMessage, allowIncomplete bool) (memoryQueryEnvelope, error) {
	var envelope memoryQueryEnvelope
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return envelope, fmt.Errorf("decode memory query response: %w", err)
	}
	if envelope.Schema != "nostrig.memories.v1" {
		return envelope, fmt.Errorf("unexpected memory response schema %q", envelope.Schema)
	}
	if !allowIncomplete && (envelope.Completeness != indexstore.CompletenessComplete || envelope.MissingSeedProvenance) {
		return envelope, exitError(exitIncomplete, fmt.Errorf("memory query response is incomplete"))
	}
	return envelope, nil
}

func emitMemoryList(cmd *cobra.Command, raw json.RawMessage, envelope memoryQueryEnvelope) error {
	if agentJSON(cmd) {
		_, err := cmd.OutOrStdout().Write(append(raw, '\n'))
		return err
	}
	sort.Slice(envelope.Memories, func(i, j int) bool {
		left, right := envelope.Memories[i], envelope.Memories[j]
		if left.Snapshot.Scope != right.Snapshot.Scope {
			return left.Snapshot.Scope < right.Snapshot.Scope
		}
		if left.Snapshot.Key != right.Snapshot.Key {
			return left.Snapshot.Key < right.Snapshot.Key
		}
		return left.Key.MemoryID < right.Key.MemoryID
	})
	for _, record := range envelope.Memories {
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\t%s\t%s\n", record.Snapshot.Scope, record.Snapshot.Key, record.Key.MemoryID, record.Snapshot.Title); err != nil {
			return err
		}
	}
	if envelope.OmittedSealed > 0 {
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "(omitted %d sealed memorie(s))\n", envelope.OmittedSealed); err != nil {
			return err
		}
	}
	return nil
}

type signedRequestResult struct {
	requestID, publishedID, responseID, correlation string
	result                                          json.RawMessage
	remoteError                                     string
	remoteCode                                      int
	remoteData                                      json.RawMessage
	ambiguous                                       bool
}

func exchangeSignedAgentRequest(ctx context.Context, event *gonostr.Event, opts mutationOptions, signer nip34.Signer, wait bool) (signedRequestResult, error) {
	var result signedRequestResult
	if opts.timeout <= 0 {
		return result, exitError(exitUsage, fmt.Errorf("--response-timeout must be positive"))
	}
	relays := relaysWithEnv(opts.relays)
	if len(relays) == 0 {
		return result, exitError(exitUsage, fmt.Errorf("at least one --relay or NOSTR_RELAY is required"))
	}
	contextSigner, err := commandContextVMSigner(signer)
	if err != nil {
		return result, err
	}
	recipient, _ := nip34.TagFirst(event, "p")
	var request cascontextvm.Request
	if err := json.Unmarshal([]byte(event.Content), &request); err != nil {
		return result, err
	}
	outer, inner, err := cascontextvm.WrapEventNIP59(ctx, contextSigner, recipient, event, cascontextvm.StoredGiftWrap)
	if err != nil {
		return result, err
	}
	result.requestID, result.publishedID = inner.ID.Hex(), outer.ID.Hex()
	result.correlation = strings.Trim(strings.TrimSpace(string(request.ID)), "\"")
	var waiter *taskfabric.ContextVMResponseWaiter
	if wait {
		waiter, err = taskfabric.PrepareWrappedContextVMResponseWait(ctx, relays, (*gonostr.Event)(inner), recipient, opts.timeout, contextSigner)
		if err != nil {
			return result, err
		}
		defer waiter.Close()
	}
	accepted, err := casnostr.Publish(ctx, relays, *outer)
	if err != nil {
		result.ambiguous = accepted > 0
		return result, err
	}
	if accepted == 0 {
		return result, fmt.Errorf("no relay accepted ContextVM gift wrap")
	}
	if !wait {
		result.ambiguous = true
		return result, nil
	}
	response, err := waiter.Wait()
	if err != nil {
		result.ambiguous = true
		return result, err
	}
	if response.Event != nil {
		result.responseID = response.Event.ID.Hex()
	}
	if response.Result != nil {
		result.result = append(json.RawMessage(nil), (*response.Result)...)
	}
	result.remoteError, result.remoteCode = response.Error, response.ErrorCode
	result.remoteData = append(json.RawMessage(nil), response.ErrorData...)
	return result, nil
}

func runAgentQuery(cmd *cobra.Command, operation string, params map[string]any) (json.RawMessage, error) {
	repo := strings.TrimSpace(fmt.Sprint(params["repo_addr"]))
	if repo == "" {
		return nil, exitError(exitUsage, fmt.Errorf("--repo-addr is required"))
	}
	opts := defaultMutationOptions()
	if flag := cmd.Flags().Lookup("recipient"); flag != nil {
		opts.recipient, _ = cmd.Flags().GetString("recipient")
	}
	if flag := cmd.Flags().Lookup("relay"); flag != nil {
		opts.relays, _ = cmd.Flags().GetStringSlice("relay")
	}
	if flag := cmd.Flags().Lookup("response-timeout"); flag != nil {
		opts.timeout, _ = cmd.Flags().GetDuration("response-timeout")
	}
	event, err := buildAgentCommand(operation, opts, params)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), opts.timeout)
	defer cancel()
	signer, _, err := signerFromOptions(ctx, signingOptions{}, true)
	if err != nil {
		return nil, err
	}
	result, err := exchangeSignedAgentRequest(ctx, event, opts, signer, true)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, exitError(exitTimeout, err)
		}
		return nil, err
	}
	if result.remoteError != "" {
		code := exitRejected
		lower := strings.ToLower(result.remoteError)
		if result.remoteCode == taskfabric.ConflictErrorCode || strings.Contains(lower, "ambiguous") || strings.Contains(lower, "conflict") {
			code = exitConflict
		} else if strings.Contains(lower, "not found") {
			code = exitNotFound
		} else if strings.Contains(lower, "incomplete") || strings.Contains(lower, "unsupported sensitivity") {
			code = exitIncomplete
		}
		return nil, exitError(code, fmt.Errorf("remote query rejected: %s", result.remoteError))
	}
	if len(result.result) == 0 {
		return nil, fmt.Errorf("memory query response is missing result")
	}
	return result.result, nil
}

func runSignedMemoryCommand(cmd *cobra.Command, operation string, event, operationEvent *gonostr.Event,
	payload protocol.MemoryAppendPayload, opts mutationOptions, signer nip34.Signer) error {
	envelope := mutationEnvelope{Schema: "nostrig.memory-mutation.v1", Operation: operation, DryRun: opts.dryRun,
		SubmittedEvidenceIDs: []string{}, EvidenceIDs: []string{}}
	if opts.dryRun {
		envelope.Event = event
		envelope.Result, _ = json.Marshal(map[string]any{"memory_id": payload.MemoryID, "key": payload.Key, "current_operation_id": operationEvent.ID.Hex(), "operation_event": operationEvent})
		return writeJSON(cmd.OutOrStdout(), envelope)
	}
	if policy := opts.queuePolicy(); policy != cliapp.QueueNever {
		// The memory operation event is already signed above, so queueing stores
		// exactly the request that would have been published.
		return runQueuedMemoryCommand(cmd, operation, event, envelope, opts, policy)
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), opts.timeout)
	defer cancel()
	result, err := exchangeSignedAgentRequest(ctx, event, opts, signer, !opts.noWait)
	envelope.RequestEventID, envelope.PublishedEventID, envelope.ResponseEventID = result.requestID, result.publishedID, result.responseID
	envelope.CorrelationID, envelope.Ambiguous = result.correlation, result.ambiguous
	if err != nil {
		envelope.Error = err.Error()
		if agentJSON(cmd) {
			_ = writeJSON(cmd.OutOrStdout(), envelope)
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return exitError(exitTimeout, err)
		}
		return err
	}
	if !opts.noWait {
		envelope.Acknowledged = true
		envelope.Result = result.result
		envelope.Error, envelope.ErrorCode, envelope.ErrorData = result.remoteError, result.remoteCode, result.remoteData
		if envelope.Error == "" {
			if err := validateMemoryMutationACK(payload, operationEvent.ID.Hex(), envelope.Result); err != nil {
				envelope.Error = err.Error()
			}
		}
	}
	if agentJSON(cmd) {
		if err := writeJSON(cmd.OutOrStdout(), envelope); err != nil {
			return err
		}
	} else {
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\n", operation, envelope.RequestEventID); err != nil {
			return err
		}
	}
	if envelope.Error != "" {
		code := exitRejected
		lower := strings.ToLower(envelope.Error)
		if envelope.ErrorCode == taskfabric.ConflictErrorCode || strings.Contains(lower, "conflict") || strings.Contains(lower, "stale") {
			code = exitConflict
		} else if strings.Contains(lower, "not found") {
			code = exitNotFound
		}
		return exitError(code, fmt.Errorf("remote command rejected: %s", envelope.Error))
	}
	return nil
}

// runQueuedMemoryCommand holds a signed memory mutation locally.
//
// Memory writes carry their own signed operation event, so the queued request
// is complete: a later flush republishes it unchanged rather than re-signing a
// new operation with a new identity.
func runQueuedMemoryCommand(cmd *cobra.Command, operation string, event *gonostr.Event,
	envelope mutationEnvelope, opts mutationOptions, policy cliapp.QueuePolicy) error {

	workspace, err := queueContext()
	if err != nil {
		return err
	}
	result, runErr := cliapp.NewRuntime(cliapp.Dependencies{}).ExecuteOrQueueMutation(cmd.Context(),
		cliapp.MutationRequest{
			CLIOperation: operation, Recipient: opts.recipient, Relays: opts.relays,
			Timeout: opts.timeout, NoWait: opts.noWait,
		}, event, policy, workspace)
	if runErr != nil {
		return nativeMutationExit(runErr)
	}
	mutation := result.MutationResult
	envelope.RequestEventID, envelope.PublishedEventID = mutation.RequestEventID, mutation.PublishedEventID
	envelope.CorrelationID = mutation.CorrelationID
	envelope.Queued, envelope.QueueID, envelope.QueueState = mutation.Queued, mutation.QueueID, mutation.QueueState
	if agentJSON(cmd) {
		return writeJSON(cmd.OutOrStdout(), envelope)
	}
	_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\tqueued\t%s\n", operation, envelope.RequestEventID, envelope.QueueID)
	return err
}

func validateMemoryMutationACK(payload protocol.MemoryAppendPayload, operationID string, raw json.RawMessage) error {
	var result struct {
		MemoryID           string `json:"memory_id"`
		Key                string `json:"key"`
		CurrentOperationID string `json:"current_operation_id"`
		SnapshotEventID    string `json:"snapshot_event_id"`
		ProjectionDigest   string `json:"projection_digest"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &result) != nil {
		return fmt.Errorf("malformed memory ACK result")
	}
	if result.MemoryID != payload.MemoryID || result.Key != payload.Key || result.CurrentOperationID != operationID {
		return fmt.Errorf("memory ACK identity or current revision does not match submitted operation")
	}
	for name, value := range map[string]string{"current_operation_id": result.CurrentOperationID, "snapshot_event_id": result.SnapshotEventID, "projection_digest": result.ProjectionDigest} {
		if len(value) != 64 || value != strings.ToLower(value) {
			return fmt.Errorf("memory ACK is missing a valid %s", name)
		}
		if _, err := gonostr.IDFromHex(value); err != nil {
			return fmt.Errorf("memory ACK contains invalid %s: %w", name, err)
		}
	}
	return nil
}
