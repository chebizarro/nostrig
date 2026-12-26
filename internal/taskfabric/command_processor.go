package taskfabric

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	gonostr "fiatjaf.com/nostr"
	cascadia "git.sharegap.net/cascadia/cascadia-go"
	cascontextvm "git.sharegap.net/cascadia/cascadia-go/contextvm"
	casnostr "git.sharegap.net/cascadia/cascadia-go/nostr"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
)

var errUnwrapTimeout = errors.New("command unwrap deadline exceeded")

const (
	requestIDConflictCode   = -32010
	replayExpiredCode       = -32011
	recentCommandDedupLimit = 4096
)

type commandProcessor struct {
	journal  *CommandJournal
	handler  *Handler
	executor *MutationExecutor
	// shadow runs mutations through preparation and strict V2/V3 equivalence for
	// observation, publishing nothing and mutating no authoritative state.
	shadow         bool
	signer         nip34.Signer
	contextSigner  casnostr.Signer
	relays         []string
	unwrap         serveUnwrapper
	wrap           serveWrapper
	publishWrapped serveWrappedPublisher
	publishPlain   func(context.Context, *gonostr.Event) error
	reportError    serveErrorReporter
	verify         serveVerifier
	now            func() time.Time
	phaseHook      func(CommandPhase)
	delivery       *responseDelivery
	timeout        time.Duration
	responseHook   func(*gonostr.Event)
	replayHook     func()
	processHook    func(*gonostr.Event, time.Duration)

	mu             sync.Mutex
	processed      map[string]struct{}
	processedOrder []string
}

func (p *commandProcessor) Process(ctx context.Context, source *gonostr.Event) error {
	return p.process(ctx, source, false)
}

func (p *commandProcessor) Replay(ctx context.Context, source *gonostr.Event) error {
	return p.process(ctx, source, true)
}

func (p *commandProcessor) process(ctx context.Context, source *gonostr.Event, replay bool) (processErr error) {
	started := time.Now()
	defer func() {
		if processErr == nil && source != nil && p.processHook != nil && p.delivery == nil {
			p.processHook(source, time.Since(started))
		}
	}()
	if source == nil {
		return nil
	}
	verify := p.verify
	if verify == nil {
		verify = func(event *gonostr.Event) bool { return casnostr.VerifyEvent((*casnostr.Event)(event)) }
	}
	if !verify(source) {
		p.report("verify", fmt.Errorf("invalid event id or signature"), source)
		return nil
	}
	command := source
	wrapped := isContextVMGiftWrap(source.Kind)
	if wrapped {
		unwrapCtx := ctx
		var cancel context.CancelFunc = func() {}
		if p.timeout > 0 {
			unwrapCtx, cancel = context.WithTimeout(ctx, p.timeout)
		}
		inner, err := p.unwrap(unwrapCtx, p.contextSigner, source)
		timeout := unwrapCtx.Err()
		cancel()
		if err != nil && (errors.Is(timeout, context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded)) {
			p.report("unwrap", errUnwrapTimeout, source)
			return errUnwrapTimeout
		}
		if err != nil {
			p.report("unwrap", err, source)
			return nil
		}
		command = inner
	}
	if err := validateIntentEvent(command, p.handler.Recipient, verify, wrapped); err != nil {
		p.report("validate_intent", err, command)
		return nil
	}
	// Serialize canonical mutation execution, not signer-dependent ingress
	// or response delivery. Signing that is part of a mutation's commit
	// protocol remains ordered with that mutation and has an RPC deadline.
	p.mu.Lock()
	defer p.mu.Unlock()
	if !replay && source != nil {
		if p.processed == nil {
			p.processed = make(map[string]struct{})
		}
		eventID := source.ID.Hex()
		if _, duplicate := p.processed[eventID]; duplicate {
			return nil
		}
		if len(p.processedOrder) >= recentCommandDedupLimit {
			delete(p.processed, p.processedOrder[0])
			copy(p.processedOrder, p.processedOrder[1:])
			p.processedOrder = p.processedOrder[:len(p.processedOrder)-1]
		}
		p.processed[eventID] = struct{}{}
		p.processedOrder = append(p.processedOrder, eventID)
		defer func() {
			if processErr != nil {
				delete(p.processed, eventID)
				p.processedOrder = p.processedOrder[:len(p.processedOrder)-1]
			}
		}()
	}
	return p.processCommand(ctx, source, command, wrapped)
}

func (p *commandProcessor) Resume(ctx context.Context, record *CommandRecord) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if record == nil {
		return nil
	}
	record = cloneCommandRecord(record)
	if record.Phase == CommandComplete {
		// Startup recovery of the complete-before-release window is cleanup-only.
		// The ACK was published before Complete; explicit command replay still
		// travels through runRecord and republishes the same cached response.
		return p.releaseCompletedBundle(record)
	}
	return p.runRecord(ctx, record)
}

func (p *commandProcessor) processCommand(ctx context.Context, source, command *gonostr.Event, wrapped bool) error {
	if transientPreparationMethod(command) {
		return p.processTransientCommand(ctx, command, wrapped)
	}
	now := p.timeNow()
	if p.journal == nil {
		record := &CommandRecord{EventID: command.ID.Hex(), SourceEventID: source.ID.Hex(), Source: cloneNostrEvent(*source), Command: cloneNostrEvent(*command), Wrapped: wrapped, Phase: CommandReceived, ReceivedAt: now, UpdatedAt: now}
		return p.runRecord(ctx, record)
	}
	record, created, err := p.journal.Begin(source, command, wrapped, now)
	if err != nil {
		var conflict *RequestIDConflictError
		switch {
		case errors.As(err, &conflict):
			p.report("request_id_conflict", err, command)
			return p.publishProtocolError(ctx, command, wrapped, requestIDConflictCode, "request id reused with different content")
		case errors.Is(err, ErrReplayExpired):
			p.report("replay_expired", err, command)
			return p.publishProtocolError(ctx, command, wrapped, replayExpiredCode, "command is outside the replay retention window")
		default:
			return fmt.Errorf("begin durable command: %w", err)
		}
	}
	if created {
		p.hook(CommandReceived)
	} else if p.replayHook != nil {
		p.replayHook()
	}
	return p.runRecord(ctx, record)
}

// processTransientCommand answers a plan-only method. Such a method is
// deliberately outside the journal: it prepares a signed plan and writes no
// canonical state, so there is nothing to recover and no durable effect to make
// idempotent. What must survive is the answer, because the caller is blocked on
// it, and a replayed plan command re-derives and republishes the same
// structured answer exactly as a cached durable response is republished.
//
// Every outcome therefore publishes a response. A failure the request is
// definitively responsible for is answered with the same structured ContextVM
// error every other method returns: publishing nothing made a rejection
// indistinguishable from a lost request, so the caller waited out its whole
// timeout and reported an ambiguous outcome whose documented remediation --
// retry -- could never have helped.
func (p *commandProcessor) processTransientCommand(ctx context.Context, command *gonostr.Event, wrapped bool) error {
	response, err := p.handler.HandleIntent(ctx, command, p.timeNow())
	if err != nil {
		p.report("handle_transient_intent", err, command)
		response, err = p.handler.responseForDispatchError(command, err, p.timeNow())
		if err != nil {
			// The command carries no decodable JSON-RPC envelope, so it has no
			// correlation identifier to answer on. Nothing can be published.
			p.report("transient_error_response", err, command)
			return nil
		}
	}
	if p.responseHook != nil {
		p.responseHook(response)
	}
	if p.delivery != nil {
		p.delivery.enqueue(&CommandRecord{Command: *command, Source: *command, Wrapped: wrapped, ResponseDraft: response})
		return nil
	}
	outbound, err := p.prepareResponse(ctx, wrapped, command, response)
	if err != nil {
		return err
	}
	// publishStored reports a publication failure before returning it. A plan
	// response that is silently dropped leaves the caller in exactly the
	// ambiguity this method exists to prevent, so it must reach the reporter.
	return p.publishStored(ctx, &CommandRecord{Wrapped: wrapped, Response: outbound})
}

func (p *commandProcessor) runRecord(ctx context.Context, record *CommandRecord) error {
	if record.Response != nil || record.ResponseDraft != nil {
		return p.deliver(ctx, record)
	}

	var response *gonostr.Event
	var err error
	if p.shadow && mutationMethod(&record.Command) {
		// Non-publishing shadow canary: prepare the full V3 bundle and assert
		// strict V2/V3 equivalence, but publish nothing and mutate no authoritative
		// state. A mismatch surfaces as the command's protocol error for an
		// operator to observe; V2 clients and reads are unaffected.
		response, err = p.handler.ShadowAcknowledge(ctx, &record.Command, p.timeNow())
		if err != nil {
			response, err = p.handler.responseForDispatchError(&record.Command, err, p.timeNow())
		}
	} else if p.executor != nil && p.journal != nil && mutationMethod(&record.Command) {
		var advanced *CommandRecord
		advanced, response, err = p.executor.Run(ctx, record)
		if advanced != nil {
			record = advanced
		}
		if err != nil && record.Phase == CommandReceived {
			response, err = p.handler.responseForDispatchError(&record.Command, err, p.timeNow())
		}
	} else {
		response, err = p.handler.HandleIntent(ctx, &record.Command, p.timeNow())
	}
	if err != nil {
		p.report("handle_intent", err, &record.Command)
		if record.Phase != CommandReceived {
			return err
		}
		return nil
	}
	if p.responseHook != nil {
		p.responseHook(response)
	}
	record.ResponseDraft = response
	if p.journal != nil {
		record, err = p.journal.saveResponseDraft(record.EventID, response, p.timeNow())
		if err != nil {
			return fmt.Errorf("cache durable response draft: %w", err)
		}
		p.hook(CommandResponsePending)
	}
	return p.deliver(ctx, record)
}

func (p *commandProcessor) deliver(ctx context.Context, record *CommandRecord) error {
	if p.delivery != nil {
		p.delivery.enqueue(record)
		return nil
	}
	return p.deliverResponse(ctx, record)
}

func (p *commandProcessor) deliverResponse(ctx context.Context, record *CommandRecord) error {
	if record.Response == nil {
		draft := cloneNostrEvent(*record.ResponseDraft)
		outbound, err := p.prepareResponse(ctx, record.Wrapped, &record.Command, &draft)
		if err != nil {
			return err
		}
		if p.journal != nil && record.EventID != "" {
			saved, err := p.journal.SaveResponse(record.EventID, outbound, draft.Content, p.timeNow())
			if err != nil {
				return fmt.Errorf("cache wrapped response: %w", err)
			}
			*record = *saved
		} else {
			record.Response = outbound
		}
	}
	if err := p.publishStored(ctx, record); err != nil {
		return err
	}
	if p.journal != nil && record.EventID != "" && record.Phase != CommandComplete {
		if _, err := p.journal.Complete(record.EventID, p.timeNow()); err != nil {
			return fmt.Errorf("complete durable command: %w", err)
		}
		record.Phase = CommandComplete
		p.hook(CommandComplete)
	}
	return p.releaseCompletedBundle(record)
}

func (p *commandProcessor) releaseCompletedBundle(record *CommandRecord) error {
	if p.executor == nil || p.journal == nil || record == nil {
		return nil
	}
	bundles := record.MutationBundles
	flags := record.BundleReleasedFlags
	if len(bundles) == 0 && record.MutationBundle != nil {
		bundles = []*MutationBundle{record.MutationBundle}
		flags = []bool{record.BundleReleased}
	}
	for i, bundle := range bundles {
		if bundle == nil || bundle.Unchanged || (i < len(flags) && flags[i]) {
			continue
		}
		if err := p.executor.Publisher.ReleaseBundle(bundle.BundleID); err != nil {
			return fmt.Errorf("release completed publication bundle %s: %w", bundle.BundleID, err)
		}
		if _, err := p.journal.MarkBundleReleasedAt(record.EventID, i, p.timeNow()); err != nil {
			return fmt.Errorf("record completed publication bundle release %s: %w", bundle.BundleID, err)
		}
	}
	return nil
}

func transientPreparationMethod(command *gonostr.Event) bool {
	if command == nil {
		return false
	}
	var request cascontextvm.Request
	if json.Unmarshal([]byte(command.Content), &request) != nil {
		return false
	}
	descriptor, ok := methodDescriptor(request.Method)
	return ok && (descriptor.Handler == handleBeadsImport || descriptor.Handler == handleBeadsRevert) && descriptor.Mutation == MutationNone
}

func mutationMethod(command *gonostr.Event) bool {
	if command == nil {
		return false
	}
	var request cascontextvm.Request
	if json.Unmarshal([]byte(command.Content), &request) != nil {
		return false
	}
	descriptor, ok := methodDescriptor(request.Method)
	return ok && descriptor.Mutation != MutationNone
}

func (p *commandProcessor) prepareResponse(ctx context.Context, wrapped bool, command, response *gonostr.Event) (*gonostr.Event, error) {
	if p.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, p.timeout)
		defer cancel()
	}
	if wrapped {
		outer, err := p.wrap(ctx, p.contextSigner, command.PubKey.Hex(), response)
		if err != nil {
			p.report("wrap_response", err, command)
			return nil, fmt.Errorf("wrap ContextVM response: %w", err)
		}
		return outer, nil
	}
	if err := p.signer.SignEvent(ctx, response); err != nil {
		p.report("sign_response", err, response)
		return nil, fmt.Errorf("sign ContextVM response: %w", err)
	}
	return response, nil
}

func (p *commandProcessor) publishStored(ctx context.Context, record *CommandRecord) error {
	if p.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, p.timeout)
		defer cancel()
	}
	if record == nil || record.Response == nil {
		return fmt.Errorf("cached response is missing")
	}
	if record.Wrapped {
		if err := p.publishWrapped(ctx, p.relays, record.Response); err != nil {
			p.report("publish_wrapped_response", err, record.Response)
			return fmt.Errorf("publish wrapped ContextVM response: %w", err)
		}
		return nil
	}
	if err := p.publishPlain(ctx, record.Response); err != nil {
		p.report("publish_response", err, record.Response)
		return fmt.Errorf("publish ContextVM response: %w", err)
	}
	return nil
}

func (p *commandProcessor) publishProtocolError(ctx context.Context, command *gonostr.Event, wrapped bool, code int, message string) error {
	var request cascontextvm.Request
	if err := json.Unmarshal([]byte(command.Content), &request); err != nil {
		return nil
	}
	body := cascontextvm.NewErrorResponse(request.ID, code, message)
	response, err := newContextVMResponseEvent(command, request, body, p.timeNow())
	if err != nil {
		return err
	}
	if p.delivery != nil {
		p.delivery.enqueue(&CommandRecord{Command: *command, Source: *command, Wrapped: wrapped, ResponseDraft: response})
		return nil
	}
	outbound, err := p.prepareResponse(ctx, wrapped, command, response)
	if err != nil {
		return err
	}
	record := &CommandRecord{Wrapped: wrapped, Response: outbound}
	return p.publishStored(ctx, record)
}

func (p *commandProcessor) report(stage string, err error, event *gonostr.Event) {
	if p.reportError != nil {
		p.reportError(stage, err, event)
	}
}

func (p *commandProcessor) timeNow() time.Time {
	if p.now != nil {
		return p.now().UTC()
	}
	return time.Now().UTC()
}

func (p *commandProcessor) hook(phase CommandPhase) {
	if p.phaseHook != nil {
		p.phaseHook(phase)
	}
}

func repairPendingCommands(ctx context.Context, processor *commandProcessor, journal *CommandJournal) error {
	if journal == nil {
		return nil
	}
	pending, err := journal.Pending()
	if err != nil {
		return err
	}
	for _, record := range pending {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := processor.Resume(ctx, record); err != nil {
			return err
		}
		if err := journal.AdvanceCursor(&record.Source); err != nil {
			return err
		}
	}
	return nil
}

func processCommandBackfill(ctx context.Context, processor *commandProcessor, journal *CommandJournal, events []*gonostr.Event) error {
	if journal == nil {
		return nil
	}
	cursor, err := journal.Cursor()
	if err != nil {
		return err
	}
	return processCommandBackfillAfter(ctx, processor, journal, cursor, events)
}

// processGiftWrapBackfill admits recovered stored commands by identity.
//
// A gift wrap's created_at is randomized into the past, so it is neither an
// ordering nor a statement about which commands have been handled. Selecting by
// a high-water mark over it -- as this once did, with the same cursor that
// bounds the scan -- silently skipped every wrap stamped before an
// already-processed one, which is roughly half of all pending commands. The
// journal already knows exactly which transport events it has admitted, so that
// is what decides.
//
// The order the survivors are replayed in is deterministic but is not claimed
// to be the order they were published: the protocol offers no such order for
// wrapped commands, and none is needed, because every mutation is admitted or
// refused against its own base revision.
func processGiftWrapBackfill(ctx context.Context, processor *commandProcessor, journal *CommandJournal, events []*gonostr.Event) error {
	if journal == nil {
		return nil
	}
	recorded, err := journal.RecordedSourceEventIDs()
	if err != nil {
		return err
	}
	giftWraps := make([]*gonostr.Event, 0, len(events))
	for _, event := range events {
		if event != nil && event.Kind == gonostr.Kind(cascadia.NIP59_GIFT_WRAP) {
			giftWraps = append(giftWraps, event)
		}
	}
	return processCommandBackfillWhere(ctx, processor, journal, giftWraps, func(event *gonostr.Event) bool {
		_, known := recorded[event.ID.Hex()]
		return !known
	})
}

// processCommandBackfillAfter admits recovered commands newer than a cursor. It
// serves the plaintext intent transport, whose created_at is the caller's own
// clock and therefore is an ordering.
func processCommandBackfillAfter(ctx context.Context, processor *commandProcessor, journal *CommandJournal, cursor CommandCursor, events []*gonostr.Event) error {
	return processCommandBackfillWhere(ctx, processor, journal, events, func(event *gonostr.Event) bool {
		if !cursor.Before(event) {
			return false
		}
		cursor = CommandCursor{CreatedAt: event.CreatedAt, EventID: event.ID.Hex()}
		return true
	})
}

func processCommandBackfillWhere(ctx context.Context, processor *commandProcessor, journal *CommandJournal,
	events []*gonostr.Event, admit func(*gonostr.Event) bool) error {
	ordered := make([]*gonostr.Event, 0, len(events))
	for _, event := range events {
		if event != nil {
			ordered = append(ordered, event)
		}
	}
	sort.Slice(ordered, func(i, k int) bool {
		if ordered[i].CreatedAt != ordered[k].CreatedAt {
			return ordered[i].CreatedAt < ordered[k].CreatedAt
		}
		return ordered[i].ID.Hex() < ordered[k].ID.Hex()
	})
	for _, event := range ordered {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !admit(event) {
			continue
		}
		if err := processor.Replay(ctx, event); err != nil {
			return err
		}
		if err := journal.AdvanceCursor(event); err != nil {
			return err
		}
	}
	return nil
}
