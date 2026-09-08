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

// PreparedMutation is one completely signed transport artifact set. Its byte
// slices are owned by the value and every accessor returns a defensive copy.
// It contains no signer secret and is safe to persist before publication.
type PreparedMutation struct {
	innerEventJSON    []byte
	giftWrapEventJSON []byte
	requestEventID    string
	publishedEventID  string
	recipient         string
	correlationID     string
}

func (p PreparedMutation) InnerEventJSON() []byte { return append([]byte(nil), p.innerEventJSON...) }
func (p PreparedMutation) GiftWrapEventJSON() []byte {
	return append([]byte(nil), p.giftWrapEventJSON...)
}
func (p PreparedMutation) RequestEventID() string   { return p.requestEventID }
func (p PreparedMutation) PublishedEventID() string { return p.publishedEventID }
func (p PreparedMutation) Recipient() string        { return p.recipient }
func (p PreparedMutation) CorrelationID() string    { return p.correlationID }
func (p PreparedMutation) InnerEvent() *gonostr.Event {
	var event gonostr.Event
	if json.Unmarshal(p.innerEventJSON, &event) != nil {
		return nil
	}
	return &event
}
func (p PreparedMutation) GiftWrapEvent() *gonostr.Event {
	var event gonostr.Event
	if json.Unmarshal(p.giftWrapEventJSON, &event) != nil {
		return nil
	}
	return &event
}

// RestorePreparedMutation reconstructs a persisted artifact set and verifies
// that the stored identifiers still match the exact signed event bytes.
func RestorePreparedMutation(innerJSON, giftWrapJSON []byte, requestEventID, publishedEventID, recipient, correlationID string) (PreparedMutation, error) {
	var inner, outer gonostr.Event
	if err := json.Unmarshal(innerJSON, &inner); err != nil {
		return PreparedMutation{}, fmt.Errorf("decode prepared inner event: %w", err)
	}
	if err := json.Unmarshal(giftWrapJSON, &outer); err != nil {
		return PreparedMutation{}, fmt.Errorf("decode prepared gift wrap event: %w", err)
	}
	if inner.ID.Hex() != strings.ToLower(strings.TrimSpace(requestEventID)) {
		return PreparedMutation{}, errors.New("prepared inner event ID does not match stored request ID")
	}
	if outer.ID.Hex() != strings.ToLower(strings.TrimSpace(publishedEventID)) {
		return PreparedMutation{}, errors.New("prepared gift wrap event ID does not match stored published ID")
	}
	if !inner.CheckID() || !outer.CheckID() || !casnostr.VerifyEvent((*casnostr.Event)(&outer)) {
		return PreparedMutation{}, errors.New("prepared artifact has an invalid NIP-01 identity or signature")
	}
	storedRecipient := strings.ToLower(strings.TrimSpace(recipient))
	actualRecipient, ok := nip34.TagFirst(&inner, "p")
	if !ok || strings.ToLower(strings.TrimSpace(actualRecipient)) != storedRecipient {
		return PreparedMutation{}, errors.New("prepared inner event recipient does not match stored recipient")
	}
	var request cascontextvm.Request
	if err := json.Unmarshal([]byte(inner.Content), &request); err != nil {
		return PreparedMutation{}, fmt.Errorf("decode prepared ContextVM request: %w", err)
	}
	storedCorrelation := strings.TrimSpace(correlationID)
	if strings.Trim(strings.TrimSpace(string(request.ID)), "\"") != storedCorrelation {
		return PreparedMutation{}, errors.New("prepared inner event correlation does not match stored correlation")
	}
	return PreparedMutation{
		innerEventJSON: append([]byte(nil), innerJSON...), giftWrapEventJSON: append([]byte(nil), giftWrapJSON...),
		requestEventID: inner.ID.Hex(), publishedEventID: outer.ID.Hex(),
		recipient: strings.ToLower(strings.TrimSpace(recipient)), correlationID: strings.TrimSpace(correlationID),
	}, nil
}

// PrepareSignedMutationTransport signs and NIP-59 wraps a request without
// opening relay subscriptions or publishing. The returned artifacts can be
// durably journaled before ExecutePreparedMutation is called.
func (r *Runtime) PrepareSignedMutationTransport(ctx context.Context, request MutationRequest, event *gonostr.Event, signer nip34.Signer) (PreparedMutation, error) {
	if event == nil {
		return PreparedMutation{}, Usage("request_event_required", errors.New("a built request event is required"))
	}
	if signer == nil {
		return PreparedMutation{}, Usage("signer_required", errors.New("a resolved signer is required"))
	}
	contextSigner, err := ContextVMSigner(signer)
	if err != nil {
		return PreparedMutation{}, err
	}
	recipient, ok := nip34.TagFirst(event, "p")
	if !ok || strings.TrimSpace(recipient) == "" {
		return PreparedMutation{}, Usage("recipient_required", errors.New("request event has no recipient"))
	}
	var contextRequest cascontextvm.Request
	if err := json.Unmarshal([]byte(event.Content), &contextRequest); err != nil {
		return PreparedMutation{}, err
	}
	outer, inner, err := wrapEventNIP59(ctx, contextSigner, recipient, event)
	if err != nil {
		return PreparedMutation{}, err
	}
	innerJSON, err := json.Marshal((*gonostr.Event)(inner))
	if err != nil {
		return PreparedMutation{}, fmt.Errorf("marshal prepared inner event: %w", err)
	}
	outerJSON, err := json.Marshal((*gonostr.Event)(outer))
	if err != nil {
		return PreparedMutation{}, fmt.Errorf("marshal prepared gift wrap event: %w", err)
	}
	return PreparedMutation{
		innerEventJSON: innerJSON, giftWrapEventJSON: outerJSON,
		requestEventID: inner.ID.Hex(), publishedEventID: outer.ID.Hex(),
		recipient:     strings.ToLower(strings.TrimSpace(recipient)),
		correlationID: strings.Trim(strings.TrimSpace(string(contextRequest.ID)), "\""),
	}, nil
}

var wrapEventNIP59 = func(ctx context.Context, signer casnostr.Signer, recipient string, event *gonostr.Event) (*casnostr.Event, *casnostr.Event, error) {
	return cascontextvm.WrapEventNIP59(ctx, signer, recipient, event, cascontextvm.StoredGiftWrap)
}

type preparedMutationWaiter interface {
	Wait() (*taskfabric.ContextVMResponse, error)
	Close()
}

var prepareMutationWaiter = func(ctx context.Context, relays []string, inner *gonostr.Event, recipient string, timeout time.Duration, signer casnostr.Signer) (preparedMutationWaiter, error) {
	return taskfabric.PrepareWrappedContextVMResponseWait(ctx, relays, inner, recipient, timeout, signer)
}
var publishPreparedMutation = casnostr.Publish

// ExecutePreparedMutation publishes a previously prepared artifact set. It
// always installs the correlated response waiter before publication and never
// signs or re-wraps the stored events.
func (r *Runtime) ExecutePreparedMutation(ctx context.Context, request MutationRequest, prepared PreparedMutation, signer nip34.Signer) (MutationResult, error) {
	result := MutationResult{
		Operation: request.CLIOperation, DryRun: request.DryRun,
		SubmittedEvidenceIDs: CleanStrings(request.EvidenceIDs), EvidenceIDs: []string{},
		RequestEventID: prepared.requestEventID, PublishedEventID: prepared.publishedEventID,
		CorrelationID: prepared.correlationID,
	}
	if signer == nil {
		return result, Usage("signer_required", errors.New("a resolved signer is required"))
	}
	innerJSON, outerJSON := prepared.InnerEventJSON(), prepared.GiftWrapEventJSON()
	verified, err := RestorePreparedMutation(innerJSON, outerJSON, prepared.requestEventID, prepared.publishedEventID, prepared.recipient, prepared.correlationID)
	if err != nil {
		return result, err
	}
	var inner, outer gonostr.Event
	if err := json.Unmarshal(verified.innerEventJSON, &inner); err != nil {
		return result, err
	}
	if err := json.Unmarshal(verified.giftWrapEventJSON, &outer); err != nil {
		return result, err
	}
	contextSigner, err := ContextVMSigner(signer)
	if err != nil {
		return result, err
	}
	relays := RelaysWithEnv(request.Relays)
	if len(relays) == 0 {
		return result, Usage("relay_required", errors.New("at least one relay is required"))
	}

	var waiter preparedMutationWaiter
	if !request.NoWait {
		waiter, err = prepareMutationWaiter(ctx, relays, &inner, verified.recipient, request.Timeout, contextSigner)
		if err != nil {
			return result, err
		}
		defer waiter.Close()
	}

	accepted, err := publishPreparedMutation(ctx, relays, outer)
	if err != nil {
		result.Ambiguous = accepted > 0
		result.Error = err.Error()
		return result, err
	}
	if accepted == 0 {
		result.Error = "no relay accepted ContextVM gift wrap"
		return result, errors.New(result.Error)
	}
	if request.NoWait {
		result.Ambiguous = true
		return result, nil
	}
	response, waitErr := waiter.Wait()
	if waitErr != nil {
		result.Ambiguous = true
		result.Error = waitErr.Error()
		if errors.Is(waitErr, context.DeadlineExceeded) || strings.Contains(strings.ToLower(waitErr.Error()), "deadline exceeded") {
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
		return result, RemoteRejection(result.Error, result.ErrorCode, result.ErrorData)
	}
	return result, nil
}
