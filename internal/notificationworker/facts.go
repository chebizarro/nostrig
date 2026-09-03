// Package notificationworker derives notifications from indexed source events
// and delivers them privately.
//
// The worker owns no semantics. Every decision about who should be told what is
// made by internal/notification, which is pure and which a relay-direct client
// runs identically; everything here is about finding the facts that evaluator
// needs, in a deterministic order, and getting the result onto a relay for
// somebody who was not online to derive it themselves.
//
// That division is the whole point of the design. If the worker decided
// anything, an inbox would mean "what the server told you" rather than "what
// the signed events imply", and the two could differ without either being
// wrong.
package notificationworker

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/notification"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// ReadAuthority answers whether one principal may read one source, at the
// source's own instant and now.
//
// It is an interface with no default. A worker with no authority fails closed
// and derives nothing: guessing that everybody can read everything would notify
// people about work they were never allowed to see, and guessing the opposite
// would silently notify nobody.
type ReadAuthority interface {
	ResolveRecipientRead(context.Context, ReadAuthorityRequest) (ReadAuthorityDecision, error)
}

// ReadAuthorityRequest asks about one principal and one source scope.
type ReadAuthorityRequest struct {
	Repository string
	Principal  string
	// Team is the source's own team, or empty for a repository-scoped source.
	Team string
	// SourceCreatedAt is the instant the source was signed. Authority is asked
	// about twice -- then and now -- because they answer different questions:
	// whether this person should ever have been told, and whether they should
	// still be told today.
	SourceCreatedAt int64
	Now             int64
}

// ReadAuthorityDecision is the fail-closed answer.
type ReadAuthorityDecision struct {
	AtSource notification.Visibility
	Current  notification.Visibility
	// Revision is the digest of the authorization state both decisions were
	// made against. It is pinned into the rule revision, so a notification
	// derived under stale grants is visibly a different statement.
	Revision string
}

// FactRepository supplies everything one derivation reads.
type FactRepository interface {
	// BuildEvaluationInput assembles the complete question for one source.
	BuildEvaluationInput(ctx context.Context, request FactRequest) (notification.EvaluationInput, error)
}

// FactRequest names one source event at one generation.
type FactRequest struct {
	Repository  string
	Generation  string
	Source      indexstore.NotificationSourceRecord
	Policy      notification.PolicyPin
	EvaluatedAt int64
}

// IndexFactRepository builds evaluation inputs from one local index.
type IndexFactRepository struct {
	Store     indexstore.Store
	Authority ReadAuthority
	// Roots resolves a raw signing key to its root principal. A person acting
	// from a delegated device is still themselves, and self-suppression
	// compares roots; without this a phone would notify its owner.
	Roots RootResolver
}

// RootResolver maps a signing key onto the principal it acts for.
type RootResolver interface {
	ResolveRoot(ctx context.Context, repository, signer string) (string, error)
}

// SelfRootResolver treats every key as its own root. It is correct for a
// deployment with no delegated device keys and wrong for one that has them, so
// it is named for what it assumes rather than offered as a default.
type SelfRootResolver struct{}

func (SelfRootResolver) ResolveRoot(_ context.Context, _, signer string) (string, error) {
	return signer, nil
}

// BuildEvaluationInput assembles one complete derivation question.
//
// Every fact here is read from one snapshot of one generation. Mixing two would
// produce an answer that was never true at any instant, which is the same
// reason a saved-view evaluation pins its generation.
func (r IndexFactRepository) BuildEvaluationInput(ctx context.Context, request FactRequest) (notification.EvaluationInput, error) {
	if r.Store == nil {
		return notification.EvaluationInput{}, fmt.Errorf("notification fact repository has no index")
	}
	if r.Authority == nil {
		return notification.EvaluationInput{}, fmt.Errorf("notification fact repository has no read authority")
	}
	roots := r.Roots
	if roots == nil {
		return notification.EvaluationInput{}, fmt.Errorf("notification fact repository has no root resolver")
	}

	source := request.Source
	actorRoot, err := roots.ResolveRoot(ctx, request.Repository, source.Actor)
	if err != nil {
		return notification.EvaluationInput{}, err
	}

	input := notification.EvaluationInput{
		Repository: request.Repository, Policy: request.Policy, EvaluatedAt: request.EvaluatedAt,
		Source: notification.SourceEvent{
			Type: source.SourceType, EventID: source.EventID, CreatedAt: source.CreatedAt,
			Signer: source.Actor, ActorRoot: actorRoot, Team: source.Team,
		},
	}

	var audit []indexstore.TaskAuditInput
	var preferences []indexstore.NotificationPreferencesRecord
	var raw indexstore.ValidEventRecord
	var rawFound bool
	if err := r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		audit, e = tx.ListTaskAuditInputs(ctx, indexstore.TaskKey{
			Repository: request.Repository, TaskID: source.TaskID,
		}, request.Generation)
		if e != nil {
			return e
		}
		preferences, e = tx.ListNotificationPreferences(ctx, request.Generation, indexstore.NotificationPreferencesQuery{
			Repository: request.Repository,
		})
		if e != nil {
			return e
		}
		raw, rawFound, e = tx.ValidEvent(ctx, source.EventID)
		return e
	}); err != nil {
		return notification.EvaluationInput{}, err
	}
	if !rawFound {
		return notification.EvaluationInput{}, fmt.Errorf("source event %s is not retained", source.EventID)
	}

	operation, err := decodeStoredOperation(raw)
	if err != nil {
		return notification.EvaluationInput{}, err
	}
	// The source was authorized when it was applied: the index only records a
	// source on the applied path, and applying required an effective allow.
	input.Source.Authorized = true

	switch source.SourceType {
	case protocol.NotificationSourceTask:
		before, after, complete := foldAssigneeAtCut(audit, source.Cursor())
		beforeRoot, err := resolvePrincipal(ctx, roots, request.Repository, before)
		if err != nil {
			return notification.EvaluationInput{}, err
		}
		afterRoot, err := resolvePrincipal(ctx, roots, request.Repository, after)
		if err != nil {
			return notification.EvaluationInput{}, err
		}
		input.Source.Task = &notification.TaskTransition{
			TaskID: source.TaskID, Complete: complete,
			AssigneeBefore: beforeRoot, AssigneeAfter: afterRoot,
		}
		if !complete {
			input.Source.Task.Reason = "task-audit-incomplete"
		}
	case protocol.NotificationSourceComment:
		payload, _, err := protocol.CanonicalCommentAppendPayload(operation)
		if err != nil {
			return notification.EvaluationInput{}, err
		}
		input.Source.Comment = &notification.CommentFact{
			TaskID: source.TaskID, Action: payload.Action, Mode: payload.Mode,
		}
	default:
		return notification.EvaluationInput{}, fmt.Errorf("source type %q is not derived by this worker", source.SourceType)
	}

	recipients, err := r.recipientFacts(ctx, request, preferences, input.Source)
	if err != nil {
		return notification.EvaluationInput{}, err
	}
	input.Facts = notification.Facts{Complete: true, Recipients: recipients}
	return notification.CanonicalEvaluationInput(input)
}

// recipientFacts describes every principal a rule could name.
//
// The set is every principal with published preferences, plus whoever the
// source itself names -- a new assignee has to be describable even if they have
// never published anything, or assigning work to a new contributor would notify
// nobody.
func (r IndexFactRepository) recipientFacts(ctx context.Context, request FactRequest, preferences []indexstore.NotificationPreferencesRecord, source notification.SourceEvent) ([]notification.RecipientFacts, error) {
	principals := map[string]*indexstore.NotificationPreferencesRecord{}
	for index := range preferences {
		record := preferences[index]
		principals[record.Key.Owner] = &record
	}
	if source.Task != nil && source.Task.AssigneeAfter != "" {
		if _, known := principals[source.Task.AssigneeAfter]; !known {
			principals[source.Task.AssigneeAfter] = nil
		}
	}

	owners := make([]string, 0, len(principals))
	for owner := range principals {
		owners = append(owners, owner)
	}
	sort.Strings(owners)

	out := make([]notification.RecipientFacts, 0, len(owners))
	for _, owner := range owners {
		decision, err := r.Authority.ResolveRecipientRead(ctx, ReadAuthorityRequest{
			Repository: request.Repository, Principal: owner, Team: source.Team,
			SourceCreatedAt: source.CreatedAt, Now: request.EvaluatedAt,
		})
		if err != nil {
			return nil, err
		}
		facts := notification.RecipientFacts{
			Principal: owner, SourceVisibility: decision.AtSource,
			CurrentVisibility: decision.Current, VisibilityRevision: decision.Revision,
		}
		if record := principals[owner]; record != nil {
			payload := record.Clone().Preferences
			facts.Preferences = &payload
			facts.PreferenceEventID = record.EventID
		}
		out = append(out, facts)
	}
	return out, nil
}

// foldAssigneeAtCut reconstructs the assignee immediately before and after one
// source event.
//
// It folds only the operations that touch the assignee, in the same
// (created_at, event_id) total order the materializer resolves scalar fields
// with. That narrowness is deliberate: re-materializing a whole task at two
// cuts would be a second implementation of task semantics, and this rule needs
// exactly one field. TestAssigneeFoldAgreesWithTheProjection holds the two in
// step at the head cut.
//
// Completeness is reported rather than assumed: a task whose audit trail this
// workspace has not fully seen cannot settle who held the field before, and
// "nobody was assigned" and "I cannot tell" are different facts.
func foldAssigneeAtCut(audit []indexstore.TaskAuditInput, cut indexstore.NotificationSourceCursor) (before, after string, complete bool) {
	type change struct {
		cursor indexstore.NotificationSourceCursor
		value  string
	}
	changes := make([]change, 0, len(audit))
	sawCut := false
	for _, input := range audit {
		if input.Disposition == nil || input.Disposition.Disposition != indexstore.DispositionApplied {
			// Only applied operations moved the field. A pending or rejected
			// one is not a change anybody can observe.
			continue
		}
		operation, err := decodeStoredOperation(input.Event)
		if err != nil {
			return "", "", false
		}
		if operation.Domain != protocol.DomainTask || operation.Field != "assignee" {
			continue
		}
		value := ""
		if operation.Op == protocol.OpFieldSet {
			if err := json.Unmarshal(operation.Value, &value); err != nil {
				return "", "", false
			}
		} else if operation.Op != protocol.OpFieldClear {
			continue
		}
		position := indexstore.NotificationSourceCursor{
			CreatedAt: input.Event.CreatedAt, EventID: input.Event.EventID,
		}
		if position == cut {
			sawCut = true
		}
		changes = append(changes, change{cursor: position, value: value})
	}
	if !sawCut {
		// The cut itself is missing from the audit trail this workspace holds,
		// so the fold would be answering about a different history.
		return "", "", false
	}
	sort.Slice(changes, func(a, b int) bool { return changes[a].cursor.Before(changes[b].cursor) })
	for _, candidate := range changes {
		if candidate.cursor.Before(cut) {
			before = candidate.value
			after = candidate.value
			continue
		}
		if candidate.cursor == cut {
			after = candidate.value
			break
		}
		break
	}
	return before, after, true
}

func resolvePrincipal(ctx context.Context, roots RootResolver, repository, value string) (string, error) {
	if value == "" {
		return "", nil
	}
	if len(value) != 64 {
		// An assignee that is not a public key cannot be notified. It is not an
		// error -- older corpora carry display names -- it simply names nobody
		// this workstream can address.
		return "", nil
	}
	return roots.ResolveRoot(ctx, repository, value)
}

func decodeStoredOperation(record indexstore.ValidEventRecord) (*protocol.Operation, error) {
	var event gonostr.Event
	if err := json.Unmarshal(record.Raw, &event); err != nil {
		return nil, fmt.Errorf("decode stored event %s: %w", record.EventID, err)
	}
	operation, err := protocol.ValidateOperationEvent(&event)
	if err != nil {
		return nil, fmt.Errorf("revalidate stored operation %s: %w", record.EventID, err)
	}
	return operation, nil
}

// OwnPrincipalReadAuthority is the authority a relay-direct client has over
// itself.
//
// A client deriving its own inbox already holds the source events: if it could
// not read them, it would not have them. What it cannot answer is whether
// anybody else may read them, so it answers only about itself and refuses for
// everyone else. That refusal is what keeps a local derivation from inventing
// notifications for other people.
type OwnPrincipalReadAuthority struct{ Principal string }

func (a OwnPrincipalReadAuthority) ResolveRecipientRead(_ context.Context, request ReadAuthorityRequest) (ReadAuthorityDecision, error) {
	readable := request.Principal == a.Principal
	visibility := notification.Visibility{Readable: readable, Complete: true}
	if !readable {
		visibility.Reason = "not-this-principal"
	}
	// The revision is the principal's own identity: a client's view of who may
	// read what is exactly "me", and it does not change under it.
	return ReadAuthorityDecision{
		AtSource: visibility, Current: visibility, Revision: a.Principal,
	}, nil
}

// notificationSourceFamilies is the worker's own declaration of what it derives
// from. It mirrors indexer.NotificationSourceTypes, and the two are held
// together by TestNotificationSourceFamiliesAreDeclaredOnce: a family recorded
// but not derived would look like coverage, and one derived but not recorded
// would be a rule that silently never fires.
func notificationSourceFamilies() []protocol.NotificationSourceTypeV1 {
	return []protocol.NotificationSourceTypeV1{
		protocol.NotificationSourceTask, protocol.NotificationSourceComment,
	}
}
