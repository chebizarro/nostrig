package notification

import (
	"sort"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// viewPins is the frozen membership evidence one view-transition match was
// derived from.
type viewPins struct {
	coordinate    string
	eventID       string
	intentEventID string
	deltaDigest   string
	transition    protocol.NotificationViewTransitionV1
}

// match is one rule firing for one recipient about one subject, before any
// preference is consulted. Splitting derivation from routing is what makes the
// truth tables readable: "did this event concern you" and "did you ask to hear
// about it" are separate questions with separate answers.
type match struct {
	rule        protocol.NotificationRuleV1
	recipient   string
	subjectType protocol.NotificationSubjectTypeV1
	subject     string
	team        string

	muteTask    string
	muteProject string
	muteView    string

	view viewPins
	sla  slaPins
	// unsupportedTarget marks a subscription aimed somewhere this workstream
	// cannot deliver. It is carried rather than dropped so the omission is
	// reported instead of the notification silently not existing.
	unsupportedTarget bool
}

// slaPins is the customer-tier evidence the V3 rules commit into their rule
// revision: policy revision, customer revision, tier, and threshold. Any of
// them changing mid-clock changes the revision, the idempotency key, and
// therefore starts an honestly separate alert stream.
type slaPins struct {
	policyEventID   string
	customerEventID string
	tier            string
	threshold       protocol.NotificationTimerThresholdV1
}

// deriveMatches applies the closed rule vocabulary to one canonical input.
//
// It returns the matches in deterministic order plus any reason the facts were
// not sufficient to decide. It never consults preferences, mutes, or routes:
// those are the recipient's answer to a question that has to have been asked
// first.
func deriveMatches(input EvaluationInput) ([]match, []string) {
	var matches []match
	var incomplete []string
	source := input.Source

	switch source.Type {
	case protocol.NotificationSourceTask:
		task := source.Task
		if !task.Complete {
			incomplete = append(incomplete, ReasonSourceFactsIncomplete)
			break
		}
		// A cleared assignee notifies nobody: "you are no longer assigned" is a
		// statement about a person the operation does not name, and inventing a
		// recipient for it would notify whoever happened to hold the field.
		if task.AssigneeAfter != "" && task.AssigneeAfter != task.AssigneeBefore {
			matches = append(matches, match{
				rule:        protocol.NotificationRuleTaskAssigned,
				recipient:   task.AssigneeAfter,
				subjectType: protocol.NotificationSubjectTask,
				subject:     task.TaskID,
				team:        source.Team,
				muteTask:    task.TaskID,
			})
		}

	case protocol.NotificationSourceComment:
		comment := source.Comment
		// Only a new threaded comment notifies. An edit or a delete is a
		// correction to something the subscriber was already told about, and a
		// note is deliberately not a conversation.
		if comment.Action == protocol.CommentActionCreate && comment.Mode == protocol.CommentModeComment {
			for _, recipient := range input.Facts.Recipients {
				preferences := effectivePreferences(recipient, input)
				if !containsString(preferences.TaskSubscriptions, comment.TaskID) {
					continue
				}
				matches = append(matches, match{
					rule:        protocol.NotificationRuleTaskCommentCreated,
					recipient:   recipient.Principal,
					subjectType: protocol.NotificationSubjectTask,
					subject:     comment.TaskID,
					team:        source.Team,
					muteTask:    comment.TaskID,
				})
			}
		}

	case protocol.NotificationSourceProjectHealth:
		health := source.ProjectHealth
		for _, recipient := range input.Facts.Recipients {
			preferences := effectivePreferences(recipient, input)
			if !containsString(preferences.ProjectFollows, health.Project) {
				continue
			}
			matches = append(matches, match{
				rule:        protocol.NotificationRuleProjectHealthUpdate,
				recipient:   recipient.Principal,
				subjectType: protocol.NotificationSubjectProject,
				subject:     health.Project,
				team:        source.Team,
				muteProject: health.Project,
			})
		}

	case protocol.NotificationSourceSecurity:
		grant := source.Grant
		if !grant.Complete {
			incomplete = append(incomplete, ReasonSourceFactsIncomplete)
			break
		}
		if grant.Changed {
			matches = append(matches, match{
				rule:        protocol.NotificationRuleGrantChanged,
				recipient:   grant.Principal,
				subjectType: protocol.NotificationSubjectGrant,
				subject:     grant.GrantID,
				team:        grant.Team,
			})
		}

	case protocol.NotificationSourceIntakeSLATimer:
		timer := source.Timer
		if !timer.SLA.Settled {
			incomplete = append(incomplete, ReasonSLAUnsettled)
			break
		}
		if !timer.BreachedAt(input.EvaluatedAt) {
			break
		}
		owner, err := protocol.RepositoryCoordinateOwner(input.Repository)
		if err != nil {
			incomplete = append(incomplete, ReasonSourceFactsIncomplete)
			break
		}
		rule, ok := timer.Source.Deadline.Rule()
		if !ok {
			incomplete = append(incomplete, ReasonSourceFactsIncomplete)
			break
		}
		matches = append(matches, match{
			rule: rule, recipient: owner,
			subjectType: protocol.NotificationSubjectIntake,
			subject:     timer.Source.Intake,
		})

	case protocol.NotificationSourceCustomerSLATimer:
		timer := source.CustomerTimer
		if !timer.Settled {
			incomplete = append(incomplete, ReasonSLAUnsettled)
			break
		}
		fire := timer.BreachedAt(input.EvaluatedAt) || timer.ApproachingAt(input.EvaluatedAt)
		if !fire {
			break
		}
		owner, err := protocol.RepositoryCoordinateOwner(input.Repository)
		if err != nil {
			incomplete = append(incomplete, ReasonSourceFactsIncomplete)
			break
		}
		rule, ok := protocol.CustomerSLATimerRule(timer.Source.Deadline, timer.Source.Threshold)
		if !ok {
			incomplete = append(incomplete, ReasonSourceFactsIncomplete)
			break
		}
		matches = append(matches, match{
			rule: rule, recipient: owner,
			subjectType: protocol.NotificationSubjectIntake,
			subject:     timer.Source.Intake,
			sla: slaPins{
				policyEventID:   timer.Source.SLAPolicyEventID,
				customerEventID: timer.Source.CustomerEventID,
				tier:            timer.Source.Tier,
				threshold:       timer.Source.Threshold,
			},
		})
	}

	viewMatches, viewIncomplete := deriveViewMatches(input)
	matches = append(matches, viewMatches...)
	incomplete = append(incomplete, viewIncomplete...)

	sortMatches(matches)
	return matches, incomplete
}

// deriveViewMatches turns r2y's frozen membership evidence into per-task
// matches. It reads the delta and nothing else: no filter is re-evaluated here,
// so a saved view means exactly one thing in this repository.
func deriveViewMatches(input EvaluationInput) ([]match, []string) {
	if len(input.Facts.ViewTransitions) == 0 {
		return nil, nil
	}
	// Membership moves because somebody changed a task or commented on one. A
	// delta attached to any other source would be evidence about a cut nobody
	// can point at.
	if input.Source.Type != protocol.NotificationSourceTask && input.Source.Type != protocol.NotificationSourceComment {
		return nil, []string{ReasonViewEvidenceMismatched}
	}

	var matches []match
	for _, transition := range input.Facts.ViewTransitions {
		pins := viewPins{
			coordinate:    transition.ViewCoordinate,
			eventID:       transition.ViewEventID,
			intentEventID: transition.IntentEventID,
			deltaDigest:   transition.Delta.Digest,
		}
		unsupported := transition.TargetType != protocol.ViewTargetPrincipal
		for _, entry := range []struct {
			ids        []string
			transition protocol.NotificationViewTransitionV1
			rule       protocol.NotificationRuleV1
		}{
			{transition.Delta.Entered, protocol.NotificationViewEntered, protocol.NotificationRuleViewTaskEntered},
			{transition.Delta.Left, protocol.NotificationViewLeft, protocol.NotificationRuleViewTaskLeft},
		} {
			for _, taskID := range entry.ids {
				local := pins
				local.transition = entry.transition
				matches = append(matches, match{
					rule:              entry.rule,
					recipient:         transition.Owner,
					subjectType:       protocol.NotificationSubjectViewTask,
					subject:           taskID,
					team:              input.Source.Team,
					muteTask:          taskID,
					muteView:          transition.ViewCoordinate,
					view:              local,
					unsupportedTarget: unsupported,
				})
			}
		}
	}
	return matches, nil
}

// effectivePreferences returns the recipient's signed preferences, or the
// virtual default when they have published none.
//
// The default is a real document rather than an implicit branch so its digest
// can be pinned: "derived under the default" then survives into the evidence
// instead of showing up as an absent field.
func effectivePreferences(recipient RecipientFacts, input EvaluationInput) protocol.NotificationPreferencesV1 {
	if recipient.OpenedPreferences != nil {
		return *recipient.OpenedPreferences
	}
	if recipient.Preferences != nil {
		if recipient.Preferences.Sealed != nil || recipient.Preferences.OwnerInterests != nil {
			// Interest fields include mutes, so treating an unopened payload as
			// empty would risk delivery the owner explicitly refused.
			return protocol.NotificationPreferencesV1{}
		}
		return *recipient.Preferences
	}
	preferences, err := protocol.DefaultNotificationPreferencesV1(
		input.Repository, recipient.Principal, input.Policy.Coordinate, input.Policy.EventID)
	if err != nil {
		// The default is constructed from inputs the canonicalizer already
		// proved well formed, so this cannot fail for a canonical input. An
		// empty document is the fail-closed answer if it ever does: it has no
		// routes, so it delivers nothing.
		return protocol.NotificationPreferencesV1{}
	}
	return preferences
}

func sortMatches(matches []match) {
	sort.SliceStable(matches, func(i, j int) bool {
		left, right := matches[i], matches[j]
		if left.recipient != right.recipient {
			return left.recipient < right.recipient
		}
		if left.rule != right.rule {
			return left.rule < right.rule
		}
		if left.subject != right.subject {
			return left.subject < right.subject
		}
		return left.view.coordinate < right.view.coordinate
	})
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}
