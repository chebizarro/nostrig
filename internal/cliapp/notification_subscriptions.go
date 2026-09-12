package cliapp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// ValidateNotificationTaskSubscriptions proves that writer currently belongs to
// every team whose task it names. It remains as the task-only entry point for
// callers that do not hold a complete preference document.
func ValidateNotificationTaskSubscriptions(ctx context.Context, store indexstore.Store, repository, writer string, taskIDs []string, at time.Time) error {
	return ValidateNotificationInterests(ctx, store, repository, writer, taskIDs, nil, nil, at)
}

// ValidateNotificationInterests proves that writer currently belongs to every
// team reached by a task subscription, project follow, or task/project mute.
// The whole document is rejected on the first unauthorized reference:
// preferences are complete state, not a partially accepted delta.
func ValidateNotificationInterests(ctx context.Context, store indexstore.Store, repository, writer string, taskIDs, projectCoordinates []string, mutes []protocol.NotificationMuteV1, at time.Time) error {
	taskReferences := append([]string(nil), taskIDs...)
	projectReferences := append([]string(nil), projectCoordinates...)
	for _, mute := range mutes {
		switch mute.SubjectType {
		case protocol.NotificationMuteTask:
			taskReferences = append(taskReferences, mute.Subject)
		case protocol.NotificationMuteProject:
			projectReferences = append(projectReferences, mute.Subject)
		}
	}
	if len(taskReferences) == 0 && len(projectReferences) == 0 {
		return nil
	}

	repository = strings.TrimSpace(repository)
	writer = strings.ToLower(strings.TrimSpace(writer))
	if store == nil || repository == "" || writer == "" || at.IsZero() {
		return fmt.Errorf("notification interest validation requires a store, repository, writer, and evaluation time")
	}

	return store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, found, err := tx.ActiveGeneration(ctx, repository)
		if err != nil {
			return err
		}
		if !found {
			return notificationSubscriptionUnauthorized("the repository has no active local projection")
		}

		for _, taskID := range taskReferences {
			taskID = strings.TrimSpace(taskID)
			record, taskFound, err := tx.Task(ctx, indexstore.TaskKey{Repository: repository, TaskID: taskID}, generation)
			if err != nil {
				return err
			}
			if !taskFound {
				return notificationSubscriptionUnauthorized(fmt.Sprintf("task %s is not present in the active local projection", taskID))
			}
			if record.MaterializerCompleteness != indexstore.CompletenessComplete {
				return notificationSubscriptionUnauthorized(fmt.Sprintf("task %s projection is incomplete", taskID))
			}
			state, err := indexer.DecodeTaskState(record)
			if err != nil {
				return err
			}
			team := strings.TrimSpace(state.TeamID)
			if team == "" {
				return notificationSubscriptionUnauthorized(fmt.Sprintf("task %s has no team membership", taskID))
			}
			if err := validateNotificationTeamGrant(ctx, tx, generation, repository, writer, team,
				fmt.Sprintf("task %s", taskID), at.Unix()); err != nil {
				return err
			}
		}

		for _, coordinate := range projectReferences {
			coordinate = strings.TrimSpace(coordinate)
			key, err := indexstore.ProjectKeyForCoordinate(coordinate)
			if err != nil {
				return notificationSubscriptionUnauthorized(fmt.Sprintf("project %s is not a valid project coordinate", coordinate))
			}
			if key.Repository != repository {
				return notificationSubscriptionUnauthorized(fmt.Sprintf("project %s is not anchored in repository %s", coordinate, repository))
			}
			record, projectFound, err := tx.Project(ctx, key, generation)
			if err != nil {
				return err
			}
			if !projectFound {
				return notificationSubscriptionUnauthorized(fmt.Sprintf("project %s is not present in the active local projection", coordinate))
			}
			if record.Completeness != indexstore.CompletenessComplete {
				return notificationSubscriptionUnauthorized(fmt.Sprintf("project %s projection is incomplete", coordinate))
			}
			team := strings.TrimSpace(record.Project.Team)
			if team == "" {
				return notificationSubscriptionUnauthorized(fmt.Sprintf("project %s has no team membership", coordinate))
			}
			if err := validateNotificationTeamGrant(ctx, tx, generation, repository, writer, team,
				fmt.Sprintf("project %s", coordinate), at.Unix()); err != nil {
				return err
			}
		}
		return nil
	})
}

func validateNotificationTeamGrant(ctx context.Context, tx indexstore.ReadTx, generation, repository, writer, team, subject string, at int64) error {
	grants, err := tx.ListRoleGrants(ctx, generation, indexstore.RoleGrantQuery{
		Repository: repository,
		Team:       team,
		Principal:  writer,
		State:      protocol.RoleGrantActive,
	})
	if err != nil {
		return err
	}
	if !hasCurrentNotificationTeamGrant(grants, repository, at) {
		return notificationSubscriptionUnauthorized(fmt.Sprintf("writer has no active grant for %s team %s", subject, team))
	}
	return nil
}

func hasCurrentNotificationTeamGrant(grants []indexstore.RoleGrantRecord, repository string, at int64) bool {
	for _, grant := range grants {
		if grant.State != protocol.RoleGrantActive || grant.Completeness != indexstore.CompletenessComplete {
			continue
		}
		if grant.ExpiresAt != nil && *grant.ExpiresAt <= at {
			continue
		}
		for _, scope := range grant.RepositoryScopes {
			if strings.TrimSpace(scope) == repository {
				return true
			}
		}
	}
	return false
}

// ValidateNotificationPrefsCoordinator proves that a requested sealing
// recipient is the single coordination authority named by the exact repository
// policy revision the preference document references.
func ValidateNotificationPrefsCoordinator(ctx context.Context, store indexstore.Store, repository, policyCoordinate, policyEventID, coordinator string) error {
	coordinator = strings.ToLower(strings.TrimSpace(coordinator))
	if coordinator == "" {
		return nil
	}
	pinned, err := PinnedNotificationPrefsCoordinator(ctx, store, repository, policyCoordinate, policyEventID, "")
	if err != nil {
		return err
	}
	if coordinator != pinned {
		return notificationPrefsCoordinatorMismatch(fmt.Sprintf("--coordinator %s does not match policy-pinned coordinator %s", coordinator, pinned))
	}
	return nil
}

// PinnedNotificationPrefsCoordinator resolves the single coordination authority
// named by the exact repository policy revision. It returns that public key
// (lowercase) so an operator-owned remote decrypter can be bound to it without
// the worker holding the authority's secret.
func PinnedNotificationPrefsCoordinator(ctx context.Context, store indexstore.Store, repository, policyCoordinate, policyEventID, generation string) (string, error) {
	repository = strings.TrimSpace(repository)
	policyCoordinate = strings.TrimSpace(policyCoordinate)
	policyEventID = strings.ToLower(strings.TrimSpace(policyEventID))
	if store == nil || repository == "" || policyCoordinate == "" || policyEventID == "" {
		return "", fmt.Errorf("pinned coordinator resolution requires a store, repository, policy coordinate, and policy event ID")
	}

	var pinned string
	err := store.View(ctx, func(tx indexstore.ReadTx) error {
		record, found, err := tx.ValidEvent(ctx, policyEventID)
		if err != nil {
			return err
		}
		if !found {
			return notificationPrefsCoordinatorMismatch(fmt.Sprintf("referenced policy event %s is not present in the local index", policyEventID))
		}
		if record.Repository != repository {
			return notificationPrefsCoordinatorMismatch(fmt.Sprintf("referenced policy event belongs to repository %s, not %s", record.Repository, repository))
		}
		var event gonostr.Event
		if err := json.Unmarshal(record.Raw, &event); err != nil {
			return notificationPrefsCoordinatorMismatch(fmt.Sprintf("decode referenced policy event: %v", err))
		}
		coordinate, err := nip34.VerifyRepositoryOwnerEvent(&event, repository)
		if err != nil {
			return notificationPrefsCoordinatorMismatch(fmt.Sprintf("verify referenced policy event owner: %v", err))
		}
		entity, err := protocol.ValidateCollaborationEntityEvent(&event)
		if err != nil {
			return notificationPrefsCoordinatorMismatch(fmt.Sprintf("validate referenced policy event: %v", err))
		}
		if entity.Scope != repository {
			return notificationPrefsCoordinatorMismatch(fmt.Sprintf("referenced policy event scope is %s, not %s", entity.Scope, repository))
		}
		policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
		if err != nil {
			return notificationPrefsCoordinatorMismatch(fmt.Sprintf("derive referenced policy coordinate: %v", err))
		}
		indexedCoordinate := fmt.Sprintf("%d:%s:%s", protocol.KindCollaborationEntity, coordinate.Owner, policyD)
		if indexedCoordinate != policyCoordinate {
			return notificationPrefsCoordinatorMismatch(fmt.Sprintf("referenced policy event identifies %s, not %s", indexedCoordinate, policyCoordinate))
		}
		policy, err := protocol.DecodeRepositoryPolicy(*entity)
		if err != nil {
			return notificationPrefsCoordinatorMismatch(fmt.Sprintf("decode referenced repository policy: %v", err))
		}
		pinned, err = policy.Coordination.EpochAuthority()
		if err != nil {
			return notificationPrefsCoordinatorMismatch(fmt.Sprintf("referenced policy has no usable pinned coordinator: %v", err))
		}
		return verifyCurrentPolicyProjection(ctx, tx, repository, policyEventID, generation)
	})
	if err != nil {
		return "", err
	}
	return strings.ToLower(strings.TrimSpace(pinned)), nil
}

// verifyCurrentPolicyProjection refuses unless the referenced policy revision is
// the current projected revision. It is the single freshness check both the
// local-secret and remote/bunker pin verification paths use, so neither can
// accept a stale revision that names a coordinator the owner has rotated away
// from. An absent or incomplete projection fails closed rather than skipping the
// check.
func verifyCurrentPolicyProjection(ctx context.Context, tx indexstore.ReadTx, repository, policyEventID, preResolvedGeneration string) error {
	generation := strings.TrimSpace(preResolvedGeneration)
	if generation == "" {
		var found bool
		var err error
		generation, found, err = tx.ActiveGeneration(ctx, repository)
		if err != nil {
			return err
		}
		if !found {
			return notificationPrefsCoordinatorMismatch(fmt.Sprintf("repository %s has no active local projection, so referenced policy event %s cannot be verified as current", repository, policyEventID))
		}
	}

	projected, found, err := tx.Policy(ctx, repository, generation)
	if err != nil {
		return err
	}
	if !found {
		return notificationPrefsCoordinatorMismatch(fmt.Sprintf("the index holds no current repository policy projection, so referenced policy event %s is unverifiable", policyEventID))
	}
	if projected.Completeness != indexstore.CompletenessComplete {
		return notificationPrefsCoordinatorMismatch(fmt.Sprintf("the current repository policy projection is %s (%s), so referenced policy event %s cannot be verified as current", projected.Completeness, projected.Reason, policyEventID))
	}
	if projected.EventID != policyEventID {
		return notificationPrefsCoordinatorMismatch(fmt.Sprintf("referenced policy event %s is not the current projected revision %s", policyEventID, projected.EventID))
	}
	return nil
}

func notificationSubscriptionUnauthorized(detail string) error {
	return Rejected(ReasonNotificationSubscriptionUnauthorized,
		fmt.Errorf("notification interest is unauthorized: %s", detail))
}

func notificationPrefsCoordinatorMismatch(detail string) error {
	return Usage(ReasonNotificationPrefsCoordinatorMismatch,
		fmt.Errorf("notification preferences coordinator mismatch: %s", detail))
}
