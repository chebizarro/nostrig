package cliapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
	cascontextvm "git.sharegap.net/cascadia/cascadia-go/contextvm"
	casnostr "git.sharegap.net/cascadia/cascadia-go/nostr"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/taskfabric"
)

// MutationRequest is one caller-signed coordinated mutation.
//
// CLIOperation is a stable operation label, never a method name: it is resolved
// through the unified taskfabric registry so a compatibility caller cannot
// address a method the native CLI does not expose.
type MutationRequest struct {
	CLIOperation string
	Params       map[string]any
	Recipient    string
	Relays       []string
	Timeout      time.Duration
	DryRun       bool
	NoWait       bool
	EvidenceIDs  []string
	Signer       SignerOptions
	Now          func() time.Time
}

// MutationResult is the complete outcome of one attempted mutation. It is
// populated as far as the attempt progressed, so a caller can always render
// what is known even when the returned error is non-nil.
type MutationResult struct {
	Operation            string
	DryRun               bool
	Event                *gonostr.Event
	RequestEventID       string
	PublishedEventID     string
	CorrelationID        string
	ResponseEventID      string
	Acknowledged         bool
	Ambiguous            bool
	Result               json.RawMessage
	Error                string
	ErrorCode            int
	ErrorData            json.RawMessage
	SubmittedEvidenceIDs []string
	EvidenceIDs          []string
	// Queued reports that the mutation was durably accepted locally instead of
	// published. QueueID and QueueState are set only in that case.
	Queued     bool
	QueueID    string
	QueueState string
}

// BuildMutationCommand resolves the CLI operation through the method registry
// and builds the signed ContextVM request event.
func BuildMutationCommand(operation, recipient string, params map[string]any, now time.Time) (*gonostr.Event, error) {
	recipient = strings.ToLower(strings.TrimSpace(recipient))
	if recipient == "" {
		return nil, Usage("recipient_required", fmt.Errorf("--recipient or MANIFEST_RECIPIENT is required"))
	}
	pubkey, err := gonostr.PubKeyFromHex(recipient)
	if err != nil {
		return nil, Usage("recipient_invalid", fmt.Errorf("invalid ContextVM recipient pubkey: %w", err))
	}
	method, ok := taskfabric.MethodNameForCLIOperation(operation)
	if !ok {
		return nil, Usage("unknown_operation", fmt.Errorf("unknown CLI operation %q", operation))
	}
	return nip34.BuildContextVMCommand(method, pubkey.Hex(), params, now)
}

// ExecuteMutation performs the shared mutation transport: build, NIP-59 wrap,
// prepare the response waiter, publish, and interpret the acknowledgement.
//
// It renders nothing. Each binary owns its own envelope and exit table, but
// both traverse exactly this path, so mutation semantics, correlation, and
// ambiguity accounting can never diverge between them.
//
// The returned result is always populated as far as the attempt progressed:
// callers must render it before propagating the error, because a timeout after
// relay acceptance is ambiguous and the request IDs are the only way for an
// operator to reconcile it.
func (r *Runtime) ExecuteMutation(ctx context.Context, request MutationRequest) (MutationResult, error) {
	now := request.Now
	if now == nil {
		now = func() time.Time { return r.Now() }
	}
	result := MutationResult{
		Operation: request.CLIOperation, DryRun: request.DryRun,
		SubmittedEvidenceIDs: CleanStrings(request.EvidenceIDs), EvidenceIDs: []string{},
	}

	event, err := BuildMutationCommand(request.CLIOperation, request.Recipient, request.Params, now().UTC())
	if err != nil {
		return result, err
	}
	return r.ExecuteSignedMutation(ctx, request, event)
}

// ExecuteSignedMutation runs the transport for a request event the caller
// already built. Callers that need the event before publication — a dry run
// that prints the exact request shape, for example — build it once and submit
// it here, so the published bytes are the same ones that were inspected.
func (r *Runtime) ExecuteSignedMutation(ctx context.Context, request MutationRequest, event *gonostr.Event) (MutationResult, error) {
	result := MutationResult{
		Operation: request.CLIOperation, DryRun: request.DryRun,
		SubmittedEvidenceIDs: CleanStrings(request.EvidenceIDs), EvidenceIDs: []string{},
	}
	if event == nil {
		return result, Usage("request_event_required", fmt.Errorf("a built request event is required"))
	}
	if request.DryRun {
		// A dry run never contacts a relay and never needs a signer, so the
		// caller can inspect the exact request shape offline.
		result.Event = event
		return result, nil
	}
	if request.Timeout <= 0 {
		return result, Usage("timeout_invalid", fmt.Errorf("--response-timeout must be positive"))
	}
	relays := RelaysWithEnv(request.Relays)
	if len(relays) == 0 {
		return result, Usage("relay_required", fmt.Errorf("at least one --relay or NOSTR_RELAY is required"))
	}

	bounded, cancel := context.WithTimeout(ctx, request.Timeout)
	defer cancel()

	signer, _, err := ResolveSigner(bounded, request.Signer, true)
	if err != nil {
		return result, err
	}
	contextSigner, err := ContextVMSigner(signer)
	if err != nil {
		return result, err
	}
	return r.publishMutation(bounded, request, event, contextSigner, relays, result)
}

// ExecuteMutationWithResolvedSigner runs the identical transport for a signer
// the caller has already selected and proven.
//
// It exists because a service that brokers signing must decide which identity
// may act before it acts: the broker checks that the signer's own key resolves,
// through an exact grant, to the authenticated principal, and then this entry
// point performs the same wrap, waiter-before-publish, acknowledgement, and
// ambiguity accounting every other mutation does. Letting it resolve a second
// signer from the environment would discard that decision and sign with
// whatever identity the process happens to hold, which is precisely the global
// service key this design refuses to have.
func (r *Runtime) ExecuteMutationWithResolvedSigner(ctx context.Context, request MutationRequest, event *gonostr.Event, signer nip34.Signer) (MutationResult, error) {
	result := MutationResult{
		Operation: request.CLIOperation, DryRun: request.DryRun,
		SubmittedEvidenceIDs: CleanStrings(request.EvidenceIDs), EvidenceIDs: []string{},
	}
	if event == nil {
		return result, Usage("request_event_required", fmt.Errorf("a built request event is required"))
	}
	if signer == nil {
		return result, Usage("signer_required", fmt.Errorf("a resolved signer is required"))
	}
	if request.DryRun {
		result.Event = event
		return result, nil
	}
	if request.Timeout <= 0 {
		return result, Usage("timeout_invalid", fmt.Errorf("a positive response timeout is required"))
	}
	relays := RelaysWithEnv(request.Relays)
	if len(relays) == 0 {
		return result, Usage("relay_required", fmt.Errorf("at least one relay is required"))
	}
	contextSigner, err := ContextVMSigner(signer)
	if err != nil {
		return result, err
	}
	bounded, cancel := context.WithTimeout(ctx, request.Timeout)
	defer cancel()
	return r.publishMutation(bounded, request, event, contextSigner, relays, result)
}

func (r *Runtime) publishMutation(ctx context.Context, request MutationRequest, event *gonostr.Event,
	contextSigner casnostr.Signer, relays []string, result MutationResult) (MutationResult, error) {

	recipient, _ := nip34.TagFirst(event, "p")
	var contextRequest cascontextvm.Request
	if err := json.Unmarshal([]byte(event.Content), &contextRequest); err != nil {
		return result, err
	}
	outer, inner, err := cascontextvm.WrapEventNIP59(ctx, contextSigner, recipient, event, cascontextvm.StoredGiftWrap)
	if err != nil {
		return result, err
	}
	result.RequestEventID = inner.ID.Hex()
	result.PublishedEventID = outer.ID.Hex()
	result.CorrelationID = strings.Trim(strings.TrimSpace(string(contextRequest.ID)), "\"")

	// The waiter is prepared before publication so an acknowledgement that
	// arrives immediately cannot be missed.
	var waiter *taskfabric.ContextVMResponseWaiter
	if !request.NoWait {
		waiter, err = taskfabric.PrepareWrappedContextVMResponseWait(
			ctx, relays, (*gonostr.Event)(inner), recipient, request.Timeout, contextSigner)
		if err != nil {
			return result, err
		}
		defer waiter.Close()
	}

	accepted, err := casnostr.Publish(ctx, relays, *outer)
	if err != nil {
		// A partial publish is ambiguous: some relay may already hold the
		// command, so the shell must not claim the mutation failed.
		result.Ambiguous = accepted > 0
		result.Error = err.Error()
		return result, err
	}
	if accepted == 0 {
		result.Error = "no relay accepted ContextVM gift wrap"
		return result, errors.New("no relay accepted ContextVM gift wrap")
	}
	if request.NoWait {
		// Fire-and-forget is ambiguous by construction.
		result.Ambiguous = true
		return result, nil
	}

	response, waitErr := waiter.Wait()
	if waitErr != nil {
		result.Ambiguous = true
		result.Error = waitErr.Error()
		if errors.Is(waitErr, context.DeadlineExceeded) ||
			strings.Contains(strings.ToLower(waitErr.Error()), "deadline exceeded") {
			return result, Timeout("mutation_timeout", waitErr)
		}
		return result, waitErr
	}

	result.Acknowledged = true
	if response.Event != nil {
		result.ResponseEventID = response.Event.ID.Hex()
	}
	if response.Result != nil {
		result.Result = append(json.RawMessage(nil), (*response.Result)...)
		result.EvidenceIDs = MergeStrings(result.EvidenceIDs, EvidenceIDsFromResult(result.Result))
	}
	if response.Error != "" {
		result.Error, result.ErrorCode = response.Error, response.ErrorCode
		result.ErrorData = append(json.RawMessage(nil), response.ErrorData...)
	} else if err := ValidateMutationACK(request.CLIOperation, result.Result); err != nil {
		result.Error = err.Error()
	}
	if result.Error != "" {
		return result, RemoteRejection(result.Error, result.ErrorCode)
	}
	return result, nil
}

// RemoteRejection classifies an authoritative remote refusal.
//
// The classification is deliberately conservative: a conflict, a missing task,
// and incomplete evidence are distinguishable outcomes an agent can act on,
// while anything else is an authoritative policy rejection rather than a local
// failure.
func RemoteRejection(message string, code int) error {
	lower := strings.ToLower(message)
	kind := ErrorRejected
	switch {
	case code == taskfabric.ConflictErrorCode,
		strings.Contains(lower, "conflict"),
		strings.Contains(lower, "stale"),
		strings.Contains(lower, "already_claimed"):
		kind = ErrorConflict
	case strings.Contains(lower, "not found"):
		kind = ErrorNotFound
	case strings.Contains(lower, "incomplete"):
		kind = ErrorIncomplete
	}
	remediation := "review the authoritative rejection reported by the coordinator"
	if kind == ErrorConflict {
		remediation = "refresh the task and retry against its current revision"
	}
	return Outcome(kind, "remote_rejected", remediation,
		fmt.Errorf("remote command rejected: %s", message))
}

// ValidateMutationACK enforces that an acknowledged mutation actually carried
// the acknowledgement payload its operation promises.
func ValidateMutationACK(operation string, raw json.RawMessage) error {
	return validateMutationACKPayload(operation, raw)
}

// EvidenceIDsFromResult extracts evidence identifiers from an ACK payload.
func EvidenceIDsFromResult(raw json.RawMessage) []string {
	return evidenceIDsFromACK(raw)
}

// MergeStrings concatenates two lists, trimming and deduplicating.
func MergeStrings(left, right []string) []string {
	return CleanStrings(append(append([]string(nil), left...), right...))
}
