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
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/chebizarro/nostrig/internal/cliapp"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	nostrcrypto "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/notification"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/savedview"
	"github.com/chebizarro/nostrig/internal/teampolicy"
	"github.com/chebizarro/nostrig/internal/viewquery"
)

var (
	// ErrNotificationInterestUnauthorized is returned when the coordinator opens a
	// sealed preference whose interests the writer is not authorized to hold.
	ErrNotificationInterestUnauthorized = errors.New("sealed notification interest is unauthorized")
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
	// PinnedGeneration is the projection generation the fact pass is anchored
	// to. When set, the authority reads against this generation rather than
	// the active one, so a mid-pass generation swap cannot change the answer.
	PinnedGeneration string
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
	// Materializer is used for exact before/after task cuts. When omitted, the
	// versions carried by each current task projection are used.
	Materializer materializer.Config
	// Roots resolves a raw signing key to its root principal. A person acting
	// from a delegated device is still themselves, and self-suppression
	// compares roots; without this a phone would notify its owner.
	Roots RootResolver
	// CoordinatorSecret opens owner-to-coordinator sealed interest fields with a
	// local raw key. Decrypter admits an operator-owned remote capability instead;
	// it must already be bound to the policy-verified coordinator identity.
	// OwnerSecret opens sealed interests from the owner side (e.g. inbox derive).
	// One of the three must be set; otherwise ciphertext stays sealed.
	CoordinatorSecret         *gonostr.SecretKey
	Decrypter                 nostrcrypto.Decrypter
	OwnerSecret               *gonostr.SecretKey
	RequireDecrypterForSealed bool
}

func (r IndexFactRepository) validateCoordinatorCapabilities() error {
	set := 0
	if r.CoordinatorSecret != nil {
		set++
	}
	if r.Decrypter != nil {
		set++
	}
	if r.OwnerSecret != nil {
		set++
	}
	if set > 1 {
		return fmt.Errorf("notification fact repository has multiple decryption capabilities; at most one may be set")
	}
	return nil
}

// RootResolver maps a signing key onto the principal it acts for.
// An empty revision selects the active generation; a non-empty revision
// anchors resolution to a specific projection generation.
type RootResolver interface {
	ResolveRoot(ctx context.Context, repository, signer, revision string) (string, error)
}

// SelfRootResolver treats every key as its own root. It is correct for a
// deployment with no delegated device keys and wrong for one that has them, so
// it is named for what it assumes rather than offered as a default.
type SelfRootResolver struct{}

func (SelfRootResolver) ResolveRoot(_ context.Context, _, signer, _ string) (string, error) {
	return signer, nil
}

// BuildEvaluationInput assembles one complete derivation question.
//
// Every fact here is read from one snapshot of one generation. Mixing two would
// produce an answer that was never true at any instant, which is the same
// reason a saved-view evaluation pins its generation.
func (r IndexFactRepository) BuildEvaluationInput(ctx context.Context, request FactRequest) (notification.EvaluationInput, error) {
	if err := r.validateCoordinatorCapabilities(); err != nil {
		return notification.EvaluationInput{}, err
	}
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
	actorRoot, err := roots.ResolveRoot(ctx, request.Repository, source.Actor, request.Generation)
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

	var preferences []indexstore.NotificationPreferencesRecord
	if err := r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		var err error
		preferences, err = tx.ListNotificationPreferences(ctx, request.Generation, indexstore.NotificationPreferencesQuery{
			Repository: request.Repository,
		})
		if err != nil {
			return err
		}
		raw, found, err := tx.ValidEvent(ctx, source.EventID)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("source event %s is not retained", source.EventID)
		}
		operation, err := decodeStoredOperation(raw)
		if err != nil {
			return err
		}

		// The source was authorized when it was applied: the index only records a
		// source on the applied path, and applying required an effective allow.
		input.Source.Authorized = true
		switch source.SourceType {
		case protocol.NotificationSourceTask:
			input.Source.Task = &notification.TaskTransition{TaskID: source.TaskID, Complete: true}
			if operation.Field == "assignee" && (operation.Op == protocol.OpFieldSet || operation.Op == protocol.OpFieldClear) {
				audit, err := tx.ListTaskAuditInputs(ctx, indexstore.TaskKey{
					Repository: request.Repository, TaskID: source.TaskID,
				}, request.Generation)
				if err != nil {
					return err
				}
				before, after, complete := foldAssigneeAtCut(audit, source.Cursor())
				beforeRoot, err := resolvePrincipal(ctx, roots, request.Repository, before)
				if err != nil {
					return err
				}
				afterRoot, err := resolvePrincipal(ctx, roots, request.Repository, after)
				if err != nil {
					return err
				}
				input.Source.Task.Complete = complete
				input.Source.Task.AssigneeBefore = beforeRoot
				input.Source.Task.AssigneeAfter = afterRoot
				if !complete {
					input.Source.Task.Reason = "task-audit-incomplete"
				}
			}
			input.Facts.ViewTransitions, err = r.viewTransitionsAtCut(ctx, tx, request, source)
			return err
		case protocol.NotificationSourceComment:
			payload, _, err := protocol.CanonicalCommentAppendPayload(operation)
			if err != nil {
				return err
			}
			input.Source.Comment = &notification.CommentFact{
				TaskID: source.TaskID, Action: payload.Action, Mode: payload.Mode,
			}
			input.Facts.ViewTransitions, err = r.viewTransitionsAtCut(ctx, tx, request, source)
			return err
		case protocol.NotificationSourceProjectHealth:
			payload, _, err := protocol.CanonicalProjectHealthAppend(operation, source.CreatedAt)
			if err != nil {
				return err
			}
			if payload.Project != source.Subject {
				return fmt.Errorf("project-health source subject %s disagrees with payload %s", source.Subject, payload.Project)
			}
			revision, found, err := tx.ProjectRevision(ctx, request.Repository, request.Generation, payload.ProjectEventID)
			if err != nil {
				return err
			}
			if !found || revision.EventID != payload.ProjectEventID || revision.Coordinate != payload.Project {
				return fmt.Errorf("project-health source %s cannot resolve exact project revision %s", source.EventID, payload.ProjectEventID)
			}
			updates, err := tx.ListProjectHealthUpdates(ctx, request.Generation, indexstore.ProjectHealthQuery{
				Repository: request.Repository, Project: payload.Project,
			})
			if err != nil {
				return err
			}
			applied := false
			for _, update := range updates {
				if update.EventID == source.EventID && update.ProjectEventID == payload.ProjectEventID && update.Disposition == indexstore.DispositionApplied {
					applied = true
					break
				}
			}
			if !applied {
				return fmt.Errorf("project-health source %s is not an applied retained update", source.EventID)
			}
			input.Source.ProjectHealth = &notification.ProjectHealthFact{
				Project: payload.Project, ProjectEventID: payload.ProjectEventID,
			}
		case protocol.NotificationSourceSecurity:
			grant, err := grantTransitionAtCut(ctx, tx, request, source)
			if err != nil {
				return err
			}
			input.Source.Grant = &grant
		default:
			return fmt.Errorf("source type %q is not derived by this worker", source.SourceType)
		}
		return nil
	}); err != nil {
		return notification.EvaluationInput{}, err
	}

	recipients, skippedSealed, err := r.recipientFacts(ctx, request, preferences, input.Source, input.Facts.ViewTransitions)
	if err != nil {
		return notification.EvaluationInput{}, err
	}
	input.Facts.Complete = true
	input.Facts.Recipients = recipients
	input.Facts.SkippedSealed = skippedSealed
	return notification.CanonicalEvaluationInput(input)
}

func (r IndexFactRepository) viewTransitionsAtCut(ctx context.Context, tx indexstore.ReadTx, request FactRequest,
	source indexstore.NotificationSourceRecord,
) ([]notification.ViewTransitionFact, error) {
	revisions, err := tx.ListViewUserIntentRevisions(ctx, request.Generation, indexstore.ViewUserIntentQuery{
		Repository: request.Repository,
	})
	if err != nil {
		return nil, err
	}
	intents, err := indexer.ViewUserIntentsAtNotificationCut(revisions, source.Cursor())
	if err != nil {
		return nil, err
	}
	active := intents[:0]
	for _, intent := range intents {
		if intent.Subscribed() {
			active = append(active, intent)
		}
	}
	if len(active) == 0 {
		return nil, nil
	}

	replay, err := tx.ListReplayInputs(ctx, indexstore.ReplayQuery{Repository: request.Repository})
	if err != nil {
		return nil, err
	}
	current, err := scanNotificationTasks(ctx, tx, request.Repository, request.Generation)
	if err != nil {
		return nil, err
	}
	currentByKey := make(map[indexstore.TaskKey]indexstore.TaskRecord, len(current))
	for _, record := range current {
		currentByKey[record.Key] = record
	}

	keys := map[indexstore.TaskKey]struct{}{}
	for _, input := range replay {
		if input.Event.Kind != protocol.KindOperation || input.Event.TaskID == "" {
			continue
		}
		position := indexstore.NotificationSourceCursor{CreatedAt: input.Event.CreatedAt, EventID: input.Event.EventID}
		if source.Cursor().Before(position) {
			continue
		}
		keys[indexstore.TaskKey{Repository: request.Repository, TaskID: input.Event.TaskID}] = struct{}{}
	}
	ordered := make([]indexstore.TaskKey, 0, len(keys))
	for key := range keys {
		ordered = append(ordered, key)
	}
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].TaskID < ordered[j].TaskID })

	beforeRecords := make([]indexstore.TaskRecord, 0, len(ordered))
	afterRecords := make([]indexstore.TaskRecord, 0, len(ordered))
	for _, key := range ordered {
		config := r.Materializer
		if record, ok := currentByKey[key]; ok {
			if config.ProtocolVersion == "" {
				config.ProtocolVersion = record.ProtocolVersion
			}
			if config.MaterializerVersion == "" {
				config.MaterializerVersion = record.MaterializerVersion
			}
		}
		if config.ProtocolVersion == "" {
			config.ProtocolVersion = "v3"
		}
		if config.MaterializerVersion == "" {
			config.MaterializerVersion = "notification-source-cut-v1"
		}
		before, found, err := indexer.TaskProjectionAtNotificationCut(key, request.Generation, config, replay, source.Cursor(), false)
		if err != nil {
			return nil, err
		}
		if found {
			beforeRecords = append(beforeRecords, before)
		}
		after, found, err := indexer.TaskProjectionAtNotificationCut(key, request.Generation, config, replay, source.Cursor(), true)
		if err != nil {
			return nil, err
		}
		if found {
			afterRecords = append(afterRecords, after)
		}
	}

	beforeFacts, err := viewquery.FactSnapshotFromRecords(ctx, tx, request.Generation, request.Repository, beforeRecords)
	if err != nil {
		return nil, err
	}
	afterFacts, err := viewquery.FactSnapshotFromRecords(ctx, tx, request.Generation, request.Repository, afterRecords)
	if err != nil {
		return nil, err
	}
	beforeFacts.GenerationID = request.Generation + ":notification-before:" + source.EventID
	afterFacts.GenerationID = request.Generation + ":notification-after:" + source.EventID

	out := make([]notification.ViewTransitionFact, 0, len(active))
	for _, intent := range active {
		subscription := intent.Intent.Subscription
		view, found, err := tx.SavedViewRevision(ctx, request.Repository, request.Generation, subscription.ViewEventID)
		if err != nil {
			return nil, err
		}
		if !found || view.EventID != subscription.ViewEventID || view.Coordinate != intent.Intent.ViewCoordinate || view.Deleted() {
			return nil, fmt.Errorf("view intent %s cannot resolve pinned view revision %s", intent.EventID, subscription.ViewEventID)
		}
		delta, err := savedview.EvaluateMembershipDelta(savedview.EvaluationInput{
			View: view.View, ViewEventID: view.EventID, Facts: beforeFacts, EvaluatedAt: source.CreatedAt,
		}, savedview.EvaluationInput{
			View: view.View, ViewEventID: view.EventID, Facts: afterFacts, EvaluatedAt: source.CreatedAt,
		})
		if err != nil {
			return nil, fmt.Errorf("view intent %s membership delta: %w", intent.EventID, err)
		}
		out = append(out, notification.ViewTransitionFact{
			Owner: intent.Key.Owner, IntentEventID: intent.EventID,
			ViewCoordinate: view.Coordinate, ViewEventID: view.EventID,
			TargetType: subscription.Target.Type, ChannelRef: subscription.Target.ChannelRef,
			Delta: delta,
		})
	}
	return out, nil
}

func scanNotificationTasks(ctx context.Context, tx indexstore.ReadTx, repository, generation string) ([]indexstore.TaskRecord, error) {
	const pageSize = 500
	var records []indexstore.TaskRecord
	cursor := ""
	for {
		page, err := tx.QueryTasks(ctx, generation, indexstore.TaskQuery{
			Repository: repository, IncludeDeleted: true, Sort: indexstore.TaskSortTaskID,
			Direction: indexstore.SortAscending, Limit: pageSize, Cursor: cursor,
		})
		if err != nil {
			return nil, err
		}
		records = append(records, page.Tasks...)
		if page.NextCursor == "" {
			return records, nil
		}
		cursor = page.NextCursor
	}
}

func grantTransitionAtCut(ctx context.Context, tx indexstore.ReadTx, request FactRequest,
	source indexstore.NotificationSourceRecord,
) (notification.GrantTransition, error) {
	if source.Subject == "" || source.Team == "" {
		return notification.GrantTransition{}, fmt.Errorf("security source requires a grant subject and team")
	}
	replay, err := tx.ListReplayInputs(ctx, indexstore.ReplayQuery{
		Repository: request.Repository, TeamCoordinate: source.Team,
	})
	if err != nil {
		return notification.GrantTransition{}, err
	}
	before, err := indexer.TeamSecurityAtNotificationCut(source.Team, replay, source.Cursor(), false)
	if err != nil {
		return notification.GrantTransition{}, err
	}
	after, err := indexer.TeamSecurityAtNotificationCut(source.Team, replay, source.Cursor(), true)
	if err != nil {
		return notification.GrantTransition{}, err
	}
	beforeGrant, beforeFound := grantByID(before, source.Subject)
	afterGrant, afterFound := grantByID(after, source.Subject)
	if !beforeFound && !afterFound {
		return notification.GrantTransition{}, fmt.Errorf("security source %s cannot resolve grant %s", source.EventID, source.Subject)
	}
	principal := ""
	if afterFound {
		principal = afterGrant.Principal
	}
	if beforeFound {
		if principal != "" && principal != beforeGrant.Principal {
			return notification.GrantTransition{}, fmt.Errorf("grant %s changes principal across source cut", source.Subject)
		}
		principal = beforeGrant.Principal
	}
	return notification.GrantTransition{
		GrantID: source.Subject, Team: source.Team, Principal: principal,
		Changed: !beforeFound || !afterFound || beforeGrant.State != afterGrant.State, Complete: true,
	}, nil
}

func grantByID(projection teampolicy.Projection, grantID string) (teampolicy.Grant, bool) {
	for _, grant := range projection.Grants {
		if grant.GrantID == grantID {
			return grant, true
		}
	}
	return teampolicy.Grant{}, false
}

// recipientFacts describes every principal a rule could name.
//
// The set is every principal with published preferences, plus whoever the
// source itself names -- a new assignee has to be describable even if they have
// never published anything, or assigning work to a new contributor would notify
// nobody.
func (r IndexFactRepository) recipientFacts(ctx context.Context, request FactRequest, preferences []indexstore.NotificationPreferencesRecord,
	source notification.SourceEvent, transitions []notification.ViewTransitionFact,
) ([]notification.RecipientFacts, int, error) {
	if err := r.validateCoordinatorCapabilities(); err != nil {
		return nil, 0, err
	}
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
	if source.Grant != nil && source.Grant.Principal != "" {
		if _, known := principals[source.Grant.Principal]; !known {
			principals[source.Grant.Principal] = nil
		}
	}
	for _, transition := range transitions {
		if _, known := principals[transition.Owner]; !known {
			principals[transition.Owner] = nil
		}
	}

	owners := make([]string, 0, len(principals))
	for owner := range principals {
		owners = append(owners, owner)
	}
	sort.Strings(owners)

	var skippedSealed int
	out := make([]notification.RecipientFacts, 0, len(owners))
	for _, owner := range owners {
		decision, err := r.Authority.ResolveRecipientRead(ctx, ReadAuthorityRequest{
			Repository: request.Repository, Principal: owner, Team: source.Team,
			SourceCreatedAt: source.CreatedAt, Now: request.EvaluatedAt,
			PinnedGeneration: request.Generation,
		})
		if err != nil {
			return nil, 0, err
		}
		facts := notification.RecipientFacts{
			Principal: owner, SourceVisibility: decision.AtSource,
			CurrentVisibility: decision.Current, VisibilityRevision: decision.Revision,
		}
		if record := principals[owner]; record != nil {
			payload := record.Clone().Preferences
			facts.Preferences, facts.OpenedPreferences, err = r.notificationPreferenceFactsWithContext(ctx, payload, request.EvaluatedAt)
			if err != nil {
				skippedSealed++
				facts.Preferences = &payload
				facts.PreferenceEventID = record.EventID
				out = append(out, facts)
				continue
			}
			facts.PreferenceEventID = record.EventID
		}
		out = append(out, facts)
	}
	return out, skippedSealed, nil
}

func (r IndexFactRepository) notificationPreferenceFacts(payload protocol.NotificationPreferencesV1, evaluatedAt int64) (*protocol.NotificationPreferencesV1, *protocol.NotificationPreferencesV1, error) {
	return r.notificationPreferenceFactsWithContext(context.Background(), payload, evaluatedAt)
}

func (r IndexFactRepository) notificationPreferenceFactsWithContext(ctx context.Context, payload protocol.NotificationPreferencesV1, evaluatedAt int64) (*protocol.NotificationPreferencesV1, *protocol.NotificationPreferencesV1, error) {
	wire := payload
	if err := r.validateCoordinatorCapabilities(); err != nil {
		return nil, nil, err
	}
	if wire.Sealed == nil {
		return &wire, nil, nil
	}
	if r.CoordinatorSecret == nil && r.Decrypter == nil && r.OwnerSecret == nil {
		if r.RequireDecrypterForSealed {
			return nil, nil, fmt.Errorf("sealed notification preferences require a configured coordinator decrypter")
		}
		return &wire, nil, nil
	}
	binding := nostrcrypto.NotificationPreferencesBinding{
		Owner: wire.Owner, Repository: wire.Repository, PolicyEventID: wire.PolicyEventID,
	}
	var opened protocol.NotificationPreferencesV1
	var err error
	if r.CoordinatorSecret != nil {
		opened, err = nostrcrypto.OpenNotificationInterests(*r.CoordinatorSecret, wire.Sealed.Recipient, binding, wire)
	} else if r.Decrypter != nil {
		opened, err = nostrcrypto.OpenNotificationInterestsWithDecrypter(ctx, r.Decrypter, wire.Sealed.Recipient, binding, wire)
		if err == nil && r.Store != nil {
			if validErr := cliapp.ValidateNotificationInterests(ctx, r.Store, opened.Repository, opened.Owner, opened.TaskSubscriptions, opened.ProjectFollows, opened.Mutes, time.Unix(evaluatedAt, 0)); validErr != nil {
				return nil, nil, fmt.Errorf("%w: %v", ErrNotificationInterestUnauthorized, validErr)
			}
		}
	} else {
		opened, err = nostrcrypto.OpenNotificationInterests(*r.OwnerSecret, wire.Sealed.Recipient, binding, wire)
	}
	if err != nil {
		return nil, nil, err
	}
	return &wire, &opened, nil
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
	return roots.ResolveRoot(ctx, repository, value, "")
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
		protocol.NotificationSourceProjectHealth, protocol.NotificationSourceSecurity,
	}
}
