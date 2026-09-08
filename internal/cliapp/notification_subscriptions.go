package cliapp

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// ValidateNotificationTaskSubscriptions proves that writer currently belongs to
// every team whose task it names. The whole document is rejected on the first
// unauthorized task: preferences are complete state, not a partially accepted
// delta.
func ValidateNotificationTaskSubscriptions(ctx context.Context, store indexstore.Store, repository, writer string, taskIDs []string, at time.Time) error {
	if len(taskIDs) == 0 {
		return nil
	}
	repository = strings.TrimSpace(repository)
	writer = strings.ToLower(strings.TrimSpace(writer))
	if store == nil || repository == "" || writer == "" || at.IsZero() {
		return fmt.Errorf("notification subscription validation requires a store, repository, writer, and evaluation time")
	}

	return store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, found, err := tx.ActiveGeneration(ctx, repository)
		if err != nil {
			return err
		}
		if !found {
			return notificationSubscriptionUnauthorized("the repository has no active local projection")
		}

		for _, taskID := range taskIDs {
			taskID = strings.TrimSpace(taskID)
			record, taskFound, err := tx.Task(ctx, indexstore.TaskKey{Repository: repository, TaskID: taskID}, generation)
			if err != nil {
				return err
			}
			if !taskFound {
				return notificationSubscriptionUnauthorized(fmt.Sprintf("task %s is not present in the active local projection", taskID))
			}
			state, err := indexer.DecodeTaskState(record)
			if err != nil {
				return err
			}
			team := strings.TrimSpace(state.TeamID)
			if team == "" {
				return notificationSubscriptionUnauthorized(fmt.Sprintf("task %s has no team membership", taskID))
			}
			grants, err := tx.ListRoleGrants(ctx, generation, indexstore.RoleGrantQuery{
				Repository: repository,
				Team:       team,
				Principal:  writer,
				State:      protocol.RoleGrantActive,
			})
			if err != nil {
				return err
			}
			if !hasCurrentNotificationTeamGrant(grants, repository, at.Unix()) {
				return notificationSubscriptionUnauthorized(fmt.Sprintf("writer has no active grant for task %s team %s", taskID, team))
			}
		}
		return nil
	})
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

func notificationSubscriptionUnauthorized(detail string) error {
	return Rejected(ReasonNotificationSubscriptionUnauthorized,
		fmt.Errorf("notification task subscription is unauthorized: %s", detail))
}
