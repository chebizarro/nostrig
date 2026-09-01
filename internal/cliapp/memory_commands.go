package cliapp

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// ExecuteQuery performs a signed ContextVM read and returns its result payload.
//
// Authorized reads are signed requests, not index reads: the coordinator
// decides what the caller may see. Both binaries use this one path so a
// compatibility caller cannot read anything the native command could not.
func (r *Runtime) ExecuteQuery(ctx context.Context, request MutationRequest) (json.RawMessage, MutationResult, error) {
	request.DryRun = false
	request.NoWait = false
	result, err := r.ExecuteMutation(ctx, request)
	if err != nil {
		return nil, result, err
	}
	if len(result.Result) == 0 {
		return nil, result, Outcome(ErrorInternal, "query_result_missing", "",
			fmt.Errorf("%s response is missing result", request.CLIOperation))
	}
	return result.Result, result, nil
}

// MemoryQuery is the shared read surface for durable memories.
type MemoryQuery struct {
	Repository string
	Keys       []string
	Tags       []string
	Search     string
	Limit      int
	Budget     int
	Scope      string
	ScopeRef   string
	Owner      string
}

// Params renders the shared memory query parameters.
func (q MemoryQuery) Params(extra map[string]any) (map[string]any, error) {
	repository := strings.TrimSpace(q.Repository)
	if repository == "" {
		return nil, Usage("repository_required", fmt.Errorf("--repo-addr or MANIFEST_REPO_ADDR is required"))
	}
	params := map[string]any{"repo_addr": repository}
	if keys := sortedValues(q.Keys); len(keys) > 0 {
		params["keys"] = keys
	}
	if tags := sortedValues(q.Tags); len(tags) > 0 {
		params["tags"] = tags
	}
	if search := strings.TrimSpace(q.Search); search != "" {
		params["search"] = search
	}
	if q.Limit > 0 {
		params["limit"] = q.Limit
	}
	if q.Budget > 0 {
		params["budget_tokens"] = q.Budget
	}
	if scope := strings.TrimSpace(q.Scope); scope != "" {
		params["scope"] = strings.ToLower(scope)
	}
	if scopeRef := strings.TrimSpace(q.ScopeRef); scopeRef != "" {
		params["scope_ref"] = scopeRef
	}
	if owner := strings.TrimSpace(q.Owner); owner != "" {
		params["owner"] = strings.ToLower(owner)
	}
	for key, value := range extra {
		params[key] = value
	}
	return params, nil
}

// MemoryAppendRequest is the shared input for a signed memory append.
type MemoryAppendRequest struct {
	Repository     string
	Policy         string
	PolicyEventID  string
	Key            string
	Title          string
	Body           string
	Scope          string
	ScopeRef       string
	Owner          string
	Tags           []string
	SourceTaskIDs  []string
	SourceEventIDs []string
	Sensitivity    string
	ExpiresAt      string
}

// BuildMemoryAppendPayload constructs and identity-stamps one memory append.
//
// The memory key and ID are derived from the payload's own content when the
// caller does not supply a key, so the same remembered fact converges on the
// same identity instead of accumulating near-duplicates.
func BuildMemoryAppendPayload(request MemoryAppendRequest, signerPubkey string) (protocol.MemoryAppendPayload, error) {
	repository := strings.TrimSpace(request.Repository)
	if repository == "" {
		return protocol.MemoryAppendPayload{}, Usage("repository_required",
			fmt.Errorf("--repo-addr or MANIFEST_REPO_ADDR is required"))
	}
	if strings.TrimSpace(request.Body) == "" {
		return protocol.MemoryAppendPayload{}, Usage("memory_body_required",
			fmt.Errorf("memory body must not be empty"))
	}
	owner := strings.ToLower(strings.TrimSpace(request.Owner))
	if owner == "" {
		owner = strings.ToLower(strings.TrimSpace(signerPubkey))
	}

	scopeText := strings.ToLower(strings.TrimSpace(request.Scope))
	if scopeText == "" {
		scopeText = string(protocol.MemoryScopeRepository)
	}
	scope := protocol.MemoryScope(scopeText)
	scopeRef := strings.TrimSpace(request.ScopeRef)
	switch scope {
	case protocol.MemoryScopePersonal:
		scopeRef = ""
	case protocol.MemoryScopeAgent, protocol.MemoryScopeTeam:
		if scopeRef == "" {
			return protocol.MemoryAppendPayload{}, Usage("scope_ref_required",
				fmt.Errorf("scope %q requires an explicit scope reference", scopeText))
		}
	case protocol.MemoryScopeRepository:
		scopeRef = repository
	default:
		return protocol.MemoryAppendPayload{}, Usage("scope_invalid",
			fmt.Errorf("invalid memory scope %q", request.Scope))
	}

	tags := sortedValues(request.Tags)
	tasks := sortedValues(request.SourceTaskIDs)
	events := sortedValues(request.SourceEventIDs)
	payload := protocol.MemoryAppendPayload{
		Schema: protocol.SchemaMemoryAppendV1, Action: protocol.MemoryActionRemember,
		Key: strings.TrimSpace(request.Key), Scope: scope, ScopeRef: scopeRef, Owner: owner,
		Title: request.Title, Body: request.Body, Tags: tags,
		SourceTaskIDs: tasks, SourceEventIDs: events,
		Sensitivity: protocol.MemorySensitivity(strings.ToLower(strings.TrimSpace(request.Sensitivity))),
	}
	if expires := strings.TrimSpace(request.ExpiresAt); expires != "" {
		parsed, err := time.Parse(time.RFC3339, expires)
		if err != nil {
			return protocol.MemoryAppendPayload{}, Usage("expires_invalid",
				fmt.Errorf("invalid --expires-at: %w", err))
		}
		seconds := parsed.Unix()
		payload.ExpiresAt = &seconds
	}

	var err error
	if payload.Key == "" {
		payload.Key, err = protocol.GenerateMemoryKey(protocol.MemoryIdentitySeed{
			Repository: repository, Scope: scope, ScopeRef: scopeRef, Owner: owner,
			Title: payload.Title, Body: payload.Body, Tags: tags,
			SourceTaskIDs: tasks, SourceEventIDs: events,
		})
	} else {
		payload.Key, err = protocol.NormalizeMemoryKey(payload.Key)
	}
	if err != nil {
		return protocol.MemoryAppendPayload{}, Usage("memory_key_invalid", err)
	}
	if payload.MemoryID, err = protocol.MemoryID(repository, payload); err != nil {
		return protocol.MemoryAppendPayload{}, Usage("memory_id_invalid", err)
	}
	return payload, nil
}

// BuildMemoryOperationEvent builds the caller-signed memory operation event that
// travels inside the ContextVM command.
func BuildMemoryOperationEvent(ctx context.Context, signer nip34.Signer, repository, policy, policyEventID string,
	parents []string, payload protocol.MemoryAppendPayload, importMetadata *protocol.ImportMetadata,
	now time.Time) (*gonostr.Event, error) {

	if strings.TrimSpace(policy) == "" || strings.TrimSpace(policyEventID) == "" {
		return nil, Usage("policy_required",
			fmt.Errorf("--policy and --policy-event-id are required for memory mutations"))
	}
	value, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	operation := protocol.Operation{
		Schema: protocol.SchemaOperationV1, Domain: protocol.DomainMemory, Op: protocol.OpMemoryAppend,
		Repository: repository, Policy: policy, PolicyEventID: policyEventID,
		Parents: sortedValues(parents), Value: value, Import: importMetadata,
	}
	event, err := nip34.BuildManifestOperationEvent(operation, now)
	if err != nil {
		return nil, Usage("memory_operation_invalid", err)
	}
	// A nil signer builds the operation without signing it. That is what a dry
	// run needs: the request shape is fully determined by the payload and the
	// declared owner, so it can be rendered offline. The unsigned event is never
	// published -- ExecuteSignedMutation returns before the transport when
	// DryRun is set.
	if signer == nil {
		return event, nil
	}
	if err := signer.SignEvent(ctx, event); err != nil {
		return nil, err
	}
	return event, nil
}

func sortedValues(values []string) []string {
	out := CleanStrings(values)
	sort.Strings(out)
	return out
}
