package main

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
	"github.com/spf13/cobra"

	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskfabric"
)

const triageResultSchema = "manifest.triage-command-result.v1"

// newTriageCmd is the decision surface. It is deliberately separate from
// `manifest intake`, which is where a request is submitted: submitting is the
// one act in this system a principal performs with no grant at all, and
// deciding somebody else's request is an authorized act. Two verbs that
// different should not share a command.
func newTriageCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "triage", Short: "Decide intake requests: accept, decline, merge, snooze, route"}
	cmd.PersistentFlags().Bool("json", false, "Emit a stable machine-readable JSON envelope")
	cmd.AddCommand(
		newTriageAcceptCmd(), newTriageDecisionCmd(protocol.OpTriageDecline),
		newTriageDecisionCmd(protocol.OpTriageMerge), newTriageDecisionCmd(protocol.OpTriageSnooze),
		newTriageDecisionCmd(protocol.OpTriageRoute),
	)
	return cmd
}

// triageSubject is everything a decision needs to know about the request it
// decides, read from the local index before signing.
type triageSubject struct {
	Coordinate     string
	CurrentEventID string
	Repository     string
	Policy         string
	PolicyEventID  string
	Frontier       []string
	FrontierDigest string
	State          protocol.IntakeStateV1
	LinkedTask     string
	Record         indexstore.IntakeTriageRecord
}

// resolveTriageSubject reads the intake a decision is about.
//
// The parents come from the OBSERVED frontier, not the applied one. Parenting
// onto the applied head alone would fork past a branch this workspace has
// merely failed to resolve, and the next reader would see two concurrent heads
// where the author believed there was one.
func resolveTriageSubject(cmd *cobra.Command, opts *teamPolicyIndexOptions, coordinate string) (triageSubject, error) {
	resolved := indexedReadOptions{indexDB: opts.indexDB, repoAddr: opts.repoAddr, timeout: opts.timeout, allowIncomplete: opts.allowIncomplete}
	if err := resolveIndexedReadOptions(cmd, &resolved); err != nil {
		return triageSubject{}, err
	}
	opts.indexDB, opts.repoAddr = resolved.indexDB, resolved.repoAddr
	store, err := indexsqlite.OpenReadOnly(cmd.Context(), opts.indexDB, indexsqlite.Options{})
	if err != nil {
		return triageSubject{}, exitError(exitIncomplete, fmt.Errorf("open intake index: %w", err))
	}
	defer store.Close()

	repository, err := protocol.IntakeCoordinateRepository(coordinate)
	if err != nil {
		return triageSubject{}, exitError(exitUsage, err)
	}
	if opts.repoAddr != "" && opts.repoAddr != repository {
		return triageSubject{}, exitError(exitUsage, fmt.Errorf("intake %s is not anchored in repository %s", coordinate, opts.repoAddr))
	}
	record, found, err := taskfabric.IndexstoreIntakeStateRepository{Store: store}.LoadIntakeTriage(cmd.Context(), repository, coordinate)
	if err != nil {
		return triageSubject{}, err
	}
	if !found {
		return triageSubject{}, exitError(exitIncomplete, fmt.Errorf("intake %s is not projected here; sync before deciding it", coordinate))
	}
	if !record.HasRequest {
		return triageSubject{}, exitError(exitIncomplete, fmt.Errorf("intake %s has decisions but no request revision here; deciding it would be triaging words nobody read", coordinate))
	}
	if !opts.allowIncomplete && record.Completeness != indexstore.CompletenessComplete {
		return triageSubject{}, exitError(exitIncomplete, fmt.Errorf("intake %s evidence is %s: %s", coordinate, record.Completeness, record.Reason))
	}
	subject := triageSubject{
		Coordinate: coordinate, CurrentEventID: record.CurrentEventID, Repository: repository,
		Frontier: append([]string(nil), record.ObservedFrontier...),
		State:    record.State, LinkedTask: record.LinkedTask, Record: record,
	}
	subject.FrontierDigest = protocol.FrontierDigest(subject.Frontier)
	owner, err := protocol.RepositoryCoordinateOwner(repository)
	if err != nil {
		return triageSubject{}, err
	}
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		return triageSubject{}, err
	}
	subject.Policy = fmt.Sprintf("%d:%s:%s", protocol.KindCollaborationEntity, owner, policyD)
	subject.PolicyEventID = record.AppliedPolicyEventID
	return subject, nil
}

// signTriageDecision builds and signs one decision against the subject's
// observed frontier.
func signTriageDecision(cmd *cobra.Command, op protocol.OperationName, subject triageSubject, decision protocol.IntakeDecisionV1, policy, policyEventID string, signer nip34.Signer, at time.Time) (*gonostr.Event, error) {
	decision.Intake = subject.Coordinate
	decision.IntakeEventID = subject.CurrentEventID
	event, err := nip34.BuildIntakeDecisionEvent(op, decision,
		firstNonEmpty(policy, subject.Policy), firstNonEmpty(policyEventID, subject.PolicyEventID),
		"", subject.Frontier, at)
	if err != nil {
		return nil, exitError(exitUsage, err)
	}
	if err := signTeamPolicyEvent(cmd.Context(), signer, event); err != nil {
		return nil, err
	}
	return event, nil
}

func triageTextRow(op protocol.OperationName, subject triageSubject, eventID string) string {
	state := ""
	if value, ok := protocol.IntakeDecisionState(op); ok {
		state = string(value)
	}
	return strings.Join([]string{subject.Coordinate, string(op), state, eventID}, "\t")
}

// newTriageDecisionCmd builds decline, merge, snooze, and route.
//
// They share a command builder because they are the same act with different
// content: one signed statement about one request, extending the same stream,
// under a method scope of its own. Accept is separate because it is not the
// same act -- it creates a task.
func newTriageDecisionCmd(op protocol.OperationName) *cobra.Command {
	index := defaultTeamPolicyIndexOptions()
	mutation := defaultMutationOptions()
	var policy, policyEventID, reason, note string
	var mergeIntake, mergeTask, queue string
	var snoozeUntil string

	verb := strings.TrimPrefix(string(op), "triage/")
	short := map[protocol.OperationName]string{
		protocol.OpTriageDecline: "Decline an intake request",
		protocol.OpTriageMerge:   "Merge an intake request into a surviving intake or task",
		protocol.OpTriageSnooze:  "Defer an intake request to a stated instant",
		protocol.OpTriageRoute:   "Route an intake request to a queue",
	}[op]

	cmd := &cobra.Command{
		Use: verb + " <intake-coordinate>", Short: short, Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(reason) == "" {
				return exitError(exitUsage, fmt.Errorf("--reason is required; a decision nobody explained is one nobody can report on"))
			}
			subject, err := resolveTriageSubject(cmd, &index, strings.TrimSpace(args[0]))
			if err != nil {
				return err
			}
			decision := protocol.IntakeDecisionV1{
				Reason: protocol.IntakeDecisionReasonV1(strings.TrimSpace(reason)),
				Note:   strings.TrimSpace(note),
			}
			at := time.Now().UTC()
			switch op {
			case protocol.OpTriageMerge:
				target, err := triageMergeTarget(cmd, &index, subject, mergeIntake, mergeTask)
				if err != nil {
					return err
				}
				decision.MergeTarget = target
			case protocol.OpTriageSnooze:
				until, err := parseTriageInstant(snoozeUntil)
				if err != nil {
					return err
				}
				decision.SnoozeUntil = until
			case protocol.OpTriageRoute:
				if strings.TrimSpace(queue) == "" {
					return exitError(exitUsage, fmt.Errorf("--queue is required to route a request"))
				}
				decision.RouteTarget = &protocol.IntakeRouteTargetV1{
					Type: protocol.IntakeRouteToQueue, Queue: strings.TrimSpace(queue),
				}
			}
			signer, _, err := signerFromOptions(cmd.Context(), signingOptions{}, true)
			if err != nil {
				return err
			}
			event, err := signTriageDecision(cmd, op, subject, decision, policy, policyEventID, signer, at)
			if err != nil {
				return err
			}
			operation := "triage-" + verb
			command, err := buildAgentCommand(operation, mutation, map[string]any{
				"repo_addr": subject.Repository, "decision_event": event,
				"expected_frontier_digest": subject.FrontierDigest,
			})
			if err != nil {
				return err
			}
			return runTeamPolicyCommand(cmd, teamPolicySubmission{
				schema: triageResultSchema, operation: operation, command: command,
				public:      []*gonostr.Event{event},
				textRow:     triageTextRow(op, subject, event.ID.Hex()),
				evidenceIDs: signedEventIDs(event),
			}, mutation, signer, map[string]any{
				"intake": subject.Coordinate, "intake_event_id": subject.CurrentEventID,
				"operation": string(op), "operation_id": event.ID.Hex(),
				"reason": strings.TrimSpace(reason), "decision_event": event,
			})
		},
	}
	addTeamPolicyIndexFlags(cmd, &index)
	cmd.Flags().StringVar(&policy, "policy", "", "Repository policy coordinate; defaults to the intake's own applied revision")
	cmd.Flags().StringVar(&policyEventID, "policy-event-id", "", "Exact policy revision; defaults to the intake's own applied revision")
	cmd.Flags().StringVar(&reason, "reason", "", fmt.Sprintf("Required closed reason code: one of %s", triageReasonList(op)))
	cmd.Flags().StringVar(&note, "note", "", "Optional narrative beside the reason code")
	switch op {
	case protocol.OpTriageMerge:
		cmd.Flags().StringVar(&mergeIntake, "into-intake", "", "Surviving intake coordinate")
		cmd.Flags().StringVar(&mergeTask, "into-task", "", "Surviving canonical task identifier")
	case protocol.OpTriageSnooze:
		cmd.Flags().StringVar(&snoozeUntil, "until", "", "RFC 3339 instant or Unix seconds to defer until")
	case protocol.OpTriageRoute:
		cmd.Flags().StringVar(&queue, "queue", "", "Destination queue name")
	}
	addMutationFlags(cmd, &mutation)
	return cmd
}

// newTriageAcceptCmd converts one request into a task.
//
// The task is created through the ordinary signed task-creation path: the
// caller mints the canonical ID exactly as `bd create` does, the service
// prepares the same operations and checkpoint any other task gets, and the
// acceptance is the caller's own signed decision naming it. Both travel as one
// durable group, task first and acceptance last.
func newTriageAcceptCmd() *cobra.Command {
	index := defaultTeamPolicyIndexOptions()
	mutation := defaultMutationOptions()
	var policy, policyEventID, reason, note string
	var taskID, title, description, priority, assignee, issueType, owner, queue string
	var labels []string

	cmd := &cobra.Command{
		Use: "accept <intake-coordinate>", Short: "Accept an intake request and convert it into a task", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(reason) == "" {
				reason = string(protocol.IntakeReasonActionable)
			}
			if strings.TrimSpace(title) == "" {
				return exitError(exitUsage, fmt.Errorf("--title is required; the task an acceptance creates needs one"))
			}
			if strings.TrimSpace(taskID) == "" {
				return exitError(exitUsage, fmt.Errorf("--task-id is required; the canonical identifier is minted by the client, exactly as it is for any other creation"))
			}
			subject, err := resolveTriageSubject(cmd, &index, strings.TrimSpace(args[0]))
			if err != nil {
				return err
			}
			if subject.State == protocol.IntakeStateAccepted && subject.LinkedTask != "" {
				return exitError(exitConflict, fmt.Errorf("intake %s is already accepted as %s", subject.Coordinate, subject.LinkedTask))
			}
			signer, _, err := signerFromOptions(cmd.Context(), signingOptions{}, true)
			if err != nil {
				return err
			}
			at := time.Now().UTC()
			canonicalTask := strings.TrimPrefix(strings.TrimSpace(taskID), "task:")
			event, err := signTriageDecision(cmd, protocol.OpTriageAccept, subject, protocol.IntakeDecisionV1{
				Reason:     protocol.IntakeDecisionReasonV1(strings.TrimSpace(reason)),
				Note:       strings.TrimSpace(note),
				LinkedTask: canonicalTask,
			}, policy, policyEventID, signer, at)
			if err != nil {
				return err
			}
			params := map[string]any{
				"repo_addr": subject.Repository, "accept_event": event,
				"task_id": canonicalTask, "title": strings.TrimSpace(title),
				"expected_frontier_digest": subject.FrontierDigest,
			}
			for key, value := range map[string]string{
				"description": description, "priority": priority, "assignee": assignee,
				"issue_type": issueType, "owner": owner,
				// Routing recorded a destination queue; accepting is where a
				// task exists to put in it. The queue travels through
				// `task/create`'s own parameter rather than through a second
				// enqueue command, so the task lands in the queue by the same
				// machinery every other creation uses.
				"queue": firstNonEmpty(strings.TrimSpace(queue), routedQueue(subject)),
			} {
				if trimmed := strings.TrimSpace(value); trimmed != "" {
					params[key] = trimmed
				}
			}
			if len(labels) > 0 {
				params["labels"] = labels
			}
			command, err := buildAgentCommand("triage-accept", mutation, params)
			if err != nil {
				return err
			}
			return runTeamPolicyCommand(cmd, teamPolicySubmission{
				schema: triageResultSchema, operation: "triage-accept", command: command,
				public:      []*gonostr.Event{event},
				textRow:     strings.Join([]string{subject.Coordinate, "accepted", canonicalTask, event.ID.Hex()}, "\t"),
				evidenceIDs: signedEventIDs(event),
			}, mutation, signer, map[string]any{
				"intake": subject.Coordinate, "intake_event_id": subject.CurrentEventID,
				"operation": string(protocol.OpTriageAccept), "operation_id": event.ID.Hex(),
				"task_id": canonicalTask, "accept_event": event,
			})
		},
	}
	addTeamPolicyIndexFlags(cmd, &index)
	cmd.Flags().StringVar(&policy, "policy", "", "Repository policy coordinate; defaults to the intake's own applied revision")
	cmd.Flags().StringVar(&policyEventID, "policy-event-id", "", "Exact policy revision; defaults to the intake's own applied revision")
	cmd.Flags().StringVar(&reason, "reason", string(protocol.IntakeReasonActionable), "Closed reason code for the acceptance")
	cmd.Flags().StringVar(&note, "note", "", "Optional narrative beside the reason code")
	cmd.Flags().StringVar(&taskID, "task-id", "", "Canonical task identifier the acceptance creates")
	cmd.Flags().StringVar(&title, "title", "", "Title of the task the acceptance creates")
	cmd.Flags().StringVar(&description, "description", "", "Description of the created task")
	cmd.Flags().StringVar(&priority, "priority", "", "Priority of the created task")
	cmd.Flags().StringVar(&assignee, "assignee", "", "Assignee of the created task")
	cmd.Flags().StringVar(&issueType, "issue-type", "", "Issue type of the created task")
	cmd.Flags().StringVar(&owner, "owner", "", "Owner of the created task")
	cmd.Flags().StringVar(&queue, "queue", "", "Queue the created task is placed in; defaults to the intake's routed queue")
	cmd.Flags().StringArrayVar(&labels, "label", nil, "Label on the created task; repeatable")
	addMutationFlags(cmd, &mutation)
	return cmd
}

// routedQueue reports the queue a previous routing decision named.
//
// This is where "route may enqueue" actually happens, and it happens through
// the existing machinery rather than a new one. A queue holds task IDs, and a
// routed request has no task yet -- so routing records the destination, and the
// acceptance that finally produces a task places it there through
// `task/create`'s own queue parameter. Queues stay ordered containers of work;
// they never become the triage lifecycle.
func routedQueue(subject triageSubject) string {
	if target := subject.Record.RouteTarget; target != nil {
		return target.Queue
	}
	return ""
}

// triageMergeTarget builds the discriminated survivor reference.
func triageMergeTarget(cmd *cobra.Command, index *teamPolicyIndexOptions, subject triageSubject, intakeCoordinate, task string) (*protocol.IntakeMergeTargetV1, error) {
	intakeCoordinate, task = strings.TrimSpace(intakeCoordinate), strings.TrimSpace(task)
	switch {
	case intakeCoordinate == "" && task == "":
		return nil, exitError(exitUsage, fmt.Errorf("--into-intake or --into-task is required to merge"))
	case intakeCoordinate != "" && task != "":
		return nil, exitError(exitUsage, fmt.Errorf("--into-intake and --into-task name different kinds of survivor; state one"))
	case task != "":
		return &protocol.IntakeMergeTargetV1{
			Type: protocol.IntakeMergeIntoTask, Task: strings.TrimPrefix(task, "task:"),
		}, nil
	}
	// The survivor is pinned to an exact revision, so a merge cannot be
	// inherited by different words later published at the same address.
	survivor, err := resolveTriageSubject(cmd, index, intakeCoordinate)
	if err != nil {
		return nil, err
	}
	if survivor.Coordinate == subject.Coordinate {
		return nil, exitError(exitUsage, fmt.Errorf("a request cannot survive its own merge"))
	}
	return &protocol.IntakeMergeTargetV1{
		Type: protocol.IntakeMergeIntoIntake, Intake: survivor.Coordinate, IntakeEventID: survivor.CurrentEventID,
	}, nil
}

// parseTriageInstant accepts RFC 3339 or Unix seconds.
func parseTriageInstant(value string) (int64, error) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return 0, exitError(exitUsage, fmt.Errorf("--until is required to snooze"))
	}
	if seconds, err := strconv.ParseInt(trimmed, 10, 64); err == nil {
		return seconds, nil
	}
	instant, err := time.Parse(time.RFC3339, trimmed)
	if err != nil {
		return 0, exitError(exitUsage, fmt.Errorf("--until must be RFC 3339 or Unix seconds"))
	}
	return instant.UTC().Unix(), nil
}

// triageReasonList names the reason codes one operation admits, read from the
// protocol rather than copied, so a vocabulary change cannot leave the help
// text describing a code the contract refuses.
func triageReasonList(op protocol.OperationName) string {
	var names []string
	for _, reason := range protocol.IntakeDecisionReasons() {
		for _, allowed := range protocol.IntakeDecisionReasonOperations(reason) {
			if allowed == op {
				names = append(names, string(reason))
				break
			}
		}
	}
	return strings.Join(names, ", ")
}
