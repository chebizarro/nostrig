package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
	beadspb "github.com/chebizarro/nostrig/gen/beads"
	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/chebizarro/nostrig/internal/dependency"
	"github.com/chebizarro/nostrig/internal/envutil"
	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskfabric"
	"github.com/chebizarro/nostrig/internal/taskmodel"
	"github.com/spf13/cobra"
)

const (
	exitGeneral    = 1
	exitUsage      = 2
	exitConflict   = 3
	exitNotFound   = 4
	exitTimeout    = 5
	exitRejected   = 6
	exitIncomplete = 7
	// exitHygiene reports an authoritative hygiene check failure. It is distinct
	// from exitIncomplete, which means the evidence itself could not be proven.
	exitHygiene = 8
)

type commandExitError struct {
	code int
	err  error
}

func (e *commandExitError) Error() string { return e.err.Error() }
func (e *commandExitError) Unwrap() error { return e.err }

func exitError(code int, err error) error {
	if err == nil {
		return nil
	}
	return &commandExitError{code: code, err: err}
}

func commandErrorExitCode(err error) int {
	if err == nil {
		return 0
	}
	var coded *commandExitError
	if errors.As(err, &coded) {
		return coded.code
	}
	switch cliapp.Classify(err) {
	case cliapp.ErrorUsage:
		return exitUsage
	case cliapp.ErrorConflict:
		return exitConflict
	case cliapp.ErrorNotFound:
		return exitNotFound
	case cliapp.ErrorTimeout:
		return exitTimeout
	case cliapp.ErrorRejected:
		return exitRejected
	case cliapp.ErrorIncomplete:
		return exitIncomplete
	case cliapp.ErrorHygiene:
		return exitHygiene
	case cliapp.ErrorCanceled:
		return 130
	default:
		return exitGeneral
	}
}

type taskQueryOptions struct {
	repoAddr  string
	taskIDs   []string
	authors   []string
	relays    []string
	pageSize  int
	maxPages  int
	maxEvents int
	timeout   time.Duration
}

type taskFilterOptions struct {
	statuses []string
	assignee string
	labels   []string
	queue    string
}

type mutationOptions struct {
	recipient string
	relays    []string
	timeout   time.Duration
	dryRun    bool
	noWait    bool
	// queue holds the mutation locally instead of publishing it.
	queue bool
	// queueOnOffline publishes when it can and holds the mutation only when
	// publication is provably impossible.
	queueOnOffline bool
}

// queuePolicy maps the two offline flags onto the shared policy. Explicit
// queueing wins, because an operator who asked to stay offline must never be
// surprised by a publication.
func (o mutationOptions) queuePolicy() cliapp.QueuePolicy {
	switch {
	case o.queue:
		return cliapp.QueueAlways
	case o.queueOnOffline:
		return cliapp.QueueWhenOffline
	default:
		return cliapp.QueueNever
	}
}

type taskRecordJSON struct {
	Coordinate   string                   `json:"coordinate,omitempty"`
	GrantExpires gonostr.Timestamp        `json:"grant_expires,omitempty"`
	EventID      string                   `json:"event_id,omitempty"`
	Revision     string                   `json:"revision,omitempty"`
	EvidenceIDs  []string                 `json:"evidence_ids"`
	Task         *taskmodel.IssueDocument `json:"task"`
}

type taskEnvelope struct {
	Schema string         `json:"schema"`
	Task   taskRecordJSON `json:"task"`
}

type taskListEnvelope struct {
	Schema     string                   `json:"schema"`
	Count      int                      `json:"count"`
	Tasks      []taskRecordJSON         `json:"tasks"`
	NextCursor string                   `json:"next_cursor,omitempty"`
	Evidence   indexer.TaskReadEvidence `json:"evidence"`
}

type taskReadyExplainEnvelope struct {
	Schema         string                    `json:"schema"`
	Repository     string                    `json:"repository"`
	GenerationID   string                    `json:"generation_id"`
	SnapshotToken  string                    `json:"snapshot_token"`
	PolicyRevision string                    `json:"policy_revision"`
	EvaluatedAt    time.Time                 `json:"evaluated_at"`
	Completeness   indexstore.Completeness   `json:"completeness"`
	ReadyCount     int                       `json:"ready_count"`
	ExcludedCount  int                       `json:"excluded_count"`
	Ready          []taskRecordJSON          `json:"ready"`
	Excluded       []dependency.ExcludedTask `json:"excluded"`
	Gaps           []dependency.ReadinessGap `json:"gaps"`
}

type taskReadyOptions struct {
	explain          bool
	indexDB          string
	dependencyPolicy string
	at               string
}

type fixedDependencyPolicy struct{ policy dependency.Policy }

func (p fixedDependencyPolicy) ResolveDependencyPolicy(context.Context, string) (dependency.Policy, error) {
	return p.policy, nil
}

type fixedDependencySnapshot struct{ snapshot dependency.GraphSnapshot }

func (s fixedDependencySnapshot) Load(context.Context, string) (dependency.GraphSnapshot, error) {
	return s.snapshot, nil
}

type taskWatchEnvelope struct {
	Schema    string           `json:"schema"`
	Type      string           `json:"type"`
	EventID   string           `json:"event_id,omitempty"`
	CreatedAt string           `json:"created_at,omitempty"`
	TaskID    string           `json:"task_id,omitempty"`
	Reason    string           `json:"reason,omitempty"`
	Error     string           `json:"error,omitempty"`
	Task      *taskRecordJSON  `json:"task,omitempty"`
	Tasks     []taskRecordJSON `json:"tasks,omitempty"`
}

type mutationEnvelope struct {
	Schema               string          `json:"schema"`
	Operation            string          `json:"operation"`
	DryRun               bool            `json:"dry_run"`
	Acknowledged         bool            `json:"acknowledged"`
	Ambiguous            bool            `json:"ambiguous"`
	Queued               bool            `json:"queued,omitempty"`
	QueueID              string          `json:"queue_id,omitempty"`
	QueueState           string          `json:"queue_state,omitempty"`
	CorrelationID        string          `json:"correlation_id,omitempty"`
	RequestEventID       string          `json:"request_event_id,omitempty"`
	PublishedEventID     string          `json:"published_event_id,omitempty"`
	ResponseEventID      string          `json:"response_event_id,omitempty"`
	SubmittedEvidenceIDs []string        `json:"submitted_evidence_ids"`
	EvidenceIDs          []string        `json:"evidence_ids"`
	Result               json.RawMessage `json:"result,omitempty"`
	Event                *gonostr.Event  `json:"event,omitempty"`
	Error                string          `json:"error,omitempty"`
	ErrorCode            int             `json:"error_code,omitempty"`
	ErrorData            json.RawMessage `json:"error_data,omitempty"`
}

func newTaskCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "task",
		Short: "Stable agent-facing task workflow",
	}
	cmd.PersistentFlags().Bool("json", false, "Emit the stable machine-readable JSON schema")
	cmd.AddCommand(
		newTaskGetCmd(), newTaskShowCmd(), newTaskHistoryCmd(), newTaskDiffCmd(), newTaskSearchCmd(), newTaskDuplicatesCmd(), newTaskFindDuplicatesCmd(), newTaskListCmd(), newTaskChildrenCmd(), newTaskReadyCmd(), newTaskCreateCmd(),
		newTaskAssignCmd(), newTaskClaimCmd(), newTaskReleaseCmd(), newTaskUpdateCmd(), newTaskBlockCmd(),
		newTaskCloseCmd(), newTaskLifecycleCmd("defer"), newTaskLifecycleCmd("undefer"), newTaskLifecycleCmd("reopen"),
		newTaskLifecycleCmd("archive"), newTaskLifecycleCmd("unarchive"), newTaskLifecycleCmd("pin"), newTaskLifecycleCmd("unpin"),
		newTaskLifecycleCmd("hook"), newTaskLifecycleCmd("unhook"), newTaskLifecycleCmd("duplicate"), newTaskLifecycleCmd("duplicate-merge"),
		newTaskLifecycleCmd("delete"), newTaskLifecycleCmd("restore"), newTaskLifecycleCmd("purge"), newTaskSupersedeCmd(), newTaskWatchCmd(),
		newTaskCommentCmd(), newTaskNoteCmd(),
	)
	configureBoardCommands(cmd)
	return cmd
}

func newTaskGetCmd() *cobra.Command {
	var taskID string
	opts := defaultTaskQueryOptions()
	cmd := &cobra.Command{
		Use:   "get [task-id]",
		Short: "Get one authoritative task revision",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := taskIDFromArgs(taskID, args)
			if err != nil {
				return exitError(exitUsage, err)
			}
			opts.taskIDs = []string{id}
			export, err := listTaskSnapshot(cmd.Context(), opts)
			if err != nil {
				return err
			}
			if len(export.Issues) == 0 {
				return exitError(exitNotFound, fmt.Errorf("task %s not found", id))
			}
			record, err := taskJSONRecord(export.Issues[0])
			if err != nil {
				return err
			}
			if agentJSON(cmd) {
				return writeJSON(cmd.OutOrStdout(), taskEnvelope{Schema: "nostrig.task.v1", Task: record})
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\t%s\t%s\n", record.Task.ID, record.Task.Status, record.Revision, record.Task.Title)
			return err
		},
	}
	cmd.Flags().StringVar(&taskID, "task-id", "", "Task ID (alternative to positional argument)")
	addTaskQueryFlags(cmd, &opts)
	return cmd
}

func newTaskListCmd() *cobra.Command {
	opts := defaultTaskQueryOptions()
	var filters taskFilterOptions
	var indexedFilters indexedTaskFilterOptions
	indexDB := ""
	allowIncomplete, count := false, false
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List a proven-complete authoritative task snapshot",
		RunE: func(cmd *cobra.Command, args []string) error {
			indexed := indexedReadOptions{indexDB: indexDB, repoAddr: opts.repoAddr, timeout: opts.timeout, allowIncomplete: allowIncomplete}
			if err := resolveIndexedReadOptions(cmd, &indexed); err != nil {
				return err
			}
			if strings.TrimSpace(indexed.indexDB) != "" {
				opts.repoAddr = indexed.repoAddr
				return runIndexedTaskList(cmd, opts, filters, indexedFilters, indexed.indexDB, allowIncomplete, count)
			}
			for _, flag := range []string{"status-category", "priority", "type", "parent", "label-any", "created-after", "created-before", "updated-after", "updated-before", "due-after", "due-before", "include-deleted", "sort", "desc", "limit", "cursor", "count", "allow-incomplete"} {
				if cmd.Flags().Changed(flag) {
					return exitError(exitUsage, fmt.Errorf("--%s requires --index-db", flag))
				}
			}
			export, err := listTaskSnapshot(cmd.Context(), opts)
			if err != nil {
				return err
			}
			return emitTaskList(cmd, filterIssues(export.Issues, filters), "nostrig.task-list.v1")
		},
	}
	addTaskQueryFlags(cmd, &opts)
	addTaskFilterFlags(cmd, &filters)
	addIndexedListFlags(cmd, &indexedFilters)
	cmd.Flags().StringSliceVar(&opts.taskIDs, "task-id", nil, "Exact task ID selector (repeatable)")
	cmd.Flags().StringVar(&indexDB, "index-db", indexDB, "Read-only SQLite index; defaults to environment and workspace")
	cmd.Flags().BoolVar(&allowIncomplete, "allow-incomplete", false, "Emit explicitly qualified incomplete results")
	cmd.Flags().BoolVar(&count, "count", false, "Emit only the number of matching indexed tasks")
	return cmd
}

func newTaskReadyCmd() *cobra.Command {
	opts := defaultTaskQueryOptions()
	var filters taskFilterOptions
	readyOpts := taskReadyOptions{
		dependencyPolicy: strings.TrimSpace(envutil.Get("MANIFEST_DEPENDENCY_POLICY")),
	}
	cmd := &cobra.Command{
		Use:   "ready",
		Short: "List tasks ready under legacy or proven dependency evidence",
		RunE: func(cmd *cobra.Command, args []string) error {
			indexed := indexedReadOptions{indexDB: readyOpts.indexDB, repoAddr: opts.repoAddr, timeout: opts.timeout}
			if err := resolveIndexedReadOptions(cmd, &indexed); err != nil {
				return err
			}
			if strings.TrimSpace(indexed.indexDB) != "" {
				opts.repoAddr, readyOpts.indexDB = indexed.repoAddr, indexed.indexDB
				return runIndexedTaskReady(cmd, opts, filters, readyOpts)
			}
			if readyOpts.explain {
				return exitError(exitIncomplete, fmt.Errorf("legacy relay V2 state cannot prove full V3 readiness; configure --index-db and --dependency-policy"))
			}
			export, err := listTaskSnapshot(cmd.Context(), opts)
			if err != nil {
				return err
			}
			issues := readyIssues(export.Issues)
			filters.statuses = []string{"open"}
			return emitTaskList(cmd, filterIssues(issues, filters), "nostrig.task-ready.v1")
		},
	}
	addTaskQueryFlags(cmd, &opts)
	cmd.Flags().StringSliceVar(&filters.labels, "label", nil, "Required label (repeatable)")
	cmd.Flags().StringVar(&filters.queue, "queue", "", "Only tasks in this queue")
	cmd.Flags().BoolVar(&readyOpts.explain, "explain", false, "Emit deterministic readiness exclusions and evidence")
	cmd.Flags().StringVar(&readyOpts.indexDB, "index-db", readyOpts.indexDB, "SQLite index path; defaults to environment and workspace")
	cmd.Flags().StringVar(&readyOpts.dependencyPolicy, "dependency-policy", readyOpts.dependencyPolicy, "Strict dependency policy path; defaults to MANIFEST_DEPENDENCY_POLICY")
	cmd.Flags().StringVar(&readyOpts.at, "at", "", "Evaluation time in RFC3339; defaults to command start time")
	return cmd
}

func newTaskWatchCmd() *cobra.Command {
	opts := defaultTaskQueryOptions()
	opts.timeout = 5 * time.Minute
	cmd := &cobra.Command{
		Use:   "watch",
		Short: "Emit a complete initial snapshot followed by live task changes",
		RunE: func(cmd *cobra.Command, args []string) error {
			resolved, err := resolveTaskQueryOptions(opts)
			if err != nil {
				return exitError(exitUsage, err)
			}
			watchCtx, cancel := context.WithTimeout(cmd.Context(), resolved.timeout)
			defer cancel()
			watch, err := taskfabric.WatchTaskState(watchCtx, nil, taskfabric.TaskWatchOptions{
				Relays: resolved.relays, RepoAddr: resolved.repoAddr, TaskIDs: resolved.taskIDs, Authors: resolved.authors,
				Pagination: nip34.PaginationOptions{PageSize: resolved.pageSize, MaxPages: resolved.maxPages, MaxEvents: resolved.maxEvents},
			})
			if err != nil {
				return err
			}
			defer watch.Close()
			records, err := taskJSONRecords(watch.Snapshot.Issues)
			if err != nil {
				return err
			}
			if agentJSON(cmd) {
				if err := writeJSON(cmd.OutOrStdout(), taskWatchEnvelope{Schema: "nostrig.task-watch.v1", Type: "snapshot", Tasks: records}); err != nil {
					return err
				}
			} else if _, err := fmt.Fprintf(cmd.OutOrStdout(), "snapshot\t%d task(s)\n", len(records)); err != nil {
				return err
			}
			changes, errs := watch.Changes, watch.Errors
			for changes != nil || errs != nil {
				select {
				case <-watchCtx.Done():
					reason := "interrupted"
					if errors.Is(watchCtx.Err(), context.DeadlineExceeded) {
						reason = "timeout"
					}
					if agentJSON(cmd) {
						if err := writeJSON(cmd.OutOrStdout(), taskWatchEnvelope{Schema: "nostrig.task-watch.v1", Type: "end", Reason: reason}); err != nil {
							return err
						}
					}
					if reason == "timeout" {
						return nil
					}
					return watchCtx.Err()
				case err, ok := <-errs:
					if !ok {
						errs = nil
						continue
					}
					if err != nil {
						if agentJSON(cmd) {
							if writeErr := writeJSON(cmd.OutOrStdout(), taskWatchEnvelope{Schema: "nostrig.task-watch.v1", Type: "error", Error: err.Error()}); writeErr != nil {
								return writeErr
							}
						}
						return err
					}
				case change, ok := <-changes:
					if !ok {
						changes = nil
						continue
					}
					envelope := taskWatchEnvelope{Schema: "nostrig.task-watch.v1", Type: string(change.Kind), EventID: change.EventID, TaskID: change.TaskID}
					if !change.CreatedAt.IsZero() {
						envelope.CreatedAt = change.CreatedAt.UTC().Format(time.RFC3339Nano)
					}
					if change.Issue != nil {
						record, recordErr := taskJSONRecord(change.Issue)
						if recordErr != nil {
							return recordErr
						}
						envelope.Task = &record
					}
					if agentJSON(cmd) {
						if err := writeJSON(cmd.OutOrStdout(), envelope); err != nil {
							return err
						}
					} else if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\t%s\n", change.Kind, change.TaskID, change.EventID); err != nil {
						return err
					}
				}
			}
			return nil
		},
	}
	addTaskQueryFlags(cmd, &opts)
	cmd.Flags().StringSliceVar(&opts.taskIDs, "task-id", nil, "Exact task ID selector (repeatable)")
	return cmd
}

func newTaskCreateCmd() *cobra.Command {
	var taskID, title, description, status, priority, issueType, parent, epic, assignee, repoAddr string
	var dueAt, expiresAt, design, displayAlias, provisionalAlias, displayPrefix, allocationID string
	var templateRef, templateEventID, workflowStateID string
	var labelIDs []string
	var estimatePoints int32
	var allocateDisplayID bool
	var labels, dependencies, addEdges, removeEdges, skills, specIDs []string
	opts := defaultMutationOptions()
	cmd := &cobra.Command{Use: "create", Short: "Create a task and wait for its correlated authoritative ACK", RunE: func(cmd *cobra.Command, args []string) error {
		template, templateEvent := strings.TrimSpace(templateRef), strings.TrimSpace(templateEventID)
		if (template == "") != (templateEvent == "") {
			// A coordinate alone would resolve to whatever is current, which is
			// the substitution an exact pin exists to forbid.
			return exitError(exitUsage, fmt.Errorf("--template and --template-event-id must be given together"))
		}
		if strings.TrimSpace(taskID) == "" {
			return exitError(exitUsage, fmt.Errorf("--task-id is required"))
		}
		if strings.TrimSpace(title) == "" && template == "" {
			// A template-backed create may let the pinned revision's title
			// pattern supply the title; an ordinary one must state it.
			return exitError(exitUsage, fmt.Errorf("--title is required unless --template supplies one"))
		}
		if cmd.Flags().Changed("parent") && cmd.Flags().Changed("epic") {
			return exitError(exitUsage, fmt.Errorf("--parent and deprecated --epic are mutually exclusive"))
		}
		params := map[string]any{"task_id": strings.TrimSpace(taskID), "status": strings.TrimSpace(status)}
		if trimmed := strings.TrimSpace(title); trimmed != "" {
			params["title"] = trimmed
		}
		if template != "" {
			params["template_ref"], params["template_event_id"] = template, templateEvent
		}
		if trimmed := strings.TrimSpace(workflowStateID); trimmed != "" {
			params["workflow_state_id"] = trimmed
			delete(params, "status")
		}
		if cmd.Flags().Changed("label-id") {
			canonical, err := uniqueCLIStrings("--label-id", labelIDs)
			if err != nil {
				return err
			}
			params["set_label_ids"] = canonical
		}
		for key, value := range map[string]string{"description": description, "priority": priority, "issue_type": issueType, "parent": parent, "epic": epic, "assignee": assignee, "repo_addr": repoAddr, "alias": displayAlias, "provisional_alias": provisionalAlias, "display_prefix": displayPrefix, "allocation_id": allocationID} {
			if strings.TrimSpace(value) != "" {
				params[key] = strings.TrimSpace(value)
			}
		}
		if allocateDisplayID {
			params["allocate_display_id"] = true
		}
		if values := cleanStrings(labels); len(values) > 0 {
			params["labels"] = values
		}
		if values := cleanStrings(dependencies); len(values) > 0 {
			params["depends_on"] = values
		}
		if cmd.Flags().Changed("estimate-points") {
			if estimatePoints < 0 {
				return exitError(exitUsage, fmt.Errorf("--estimate-points must be non-negative"))
			}
			params["estimate_points"] = estimatePoints
		}
		for flag, key := range map[string]string{"due-at": "due_at", "expires-at": "expires_at"} {
			if cmd.Flags().Changed(flag) {
				value, _ := cmd.Flags().GetString(flag)
				if err := validateRFC3339Flag("--"+flag, value); err != nil {
					return err
				}
				params[key] = strings.TrimSpace(value)
			}
		}
		if cmd.Flags().Changed("design") {
			if strings.TrimSpace(design) == "" {
				return exitError(exitUsage, fmt.Errorf("--design must not be empty"))
			}
			params["design"] = design
		}
		for flag, item := range map[string]struct {
			key    string
			values []string
		}{"skill": {"set_skills", skills}, "spec-id": {"set_spec_ids", specIDs}} {
			if cmd.Flags().Changed(flag) {
				canonical, err := uniqueCLIStrings("--"+flag, item.values)
				if err != nil {
					return err
				}
				params[item.key] = canonical
			}
		}
		if cmd.Flags().Changed("add-edge") {
			edges, err := edgeCLIParams(addEdges)
			if err != nil {
				return exitError(exitUsage, err)
			}
			params["add_edges"] = edges
		}
		if cmd.Flags().Changed("remove-edge") {
			params["remove_edge_ids"] = cleanStrings(removeEdges)
		}
		event, err := buildAgentCommand("task-create", opts, params)
		if err != nil {
			return err
		}
		return runAgentCommand(cmd, "task.create", event, opts, nil)
	}}
	cmd.Flags().StringVar(&taskID, "task-id", "", "Task ID (required)")
	cmd.Flags().StringVar(&title, "title", "", "Task title; required unless --template supplies one")
	cmd.Flags().StringVar(&templateRef, "template", "", "Exact issue-template coordinate to create from")
	cmd.Flags().StringVar(&templateEventID, "template-event-id", "", "Exact template revision; required with --template")
	cmd.Flags().StringVar(&workflowStateID, "workflow-state-id", "", "Configured destination state; overrides a template default")
	cmd.Flags().StringSliceVar(&labelIDs, "label-id", nil, "Configured label ID (repeatable); replaces a template default wholesale")
	cmd.Flags().StringVar(&description, "description", "", "Task description")
	cmd.Flags().StringVar(&status, "status", "open", "Initial status")
	cmd.Flags().StringVar(&priority, "priority", "", "Priority P0-P4 or P9")
	cmd.Flags().StringVar(&issueType, "type", "", "Issue type (use epic for a container)")
	cmd.Flags().StringVar(&parent, "parent", "", "Authoritative parent epic task ID or display alias")
	cmd.Flags().StringVar(&epic, "epic", "", "Deprecated alias of --parent")
	cmd.Flags().StringVar(&displayAlias, "alias", "", "Preferred permanent root display alias")
	cmd.Flags().StringVar(&provisionalAlias, "provisional-alias", "", "Imported or provisional generic alias")
	cmd.Flags().StringVar(&displayPrefix, "display-prefix", "", "Normalized prefix used for generated permanent display aliases")
	cmd.Flags().StringVar(&allocationID, "allocation-id", "", "Idempotency key for permanent display-alias allocation")
	cmd.Flags().BoolVar(&allocateDisplayID, "allocate-display-id", false, "Reserve and publish a permanent display alias")
	cmd.Flags().StringVar(&assignee, "assignee", "", "Initial assignee")
	cmd.Flags().StringVar(&repoAddr, "repo-addr", strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR")), "Canonical repository address")
	cmd.Flags().StringSliceVar(&labels, "label", nil, "Label (repeatable)")
	cmd.Flags().StringSliceVar(&dependencies, "depends-on", nil, "Dependency task ID (repeatable)")
	cmd.Flags().StringArrayVar(&addEdges, "add-edge", nil, "Add a protocol-native dependency edge JSON object (repeatable)")
	cmd.Flags().StringSliceVar(&removeEdges, "remove-edge", nil, "Remove a protocol-native dependency edge ID (repeatable)")
	cmd.Flags().Int32Var(&estimatePoints, "estimate-points", 0, "Initial non-negative estimate points")
	cmd.Flags().StringVar(&dueAt, "due-at", "", "Initial RFC3339 due date")
	cmd.Flags().StringVar(&expiresAt, "expires-at", "", "Initial RFC3339 expiry date")
	cmd.Flags().StringVar(&design, "design", "", "Initial design reference or text")
	cmd.Flags().StringSliceVar(&skills, "skill", nil, "Initial required skill (repeatable)")
	cmd.Flags().StringSliceVar(&specIDs, "spec-id", nil, "Initial specification ID (repeatable)")
	addMutationFlags(cmd, &opts)
	return cmd
}

func newTaskAssignCmd() *cobra.Command {
	var taskID, assignee, baseEventID, executionAttemptID, agentSessionID, branch string
	var leaseSeconds int
	opts := defaultMutationOptions()
	cmd := &cobra.Command{Use: "assign", Short: "Assign a task at an exact revision", RunE: func(cmd *cobra.Command, args []string) error {
		if err := requireTaskRevision(cmd, taskID, baseEventID); err != nil {
			return err
		}
		if strings.TrimSpace(assignee) == "" {
			return exitError(exitUsage, fmt.Errorf("--assignee is required"))
		}
		if leaseSeconds < 0 || leaseSeconds > 3600 {
			return exitError(exitUsage, fmt.Errorf("--lease-seconds must be between 0 and 3600"))
		}
		params := map[string]any{"task_id": taskID, "assignee": assignee, "base_event_id": baseEventID}
		if leaseSeconds > 0 {
			params["lease_seconds"] = leaseSeconds
		}
		for key, value := range map[string]string{"execution_attempt_id": executionAttemptID, "agent_session_id": agentSessionID, "branch": branch} {
			if strings.TrimSpace(value) != "" {
				params[key] = strings.TrimSpace(value)
			}
		}
		event, err := buildAgentCommand("task-assign", opts, params)
		if err != nil {
			return err
		}
		return runAgentCommand(cmd, "task.assign", event, opts, nil)
	}}
	addTaskRevisionFlags(cmd, &taskID, &baseEventID)
	cmd.Flags().StringVar(&assignee, "assignee", "", "Assignee identity (required)")
	cmd.Flags().IntVar(&leaseSeconds, "lease-seconds", 0, "Soft-grant lease window in seconds (1-3600); 0 uses the repository default_assign_lease_seconds")
	addDispatchFlags(cmd, &executionAttemptID, &agentSessionID, &branch)
	addMutationFlags(cmd, &opts)
	return cmd
}

func newTaskClaimCmd() *cobra.Command {
	var taskID, claimer, baseEventID, executionAttemptID, agentSessionID, branch string
	var leaseSeconds int
	opts := defaultMutationOptions()
	cmd := &cobra.Command{Use: "claim", Short: "Atomically claim an unassigned task revision", RunE: func(cmd *cobra.Command, args []string) error {
		if err := requireTaskRevision(cmd, taskID, baseEventID); err != nil {
			return err
		}
		params := map[string]any{"task_id": taskID, "base_event_id": baseEventID}
		if strings.TrimSpace(claimer) != "" {
			params["claimer"] = strings.TrimSpace(claimer)
		}
		if cmd.Flags().Changed("lease-seconds") {
			if leaseSeconds < 1 || leaseSeconds > 3600 {
				return exitError(exitUsage, fmt.Errorf("--lease-seconds must be between 1 and 3600"))
			}
			params["lease_seconds"] = leaseSeconds
		}
		for key, value := range map[string]string{"execution_attempt_id": executionAttemptID, "agent_session_id": agentSessionID, "branch": branch} {
			if strings.TrimSpace(value) != "" {
				params[key] = strings.TrimSpace(value)
			}
		}
		event, err := buildAgentCommand("task-claim", opts, params)
		if err != nil {
			return err
		}
		return runAgentCommand(cmd, "task.claim", event, opts, nil)
	}}
	addTaskRevisionFlags(cmd, &taskID, &baseEventID)
	cmd.Flags().StringVar(&claimer, "claimer", "", "Claiming worker ID; server derives the authorized worker when omitted")
	cmd.Flags().IntVar(&leaseSeconds, "lease-seconds", 0, "Claim lease duration in seconds; defaults to repository policy")
	addDispatchFlags(cmd, &executionAttemptID, &agentSessionID, &branch)
	addMutationFlags(cmd, &opts)
	return cmd
}

type taskUpdateFlags struct {
	taskID, baseEventID, status, assignee, title, description, priority, parent, epic string
	issueType                                                                         string
	displayAlias, provisionalAlias, displayPrefix, allocationID                       string
	statusReason, notes, checkpoint, checkpointID, checkpointStatus, reviewer         string
	executionAttemptID, attemptStatus, attemptStatusReason, attemptBranch             string
	agentSessionStatus, dueAt, expiresAt, design                                      string
	expectedFrontierDigest                                                            string
	estimatePoints                                                                    int32
	setLabels, addLabels, removeLabels, addDeps, removeDeps                           []string
	addTypedDeps, removeTypedDeps, addEdges, removeEdges                              []string
	setSkills, addSkills, removeSkills, setSpecIDs, addSpecIDs, removeSpecIDs         []string
	evidenceIDs, reviewRequirements                                                   []string
	attemptCommits, attemptPullRequests, attemptEvidenceIDs                           []string
	requestValidation, handoff                                                        bool
	clearEstimatePoints, clearDueAt, clearExpiresAt, clearDesign                      bool
	allocateDisplayID                                                                 bool
}

func newTaskReleaseCmd() *cobra.Command {
	var taskID, leaseID, baseEventID string
	opts := defaultMutationOptions()
	cmd := &cobra.Command{Use: "release", Short: "Release a coordinated task claim", RunE: func(cmd *cobra.Command, args []string) error {
		if err := requireTaskRevision(cmd, taskID, baseEventID); err != nil {
			return err
		}
		if strings.TrimSpace(leaseID) == "" {
			return exitError(exitUsage, fmt.Errorf("--lease-id is required"))
		}
		event, err := buildAgentCommand("task-release", opts, map[string]any{
			"task_id": taskID, "lease_id": strings.TrimSpace(leaseID), "base_event_id": baseEventID,
		})
		if err != nil {
			return err
		}
		return runAgentCommand(cmd, "task.release", event, opts, nil)
	}}
	addTaskRevisionFlags(cmd, &taskID, &baseEventID)
	cmd.Flags().StringVar(&leaseID, "lease-id", "", "Active coordinated lease ID (required)")
	addMutationFlags(cmd, &opts)
	return cmd
}

func newTaskUpdateCmd() *cobra.Command {
	var flags taskUpdateFlags
	opts := defaultMutationOptions()
	cmd := &cobra.Command{Use: "update", Short: "Update a task revision and optionally publish a checkpoint or handoff", RunE: func(cmd *cobra.Command, args []string) error {
		if err := requireTaskRevision(cmd, flags.taskID, flags.baseEventID); err != nil {
			return err
		}
		params, evidence, err := updateParams(cmd, flags)
		if err != nil {
			return err
		}
		event, err := buildAgentCommand("task-update", opts, params)
		if err != nil {
			return err
		}
		return runAgentCommand(cmd, "task.update", event, opts, evidence)
	}}
	addTaskUpdateFlags(cmd, &flags)
	addMutationFlags(cmd, &opts)
	return cmd
}

func newTaskBlockCmd() *cobra.Command {
	var taskID, baseEventID, reason, checkpoint string
	var evidenceIDs []string
	opts := defaultMutationOptions()
	cmd := &cobra.Command{Use: "block", Short: "Mark a task blocked with durable evidence", RunE: func(cmd *cobra.Command, args []string) error {
		if err := requireTaskRevision(cmd, taskID, baseEventID); err != nil {
			return err
		}
		if strings.TrimSpace(reason) == "" {
			return exitError(exitUsage, fmt.Errorf("--reason is required"))
		}
		evidence := cleanStrings(evidenceIDs)
		if len(evidence) == 0 {
			return exitError(exitUsage, fmt.Errorf("at least one --evidence-id is required when blocking"))
		}
		if strings.TrimSpace(checkpoint) == "" {
			checkpoint = "Blocked: " + strings.TrimSpace(reason)
		}
		params := map[string]any{
			"task_id": taskID, "base_event_id": baseEventID, "status": "blocked", "status_reason": reason,
			"blocker_description": reason, "evidence_ids": evidence, "checkpoint_summary": checkpoint,
			"checkpoint_status": "blocked", "checkpoint_evidence_ids": evidence,
		}
		event, err := buildAgentCommand("task-update", opts, params)
		if err != nil {
			return err
		}
		return runAgentCommand(cmd, "task.block", event, opts, evidence)
	}}
	addTaskRevisionFlags(cmd, &taskID, &baseEventID)
	cmd.Flags().StringVar(&reason, "reason", "", "Blocking reason (required)")
	cmd.Flags().StringVar(&checkpoint, "checkpoint", "", "Checkpoint summary; defaults to the blocking reason")
	cmd.Flags().StringSliceVar(&evidenceIDs, "evidence-id", nil, "Authoritative event, commit, URL, or external evidence ID (repeatable, required)")
	addMutationFlags(cmd, &opts)
	return cmd
}

func newTaskCloseCmd() *cobra.Command {
	var taskID, baseEventID, reason string
	var acceptanceEvidence []string
	opts := defaultMutationOptions()
	cmd := &cobra.Command{Use: "close", Short: "Close an accepted task revision", RunE: func(cmd *cobra.Command, args []string) error {
		if err := requireTaskRevision(cmd, taskID, baseEventID); err != nil {
			return err
		}
		evidence := cleanStrings(acceptanceEvidence)
		params := map[string]any{"task_id": taskID, "base_event_id": baseEventID}
		if strings.TrimSpace(reason) != "" {
			params["close_reason"] = strings.TrimSpace(reason)
		}
		if len(evidence) > 0 {
			params["acceptance_evidence_ids"] = evidence
		}
		event, err := buildAgentCommand("task-close", opts, params)
		if err != nil {
			return err
		}
		return runAgentCommand(cmd, "task.close", event, opts, evidence)
	}}
	addTaskRevisionFlags(cmd, &taskID, &baseEventID)
	cmd.Flags().StringVar(&reason, "reason", "", "Close reason")
	cmd.Flags().StringSliceVar(&acceptanceEvidence, "acceptance-evidence-id", nil, "Acceptance or validation evidence ID (repeatable)")
	addMutationFlags(cmd, &opts)
	return cmd
}

func newTaskLifecycleCmd(name string) *cobra.Command {
	var taskID, baseEventID, status, reason, deferUntil, recoverUntil, duplicateOf, ofTaskID, repoAddr string
	var expectedFrontierDigest string
	opts := defaultMutationOptions()
	use := name
	var argsValidator cobra.PositionalArgs
	if name == "duplicate" || name == "duplicate-merge" {
		use = name + " [task-id]"
		argsValidator = cobra.MaximumNArgs(1)
	}
	cmd := &cobra.Command{Use: use, Short: "Apply the task " + name + " lifecycle mutation at an exact revision", Args: argsValidator, RunE: func(cmd *cobra.Command, args []string) error {
		resolvedTaskID := strings.TrimSpace(taskID)
		if name == "duplicate" || name == "duplicate-merge" {
			var err error
			resolvedTaskID, err = taskIDFromArgs(taskID, args)
			if err != nil {
				return exitError(exitUsage, err)
			}
		}
		if err := requireTaskRevision(cmd, resolvedTaskID, baseEventID); err != nil {
			return err
		}
		params := map[string]any{}
		if strings.TrimSpace(repoAddr) != "" {
			params["repo_addr"] = strings.TrimSpace(repoAddr)
		}
		if cmd.Flags().Changed("reason") {
			params["reason"] = strings.TrimSpace(reason)
		}
		switch name {
		case "defer":
			if err := validateRFC3339Flag("--defer-until", deferUntil); err != nil {
				return err
			}
			params["defer_until"] = strings.TrimSpace(deferUntil)
		case "undefer":
			if strings.TrimSpace(status) == "" {
				return exitError(exitUsage, fmt.Errorf("--status is required"))
			}
			params["status"] = strings.TrimSpace(status)
		case "reopen":
			if cmd.Flags().Changed("status") {
				if strings.TrimSpace(status) == "" {
					return exitError(exitUsage, fmt.Errorf("--status must not be empty"))
				}
				params["status"] = strings.TrimSpace(status)
			}
		case "duplicate", "duplicate-merge":
			target, err := duplicateTargetFromFlags(ofTaskID, duplicateOf)
			if err != nil {
				return err
			}
			params["duplicate_of"] = target
		case "delete":
			if cmd.Flags().Changed("recover-until") {
				if err := validateRFC3339Flag("--recover-until", recoverUntil); err != nil {
					return err
				}
				params["recover_until"] = strings.TrimSpace(recoverUntil)
			}
		case "purge":
			if strings.TrimSpace(reason) == "" {
				return exitError(exitUsage, fmt.Errorf("--reason is required"))
			}
		default:
			switch name {
			case "archive", "unarchive", "pin", "unpin", "hook", "unhook", "restore":
			default:
				return exitError(exitUsage, fmt.Errorf("unsupported lifecycle command %q", name))
			}
		}
		// Route the lifecycle fields through the one shared mutation module so the
		// native CLI renders identically to the bd shim and carries the strict-V3
		// base a wholly-V3-only lifecycle mutation needs. base_event_id is the
		// compatibility revision, which does not move across such a write, so it
		// cannot refuse a concurrent one on its own -- the digest can. bd resolves
		// and attaches it automatically; here it is an explicit precondition flag,
		// like every other precondition this CLI takes. undefer/reopen/purge/
		// duplicate-merge also move the projected status, so base_event_id already
		// refuses their concurrent writer and WritesV3OnlyFields omits the digest.
		request := cliapp.TaskMutationRequest{
			Operation:   "task-" + name,
			TaskID:      resolvedTaskID,
			BaseEventID: strings.TrimSpace(baseEventID),
			Fields:      params,
		}
		if cliapp.WritesV3OnlyFields(request) {
			request.ExpectedFrontierDigest = strings.TrimSpace(expectedFrontierDigest)
		}
		commandParams, err := cliapp.TaskParams(request)
		if err != nil {
			return err
		}
		event, err := buildAgentCommand("task-"+name, opts, commandParams)
		if err != nil {
			return err
		}
		return runAgentCommand(cmd, "task."+name, event, opts, nil)
	}}
	addTaskRevisionFlags(cmd, &taskID, &baseEventID)
	cmd.Flags().StringVar(&repoAddr, "repo-addr", "", "Optional repository assertion")
	if cliapp.WritesV3OnlyFields(cliapp.TaskMutationRequest{Operation: "task-" + name}) {
		cmd.Flags().StringVar(&expectedFrontierDigest, "expected-frontier-digest", "",
			"Strict-V3 base: the causal frontier digest this revision is built on. Sent with "+
				"--base-event-id so a concurrent writer of the same V3-only state is refused, which "+
				"base_event_id alone cannot do because the compatibility revision does not move across "+
				"this write.")
	}
	switch name {
	case "defer":
		cmd.Flags().StringVar(&deferUntil, "defer-until", "", "Future RFC3339 deferral deadline (required)")
		cmd.Flags().StringVar(&reason, "reason", "", "Deferral reason")
	case "undefer":
		cmd.Flags().StringVar(&status, "status", "", "Non-terminal destination status (required)")
		cmd.Flags().StringVar(&reason, "reason", "", "Lifecycle reason")
	case "reopen":
		cmd.Flags().StringVar(&status, "status", "open", "Non-terminal destination status")
		cmd.Flags().StringVar(&reason, "reason", "", "Reopen reason")
	case "archive", "unarchive", "restore":
		cmd.Flags().StringVar(&reason, "reason", "", "Lifecycle reason")
	case "duplicate", "duplicate-merge":
		cmd.Flags().StringVar(&ofTaskID, "of", "", "Canonical duplicate target task ID (preferred)")
		cmd.Flags().StringVar(&duplicateOf, "duplicate-of", "", "Deprecated compatibility alias for --of")
		cmd.Flags().StringVar(&reason, "reason", "", "Duplicate reason")
	case "delete":
		cmd.Flags().StringVar(&recoverUntil, "recover-until", "", "Optional future RFC3339 recovery deadline")
		cmd.Flags().StringVar(&reason, "reason", "", "Deletion reason")
	case "purge":
		cmd.Flags().StringVar(&reason, "reason", "", "Purge reason (required)")
	}
	addMutationFlags(cmd, &opts)
	return cmd
}

func duplicateTargetFromFlags(preferred, legacy string) (string, error) {
	preferred = strings.TrimPrefix(strings.TrimSpace(preferred), "task:")
	legacy = strings.TrimPrefix(strings.TrimSpace(legacy), "task:")
	if preferred != "" && legacy != "" && preferred != legacy {
		return "", exitError(exitUsage, fmt.Errorf("--of and --duplicate-of must identify the same task"))
	}
	if preferred != "" {
		return preferred, nil
	}
	if legacy != "" {
		return legacy, nil
	}
	return "", exitError(exitUsage, fmt.Errorf("--of or --duplicate-of is required"))
}

func newTaskSupersedeCmd() *cobra.Command {
	var taskID, baseEventID, replacementTaskID, withTaskID, replacementBaseEventID, reason, repoAddr string
	var expectedPrimaryFrontier, expectedReplacementFrontier string
	opts := defaultMutationOptions()
	cmd := &cobra.Command{
		Use: "supersede OLD --with NEW", Short: "Durably supersede and close one exact task revision with another",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			oldID, err := taskIDFromArgs(taskID, args)
			if err != nil {
				return exitError(exitUsage, err)
			}
			replacement := strings.TrimPrefix(strings.TrimSpace(replacementTaskID), "task:")
			with := strings.TrimPrefix(strings.TrimSpace(withTaskID), "task:")
			if replacement != "" && with != "" && replacement != with {
				return exitError(exitUsage, fmt.Errorf("--with and --replacement-task-id must identify the same task"))
			}
			if replacement == "" {
				replacement = with
			}
			if replacement == "" {
				return exitError(exitUsage, fmt.Errorf("--with is required"))
			}
			if oldID == replacement {
				return exitError(exitUsage, fmt.Errorf("old and replacement task IDs must be distinct"))
			}
			for flag, value := range map[string]string{"--base-event-id": baseEventID, "--replacement-base-event-id": replacementBaseEventID} {
				if strings.TrimSpace(value) == "" {
					return exitError(exitUsage, fmt.Errorf("%s is required", flag))
				}
				if _, err := gonostr.IDFromHex(strings.TrimSpace(value)); err != nil {
					return exitError(exitUsage, fmt.Errorf("invalid %s: %w", flag, err))
				}
			}
			// The two strict-V3 bases are a pair. This CLI takes every
			// precondition as an explicit flag, so unlike bd it cannot resolve
			// the missing half itself -- a caller that passes one and not the
			// other is told here, before signing, rather than being refused by
			// the coordinator afterwards (nostrig-jarc).
			primaryFrontier := strings.TrimSpace(expectedPrimaryFrontier)
			replacementFrontier := strings.TrimSpace(expectedReplacementFrontier)
			if (primaryFrontier == "") != (replacementFrontier == "") {
				return exitError(exitUsage, fmt.Errorf(
					"--expected-primary-frontier-digest and --expected-replacement-frontier-digest are a pair: "+
						"supersede links two tasks, and citing one frontier without the other protects one "+
						"task and leaves the other silently unprotected"))
			}
			params := map[string]any{
				"task_id": oldID, "base_event_id": strings.TrimSpace(baseEventID),
				"replacement_task_id": replacement, "replacement_base_event_id": strings.TrimSpace(replacementBaseEventID),
			}
			if primaryFrontier != "" {
				params["expected_primary_frontier_digest"] = primaryFrontier
				params["expected_replacement_frontier_digest"] = replacementFrontier
			}
			if strings.TrimSpace(reason) != "" {
				params["reason"] = strings.TrimSpace(reason)
			}
			if strings.TrimSpace(repoAddr) != "" {
				params["repo_addr"] = strings.TrimSpace(repoAddr)
			}
			event, err := buildAgentCommand("task-supersede", opts, params)
			if err != nil {
				return err
			}
			return runAgentCommand(cmd, "task.supersede", event, opts, nil)
		},
	}
	cmd.Flags().StringVar(&taskID, "task-id", "", "Old task ID (alternative to positional OLD)")
	cmd.Flags().StringVar(&withTaskID, "with", "", "Replacement task ID (required)")
	cmd.Flags().StringVar(&replacementTaskID, "replacement-task-id", "", "Replacement task ID (alias for --with)")
	cmd.Flags().StringVar(&baseEventID, "base-event-id", "", "Exact old-task canonical event ID precondition (required)")
	cmd.Flags().StringVar(&replacementBaseEventID, "replacement-base-event-id", "", "Exact replacement-task canonical event ID precondition (required)")
	cmd.Flags().StringVar(&expectedPrimaryFrontier, "expected-primary-frontier-digest", "",
		"Strict-V3 base for the superseded task; required together with --expected-replacement-frontier-digest")
	cmd.Flags().StringVar(&expectedReplacementFrontier, "expected-replacement-frontier-digest", "",
		"Strict-V3 base for the replacement task; required together with --expected-primary-frontier-digest")
	cmd.Flags().StringVar(&repoAddr, "repo-addr", "", "Optional same-repository assertion")
	cmd.Flags().StringVar(&reason, "reason", "", "Supersede reason")
	addMutationFlags(cmd, &opts)
	return cmd
}

func validateRFC3339Flag(name, value string) error {
	if strings.TrimSpace(value) == "" {
		return exitError(exitUsage, fmt.Errorf("%s is required", name))
	}
	if _, err := time.Parse(time.RFC3339, strings.TrimSpace(value)); err != nil {
		return exitError(exitUsage, fmt.Errorf("%s must be RFC3339: %w", name, err))
	}
	return nil
}

func uniqueCLIStrings(flag string, values []string) ([]string, error) {
	out := make([]string, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		canonical := strings.TrimSpace(value)
		if canonical == "" || canonical != value {
			return nil, exitError(exitUsage, fmt.Errorf("%s values must be non-empty canonical strings", flag))
		}
		if _, duplicate := seen[canonical]; duplicate {
			return nil, exitError(exitUsage, fmt.Errorf("%s contains duplicate value %q", flag, canonical))
		}
		seen[canonical] = struct{}{}
		out = append(out, canonical)
	}
	return out, nil
}

func newAgentQueueListCmd() *cobra.Command {
	var repoAddr, queue string
	opts := defaultMutationOptions()
	cmd := &cobra.Command{Use: "list", Short: "List an authoritative queue with a correlated response", RunE: func(cmd *cobra.Command, args []string) error {
		if strings.TrimSpace(repoAddr) == "" {
			return exitError(exitUsage, fmt.Errorf("--repo-addr is required"))
		}
		event, err := buildAgentCommand("queue-list", opts, map[string]any{"repo_addr": repoAddr, "queue": queue})
		if err != nil {
			return err
		}
		return runAgentCommand(cmd, "queue.list", event, opts, nil)
	}}
	cmd.Flags().StringVar(&repoAddr, "repo-addr", strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR")), "Canonical repository address (required)")
	cmd.Flags().StringVar(&queue, "queue", "backlog", "Queue name")
	cmd.Flags().Bool("json", false, "Emit the stable machine-readable JSON schema")
	addMutationFlags(cmd, &opts)
	return cmd
}

func newQueueClaimNextCmd() *cobra.Command {
	var repoAddr, queue, baseEventID string
	var leaseSeconds int
	opts := defaultMutationOptions()
	cmd := &cobra.Command{Use: "claim-next", Short: "Atomically reserve the next available queue task", RunE: func(cmd *cobra.Command, args []string) error {
		if strings.TrimSpace(repoAddr) == "" || !cmd.Flags().Changed("base-event-id") {
			return exitError(exitUsage, fmt.Errorf("--repo-addr and --base-event-id are required"))
		}
		if strings.TrimSpace(baseEventID) != "" {
			if _, err := gonostr.IDFromHex(strings.TrimSpace(baseEventID)); err != nil {
				return exitError(exitUsage, fmt.Errorf("invalid --base-event-id: %w", err))
			}
		}
		if leaseSeconds < 1 || leaseSeconds > 3600 {
			return exitError(exitUsage, fmt.Errorf("--lease-seconds must be between 1 and 3600"))
		}
		params := map[string]any{"repo_addr": repoAddr, "queue": queue, "base_event_id": baseEventID, "lease_seconds": int(leaseSeconds)}
		event, err := buildAgentCommand("queue-claim-next", opts, params)
		if err != nil {
			return err
		}
		return runAgentCommand(cmd, "queue.claim-next", event, opts, nil)
	}}
	cmd.Flags().StringVar(&repoAddr, "repo-addr", strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR")), "Canonical repository address (required)")
	cmd.Flags().StringVar(&queue, "queue", "backlog", "Queue name")
	cmd.Flags().StringVar(&baseEventID, "base-event-id", "", "Current queue event ID (required; pass an explicit empty value for an absent queue)")
	cmd.Flags().IntVar(&leaseSeconds, "lease-seconds", 300, "Reservation lease duration in seconds (1-3600)")
	cmd.Flags().Bool("json", false, "Emit the stable machine-readable JSON schema")
	addMutationFlags(cmd, &opts)
	return cmd
}

func defaultTaskQueryOptions() taskQueryOptions {
	return taskQueryOptions{pageSize: 500, maxPages: 1000, maxEvents: 100000, timeout: 30 * time.Second}
}

func addTaskQueryFlags(cmd *cobra.Command, opts *taskQueryOptions) {
	cmd.Flags().StringVar(&opts.repoAddr, "repo-addr", strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR")), "Canonical repository selector; defaults to MANIFEST_REPO_ADDR")
	cmd.Flags().StringSliceVar(&opts.authors, "author", nil, "Trusted canonical author pubkey (repeatable; defaults to MANIFEST_CANONICAL_AUTHORS)")
	cmd.Flags().StringSliceVar(&opts.relays, "relay", nil, "Relay WebSocket URL (repeatable; defaults to NOSTR_RELAY(S))")
	cmd.Flags().IntVar(&opts.pageSize, "page-size", opts.pageSize, "Relay pagination page size")
	cmd.Flags().IntVar(&opts.maxPages, "max-pages", opts.maxPages, "Maximum pages before an explicit incomplete-query error")
	cmd.Flags().IntVar(&opts.maxEvents, "max-events", opts.maxEvents, "Maximum events before an explicit incomplete-query error")
	cmd.Flags().DurationVar(&opts.timeout, "timeout", opts.timeout, "Bound for the complete query or watch")
}

func addTaskFilterFlags(cmd *cobra.Command, opts *taskFilterOptions) {
	cmd.Flags().StringSliceVar(&opts.statuses, "status", nil, "Status filter (repeatable)")
	cmd.Flags().StringVar(&opts.assignee, "assignee", "", "Assignee filter")
	cmd.Flags().StringSliceVar(&opts.labels, "label", nil, "Required label (repeatable)")
	cmd.Flags().StringVar(&opts.queue, "queue", "", "Queue filter")
}

func resolveTaskQueryOptions(opts taskQueryOptions) (taskQueryOptions, error) {
	opts.repoAddr = strings.TrimSpace(opts.repoAddr)
	opts.relays = relaysWithEnv(opts.relays)
	if len(opts.authors) == 0 {
		opts.authors = splitEnvList(envutil.Get("MANIFEST_CANONICAL_AUTHORS"))
	}
	opts.authors = cleanStrings(opts.authors)
	opts.taskIDs = cleanStrings(opts.taskIDs)
	if opts.repoAddr == "" && len(opts.taskIDs) == 0 {
		return opts, fmt.Errorf("--repo-addr or at least one --task-id is required")
	}
	if len(opts.relays) == 0 {
		return opts, fmt.Errorf("at least one --relay or NOSTR_RELAY is required")
	}
	if len(opts.authors) == 0 {
		return opts, fmt.Errorf("at least one --author or MANIFEST_CANONICAL_AUTHORS is required")
	}
	if opts.pageSize <= 0 || opts.maxPages <= 0 || opts.maxEvents <= 0 || opts.timeout <= 0 {
		return opts, fmt.Errorf("query bounds and --timeout must be positive")
	}
	return opts, nil
}

func listTaskSnapshot(parent context.Context, opts taskQueryOptions) (*beadspb.Export, error) {
	resolved, err := resolveTaskQueryOptions(opts)
	if err != nil {
		return nil, exitError(exitUsage, err)
	}
	ctx, cancel := context.WithTimeout(parent, resolved.timeout)
	defer cancel()
	return taskfabric.ListTaskState(ctx, nil, taskfabric.TaskListOptions{
		Relays: resolved.relays, RepoAddr: resolved.repoAddr, TaskIDs: resolved.taskIDs, Authors: resolved.authors,
		Pagination: nip34.PaginationOptions{PageSize: resolved.pageSize, MaxPages: resolved.maxPages, MaxEvents: resolved.maxEvents},
	})
}

func taskIDFromArgs(flag string, args []string) (string, error) {
	flag = strings.TrimPrefix(strings.TrimSpace(flag), "task:")
	if flag != "" && len(args) > 0 {
		return "", fmt.Errorf("provide a task ID either positionally or with --task-id, not both")
	}
	if flag != "" {
		return flag, nil
	}
	if len(args) == 1 && strings.TrimSpace(args[0]) != "" {
		return strings.TrimPrefix(strings.TrimSpace(args[0]), "task:"), nil
	}
	return "", fmt.Errorf("task ID is required")
}

func taskJSONRecord(issue *beadspb.Issue) (taskRecordJSON, error) {
	doc, err := taskmodel.FromProto(issue)
	if err != nil {
		return taskRecordJSON{}, err
	}
	eventID := ""
	if doc.Metadata != nil {
		eventID = strings.TrimSpace(doc.Metadata["nostr.id"])
	}
	return taskRecordJSON{EventID: eventID, Revision: eventID, EvidenceIDs: issueEvidenceIDs(issue), Task: doc}, nil
}

func taskJSONRecords(issues []*beadspb.Issue) ([]taskRecordJSON, error) {
	out := make([]taskRecordJSON, 0, len(issues))
	for _, issue := range issues {
		if issue == nil {
			continue
		}
		record, err := taskJSONRecord(issue)
		if err != nil {
			return nil, err
		}
		out = append(out, record)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Task.ID < out[j].Task.ID })
	return out, nil
}

func emitTaskList(cmd *cobra.Command, issues []*beadspb.Issue, schema string) error {
	records, err := taskJSONRecords(issues)
	if err != nil {
		return err
	}
	if agentJSON(cmd) {
		return writeJSON(cmd.OutOrStdout(), taskListEnvelope{Schema: schema, Count: len(records), Tasks: records})
	}
	for _, record := range records {
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\t%s\t%s\n", record.Task.ID, record.Task.Status, record.Revision, record.Task.Title); err != nil {
			return err
		}
	}
	return nil
}

func runIndexedTaskReady(cmd *cobra.Command, opts taskQueryOptions, filters taskFilterOptions, readyOpts taskReadyOptions) error {
	evaluatedAt, err := readinessEvaluationTime(readyOpts.at)
	if err != nil {
		return exitError(exitUsage, err)
	}
	repository := strings.TrimSpace(opts.repoAddr)
	if repository == "" {
		return exitError(exitUsage, fmt.Errorf("--repo-addr is required for index-backed readiness"))
	}
	policyPath := strings.TrimSpace(readyOpts.dependencyPolicy)
	if policyPath == "" {
		return exitError(exitIncomplete, fmt.Errorf("--dependency-policy or MANIFEST_DEPENDENCY_POLICY is required for index-backed readiness"))
	}
	if opts.timeout <= 0 {
		return exitError(exitUsage, fmt.Errorf("--timeout must be positive"))
	}
	// Policy loading is shared so manifest and bd bind identical rules to a
	// repository; the error strings and incomplete classification are unchanged.
	policy, err := cliapp.LoadDependencyPolicy(policyPath, repository)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(cmd.Context(), opts.timeout)
	defer cancel()
	store, err := indexsqlite.OpenReadOnly(ctx, strings.TrimSpace(readyOpts.indexDB), indexsqlite.Options{})
	if err != nil {
		return exitError(exitIncomplete, fmt.Errorf("open readiness index: %w", err))
	}
	defer store.Close()
	// Graph loading and readiness evaluation are shared, so the native ready
	// set and the compatibility one are always computed the same way over one
	// generation-consistent snapshot.
	runtime := cliapp.NewRuntime(cliapp.Dependencies{})
	snapshot, err := runtime.LoadGraph(ctx, store, cliapp.GraphRequest{Repository: repository, Policy: policy})
	if err != nil {
		return err
	}
	result, err := runtime.EvaluateReadiness(ctx, cliapp.ReadinessRequest{
		Repository: repository, Policy: policy, Snapshot: snapshot, EvaluatedAt: evaluatedAt,
	})
	if err != nil {
		return err
	}
	records, err := indexedReadyRecords(snapshot, result, filters)
	if err != nil {
		return exitError(exitIncomplete, err)
	}
	if !readyOpts.explain {
		if agentJSON(cmd) {
			return writeJSON(cmd.OutOrStdout(), taskListEnvelope{Schema: "nostrig.task-ready.v1", Count: len(records), Tasks: records})
		}
		return emitTaskRecordsText(cmd.OutOrStdout(), records)
	}
	envelope := taskReadyExplainEnvelope{
		Schema: "nostrig.task-ready-explain.v1", Repository: result.Repository,
		GenerationID: result.GenerationID, SnapshotToken: result.SnapshotToken, PolicyRevision: result.PolicyRevision,
		EvaluatedAt: result.EvaluatedAt, Completeness: result.Completeness,
		ReadyCount: len(records), ExcludedCount: len(result.Excluded),
		Ready: records, Excluded: result.Excluded, Gaps: result.Gaps,
	}
	if agentJSON(cmd) {
		return writeJSON(cmd.OutOrStdout(), envelope)
	}
	if err := emitTaskRecordsText(cmd.OutOrStdout(), records); err != nil {
		return err
	}
	for _, excluded := range result.Excluded {
		for _, reason := range excluded.Reasons {
			if _, err := fmt.Fprintf(cmd.OutOrStdout(), "excluded\t%s\t%s\t%s\t%s\t%s\t%s\n",
				excluded.TaskID, reason.Code, reason.Relation, reason.EdgeID, reason.Target, reason.Detail); err != nil {
				return err
			}
		}
	}
	return nil
}

func readinessEvaluationTime(value string) (time.Time, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Now().UTC(), nil
	}
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid --at RFC3339 timestamp: %w", err)
	}
	return parsed.UTC(), nil
}

func indexedReadyRecords(snapshot dependency.GraphSnapshot, result dependency.ReadinessResult, filters taskFilterOptions) ([]taskRecordJSON, error) {
	tasks := make(map[string]dependency.GraphTask, len(snapshot.Tasks))
	for _, task := range snapshot.Tasks {
		tasks[task.TaskID] = task
	}
	records := make([]taskRecordJSON, 0, len(result.Ready))
	for _, ready := range result.Ready {
		task, found := tasks[ready.TaskID]
		if !found {
			return nil, fmt.Errorf("ready task %s is absent from the graph snapshot", ready.TaskID)
		}
		issue, err := materializer.ProjectV3ToV2(task.State)
		if err != nil {
			return nil, fmt.Errorf("project ready task %s: %w", ready.TaskID, err)
		}
		if len(filterIssues([]*beadspb.Issue{issue}, filters)) == 0 {
			continue
		}
		doc, err := taskmodel.FromProto(issue)
		if err != nil {
			return nil, err
		}
		records = append(records, taskRecordJSON{
			EventID: "", Revision: task.ProjectionRevision,
			EvidenceIDs: issueEvidenceIDs(issue), Task: doc,
		})
	}
	sort.Slice(records, func(i, j int) bool { return records[i].Task.ID < records[j].Task.ID })
	return records, nil
}

func emitTaskRecordsText(w io.Writer, records []taskRecordJSON) error {
	for _, record := range records {
		if _, err := fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", record.Task.ID, record.Task.Status, record.Revision, record.Task.Title); err != nil {
			return err
		}
	}
	return nil
}

func filterIssues(issues []*beadspb.Issue, filters taskFilterOptions) []*beadspb.Issue {
	statuses, labels := cleanStrings(filters.statuses), cleanStrings(filters.labels)
	out := make([]*beadspb.Issue, 0, len(issues))
	for _, issue := range issues {
		if issue == nil {
			continue
		}
		if len(statuses) > 0 && !containsFold(statuses, nip34.StatusString(issue.Status)) {
			continue
		}
		if strings.TrimSpace(filters.assignee) != "" && issue.Assignee != strings.TrimSpace(filters.assignee) {
			continue
		}
		if strings.TrimSpace(filters.queue) != "" && issue.Queue != strings.TrimSpace(filters.queue) {
			continue
		}
		if !containsAll(issue.Labels, labels) {
			continue
		}
		out = append(out, issue)
	}
	return out
}

func readyIssues(issues []*beadspb.Issue) []*beadspb.Issue {
	byID := make(map[string]*beadspb.Issue, len(issues))
	openParents := make(map[string]bool)
	for _, issue := range issues {
		if issue != nil {
			byID[issue.Id] = issue
			if issue.Epic != "" && issue.Status != beadspb.Status_STATUS_CLOSED {
				openParents[issue.Epic] = true
			}
		}
	}
	out := make([]*beadspb.Issue, 0, len(issues))
	for _, issue := range issues {
		if issue == nil || issue.Status != beadspb.Status_STATUS_OPEN || strings.TrimSpace(issue.Assignee) != "" ||
			protocol.IsEpicIssueType(issue.IssueType) || openParents[issue.Id] {
			continue
		}
		ready := true
		for _, dependency := range blockingDependencyIDs(issue) {
			dep := byID[strings.TrimPrefix(strings.TrimSpace(dependency), "task:")]
			if dep == nil || dep.Status != beadspb.Status_STATUS_CLOSED {
				ready = false
				break
			}
		}
		if ready {
			out = append(out, issue)
		}
	}
	return out
}

func blockingDependencyIDs(issue *beadspb.Issue) []string {
	if issue == nil {
		return nil
	}
	if len(issue.Dependencies) == 0 {
		return cleanStrings(issue.DependsOn)
	}
	ids := make([]string, 0, len(issue.Dependencies))
	for _, dependency := range issue.Dependencies {
		if dependency == nil || (dependency.Type != "blocks" && dependency.Type != "blocked-by") {
			continue
		}
		ids = append(ids, dependency.DependsOnId)
	}
	return cleanStrings(ids)
}

func defaultMutationOptions() mutationOptions { return mutationOptions{timeout: 30 * time.Second} }

func addMutationFlags(cmd *cobra.Command, opts *mutationOptions) {
	cmd.Flags().StringVar(&opts.recipient, "recipient", strings.TrimSpace(envutil.Get("MANIFEST_RECIPIENT")), "ContextVM server pubkey; defaults to MANIFEST_RECIPIENT")
	cmd.Flags().StringSliceVar(&opts.relays, "relay", nil, "Relay WebSocket URL (repeatable; defaults to NOSTR_RELAY(S))")
	cmd.Flags().DurationVar(&opts.timeout, "response-timeout", opts.timeout, "Bound for publish and the correlated response")
	cmd.Flags().BoolVar(&opts.noWait, "no-wait", false, "Return after relay acceptance instead of waiting for the correlated authoritative response")
	cmd.Flags().BoolVar(&opts.dryRun, "dry-run", false, "Print the command plan without publishing; memory operations are signed locally")
	// `queue list` and `queue claim-next` already own --queue as the name of an
	// authoritative queue. Both are online-only operations that the registry
	// refuses to queue offline anyway, so the offline flag is simply not
	// registered there rather than colliding with a flag operators already use.
	if cmd.Flags().Lookup("queue") == nil {
		cmd.Flags().BoolVar(&opts.queue, "queue", false, "Sign and durably queue the mutation locally without contacting any relay")
	}
	cmd.Flags().BoolVar(&opts.queueOnOffline, "queue-on-offline", false, "Publish when possible; queue locally only when no relay accepted the request")
}

func requireTaskRevision(cmd *cobra.Command, taskID, baseEventID string) error {
	if strings.TrimSpace(taskID) == "" || !cmd.Flags().Changed("base-event-id") || strings.TrimSpace(baseEventID) == "" {
		return exitError(exitUsage, fmt.Errorf("--task-id and a non-empty --base-event-id are required"))
	}
	if _, err := gonostr.IDFromHex(strings.TrimSpace(baseEventID)); err != nil {
		return exitError(exitUsage, fmt.Errorf("invalid --base-event-id: %w", err))
	}
	return nil
}

func addTaskRevisionFlags(cmd *cobra.Command, taskID, baseEventID *string) {
	cmd.Flags().StringVar(taskID, "task-id", "", "Task ID (required)")
	cmd.Flags().StringVar(baseEventID, "base-event-id", "", "Exact canonical task event ID precondition (required)")
}

func addDispatchFlags(cmd *cobra.Command, executionAttemptID, agentSessionID, branch *string) {
	cmd.Flags().StringVar(executionAttemptID, "execution-attempt-id", "", "Durable execution attempt ID; server derives one when omitted")
	cmd.Flags().StringVar(agentSessionID, "agent-session-id", "", "ContextVM worker session ID")
	cmd.Flags().StringVar(branch, "branch", "", "Worker branch associated with this dispatch")
}

func addTaskUpdateFlags(cmd *cobra.Command, f *taskUpdateFlags) {
	addTaskRevisionFlags(cmd, &f.taskID, &f.baseEventID)
	cmd.Flags().StringVar(&f.status, "status", "", "New task status")
	cmd.Flags().StringVar(&f.assignee, "assignee", "", "New assignee; empty clears it")
	cmd.Flags().StringVar(&f.title, "title", "", "New title")
	cmd.Flags().StringVar(&f.description, "description", "", "New description")
	cmd.Flags().StringVar(&f.priority, "priority", "", "New priority")
	cmd.Flags().StringVar(&f.issueType, "type", "", "New issue type; empty clears it")
	cmd.Flags().StringVar(&f.parent, "parent", "", "Authoritative parent epic task ID or display alias; empty clears it")
	cmd.Flags().StringVar(&f.epic, "epic", "", "Deprecated alias of --parent; empty clears it")
	cmd.Flags().StringVar(&f.displayAlias, "alias", "", "Preferred permanent root display alias")
	cmd.Flags().StringVar(&f.provisionalAlias, "provisional-alias", "", "Add an imported or provisional generic alias")
	cmd.Flags().StringVar(&f.displayPrefix, "display-prefix", "", "Normalized prefix used for generated permanent display aliases")
	cmd.Flags().StringVar(&f.allocationID, "allocation-id", "", "Idempotency key for permanent display-alias allocation")
	cmd.Flags().BoolVar(&f.allocateDisplayID, "allocate-display-id", false, "Reserve and publish a permanent display alias")
	cmd.Flags().StringVar(&f.statusReason, "status-reason", "", "Durable status reason")
	cmd.Flags().StringVar(&f.notes, "notes", "", "Durable notes or handoff details")
	cmd.Flags().StringSliceVar(&f.setLabels, "set-label", nil, "Replace labels (repeatable)")
	cmd.Flags().StringSliceVar(&f.addLabels, "add-label", nil, "Add a label (repeatable)")
	cmd.Flags().StringSliceVar(&f.removeLabels, "remove-label", nil, "Remove a label (repeatable)")
	cmd.Flags().StringSliceVar(&f.addDeps, "add-dep", nil, "Add blocks dependency task ID (repeatable)")
	cmd.Flags().StringSliceVar(&f.removeDeps, "remove-dep", nil, "Remove blocks dependency task ID (repeatable)")
	cmd.Flags().StringSliceVar(&f.addTypedDeps, "add-typed-dep", nil, "Add typed dependency as TYPE:TASK_ID (repeatable)")
	cmd.Flags().StringSliceVar(&f.removeTypedDeps, "remove-typed-dep", nil, "Remove typed dependency as TYPE:TASK_ID (repeatable)")
	cmd.Flags().StringArrayVar(&f.addEdges, "add-edge", nil, "Add a protocol-native dependency edge JSON object (repeatable)")
	cmd.Flags().StringSliceVar(&f.removeEdges, "remove-edge", nil, "Remove a protocol-native dependency edge ID (repeatable)")
	cmd.Flags().StringVar(&f.checkpoint, "checkpoint", "", "Append a durable checkpoint summary")
	cmd.Flags().StringVar(&f.checkpointID, "checkpoint-id", "", "Checkpoint ID; server derives one from the command event when omitted")
	cmd.Flags().StringVar(&f.checkpointStatus, "checkpoint-status", "progress", "Checkpoint status")
	cmd.Flags().BoolVar(&f.handoff, "handoff", false, "Record the checkpoint as a durable session handoff")
	cmd.Flags().StringSliceVar(&f.evidenceIDs, "evidence-id", nil, "Authoritative event, commit, URL, or external evidence ID (repeatable)")
	cmd.Flags().BoolVar(&f.requestValidation, "request-validation", false, "Set review state to requested")
	cmd.Flags().StringVar(&f.reviewer, "reviewer", "", "Requested reviewer identity")
	cmd.Flags().StringSliceVar(&f.reviewRequirements, "review-requirement", nil, "Validation requirement (repeatable)")
	cmd.Flags().StringVar(&f.executionAttemptID, "execution-attempt-id", "", "Execution attempt to update; latest owned attempt when omitted")
	cmd.Flags().StringVar(&f.attemptStatus, "attempt-status", "", "Execution attempt status: running, blocked, completed, failed, or cancelled")
	cmd.Flags().StringVar(&f.attemptStatusReason, "attempt-status-reason", "", "Durable execution attempt status reason")
	cmd.Flags().StringVar(&f.attemptBranch, "attempt-branch", "", "Execution attempt branch")
	cmd.Flags().StringSliceVar(&f.attemptCommits, "attempt-commit", nil, "Commit recorded on the execution attempt (repeatable)")
	cmd.Flags().StringSliceVar(&f.attemptPullRequests, "attempt-pr", nil, "Pull request recorded on the execution attempt (repeatable)")
	cmd.Flags().StringSliceVar(&f.attemptEvidenceIDs, "attempt-evidence-id", nil, "Evidence recorded on the execution attempt (repeatable)")
	cmd.Flags().StringVar(&f.agentSessionStatus, "agent-session-status", "", "Associated ContextVM session status")
	cmd.Flags().Int32Var(&f.estimatePoints, "estimate-points", 0, "Set non-negative estimate points")
	cmd.Flags().StringVar(&f.dueAt, "due-at", "", "Set RFC3339 due date")
	cmd.Flags().StringVar(&f.expiresAt, "expires-at", "", "Set RFC3339 expiry date")
	cmd.Flags().StringVar(&f.design, "design", "", "Set design reference or text")
	cmd.Flags().StringSliceVar(&f.setSkills, "set-skill", nil, "Replace required skills (repeatable)")
	cmd.Flags().StringSliceVar(&f.addSkills, "add-skill", nil, "Add a required skill (repeatable)")
	cmd.Flags().StringSliceVar(&f.removeSkills, "remove-skill", nil, "Remove a required skill (repeatable)")
	cmd.Flags().StringSliceVar(&f.setSpecIDs, "set-spec-id", nil, "Replace specification IDs (repeatable)")
	cmd.Flags().StringSliceVar(&f.addSpecIDs, "add-spec-id", nil, "Add a specification ID (repeatable)")
	cmd.Flags().StringSliceVar(&f.removeSpecIDs, "remove-spec-id", nil, "Remove a specification ID (repeatable)")
	cmd.Flags().BoolVar(&f.clearEstimatePoints, "clear-estimate-points", false, "Clear estimate points")
	cmd.Flags().BoolVar(&f.clearDueAt, "clear-due-at", false, "Clear due date")
	cmd.Flags().BoolVar(&f.clearExpiresAt, "clear-expires-at", false, "Clear expiry date")
	cmd.Flags().BoolVar(&f.clearDesign, "clear-design", false, "Clear design")
	cmd.Flags().StringVar(&f.expectedFrontierDigest, "expected-frontier-digest", "",
		"Strict-V3 base: the causal frontier digest this revision is built on. Sent with "+
			"--base-event-id when the update writes V3-only state (design, estimate, skills, spec IDs, "+
			"edges, clears) so a concurrent writer of that state is refused; base_event_id alone cannot "+
			"refuse it because the compatibility revision does not move across a V3-only write.")
}

func updateParams(cmd *cobra.Command, f taskUpdateFlags) (map[string]any, []string, error) {
	if cmd.Flags().Changed("parent") && cmd.Flags().Changed("epic") {
		return nil, nil, exitError(exitUsage, fmt.Errorf("--parent and deprecated --epic are mutually exclusive"))
	}
	params := map[string]any{}
	for flag, key := range map[string]string{
		"status": "status", "assignee": "assignee", "title": "title", "description": "description", "priority": "priority", "type": "issue_type", "parent": "parent", "epic": "epic",
		"alias": "alias", "provisional-alias": "provisional_alias", "display-prefix": "display_prefix", "allocation-id": "allocation_id",
		"status-reason": "status_reason", "notes": "notes", "execution-attempt-id": "execution_attempt_id", "attempt-status": "attempt_status",
		"attempt-status-reason": "attempt_status_reason", "attempt-branch": "attempt_branch", "agent-session-status": "agent_session_status",
	} {
		if cmd.Flags().Changed(flag) {
			value, _ := cmd.Flags().GetString(flag)
			params[key] = value
		}
	}
	if cmd.Flags().Changed("allocate-display-id") {
		params["allocate_display_id"] = f.allocateDisplayID
	}
	for flag, key := range map[string]string{
		"set-label": "set_labels", "add-label": "add_labels", "remove-label": "remove_labels", "add-dep": "add_dependencies", "remove-dep": "remove_dependencies",
		"remove-edge": "remove_edge_ids", "attempt-commit": "attempt_commits", "attempt-pr": "attempt_pull_requests", "attempt-evidence-id": "attempt_evidence_ids",
	} {
		if cmd.Flags().Changed(flag) {
			values, _ := cmd.Flags().GetStringSlice(flag)
			params[key] = cleanStrings(values)
		}
	}
	if cmd.Flags().Changed("add-edge") {
		edges, err := edgeCLIParams(f.addEdges)
		if err != nil {
			return nil, nil, exitError(exitUsage, err)
		}
		params["add_edges"] = edges
	}
	for flag, key := range map[string]string{"add-typed-dep": "add_typed_dependencies", "remove-typed-dep": "remove_typed_dependencies"} {
		if !cmd.Flags().Changed(flag) {
			continue
		}
		values, _ := cmd.Flags().GetStringSlice(flag)
		deps, err := typedDependencyCLIParams(values)
		if err != nil {
			return nil, nil, exitError(exitUsage, err)
		}
		params[key] = deps
	}
	evidence := cleanStrings(f.evidenceIDs)
	if len(evidence) > 0 {
		params["evidence_ids"] = evidence
	}
	if f.handoff && strings.TrimSpace(f.checkpoint) == "" {
		return nil, nil, exitError(exitUsage, fmt.Errorf("--handoff requires --checkpoint"))
	}
	if strings.TrimSpace(f.checkpoint) != "" {
		params["checkpoint_summary"] = strings.TrimSpace(f.checkpoint)
		params["checkpoint_status"] = strings.TrimSpace(f.checkpointStatus)
		if f.handoff {
			params["checkpoint_status"] = "handoff"
		}
		if strings.TrimSpace(f.checkpointID) != "" {
			params["checkpoint_id"] = strings.TrimSpace(f.checkpointID)
		}
		if len(evidence) > 0 {
			params["checkpoint_evidence_ids"] = evidence
		}
	}
	if f.requestValidation {
		params["request_validation"] = true
		if strings.TrimSpace(f.reviewer) != "" {
			params["reviewer"] = strings.TrimSpace(f.reviewer)
		}
		if values := cleanStrings(f.reviewRequirements); len(values) > 0 {
			params["review_requirements"] = values
		}
	}
	if cmd.Flags().Changed("estimate-points") {
		if f.estimatePoints < 0 {
			return nil, nil, exitError(exitUsage, fmt.Errorf("--estimate-points must be non-negative"))
		}
		if f.clearEstimatePoints {
			return nil, nil, exitError(exitUsage, fmt.Errorf("--estimate-points conflicts with --clear-estimate-points"))
		}
		params["estimate_points"] = f.estimatePoints
	}
	for flag, key := range map[string]string{"due-at": "due_at", "expires-at": "expires_at"} {
		if !cmd.Flags().Changed(flag) {
			continue
		}
		value, _ := cmd.Flags().GetString(flag)
		if err := validateRFC3339Flag("--"+flag, value); err != nil {
			return nil, nil, err
		}
		if (flag == "due-at" && f.clearDueAt) || (flag == "expires-at" && f.clearExpiresAt) {
			return nil, nil, exitError(exitUsage, fmt.Errorf("--%s conflicts with --clear-%s", flag, flag))
		}
		params[key] = strings.TrimSpace(value)
	}
	if cmd.Flags().Changed("design") {
		if strings.TrimSpace(f.design) == "" {
			return nil, nil, exitError(exitUsage, fmt.Errorf("--design must not be empty; use --clear-design to clear it"))
		}
		if f.clearDesign {
			return nil, nil, exitError(exitUsage, fmt.Errorf("--design conflicts with --clear-design"))
		}
		params["design"] = strings.TrimSpace(f.design)
	}
	for _, group := range []struct {
		setFlag, addFlag, removeFlag       string
		setKey, addKey, removeKey          string
		setValues, addValues, removeValues []string
	}{
		{"set-skill", "add-skill", "remove-skill", "set_skills", "add_skills", "remove_skills", f.setSkills, f.addSkills, f.removeSkills},
		{"set-spec-id", "add-spec-id", "remove-spec-id", "set_spec_ids", "add_spec_ids", "remove_spec_ids", f.setSpecIDs, f.addSpecIDs, f.removeSpecIDs},
	} {
		if cmd.Flags().Changed(group.setFlag) && (cmd.Flags().Changed(group.addFlag) || cmd.Flags().Changed(group.removeFlag)) {
			return nil, nil, exitError(exitUsage, fmt.Errorf("--%s conflicts with --%s and --%s", group.setFlag, group.addFlag, group.removeFlag))
		}
		for _, item := range []struct {
			flag, key string
			values    []string
		}{{group.setFlag, group.setKey, group.setValues}, {group.addFlag, group.addKey, group.addValues}, {group.removeFlag, group.removeKey, group.removeValues}} {
			if !cmd.Flags().Changed(item.flag) {
				continue
			}
			values, err := uniqueCLIStrings("--"+item.flag, item.values)
			if err != nil {
				return nil, nil, err
			}
			params[item.key] = values
		}
	}
	clearFields := make([]string, 0, 4)
	for field, clear := range map[string]bool{
		"estimate_points": f.clearEstimatePoints,
		"due_at":          f.clearDueAt,
		"expires_at":      f.clearExpiresAt,
		"design":          f.clearDesign,
	} {
		if clear {
			clearFields = append(clearFields, field)
		}
	}
	if len(clearFields) > 0 {
		sort.Strings(clearFields)
		params["clear_fields"] = clearFields
	}
	if len(params) == 0 {
		return nil, nil, exitError(exitUsage, fmt.Errorf("provide at least one update, checkpoint, evidence, or validation field"))
	}
	// Route the assembled fields through the one shared mutation module so the
	// native CLI renders task/update identically to the bd shim (base_event_id
	// rules, task_id normalization) and, crucially, carries the strict-V3 base a
	// V3-only write needs. The compatibility revision this CLI sends as
	// base_event_id does not move when only V3-only state changes, so without the
	// digest a second `task update --design` on the same revision would be
	// admitted and silently discard the first (nostrig-675u, nostrig-gsg6).
	request := cliapp.TaskMutationRequest{
		Operation:   cliapp.OpTaskUpdate,
		TaskID:      f.taskID,
		BaseEventID: f.baseEventID,
		Fields:      params,
	}
	if cliapp.WritesV3OnlyFields(request) {
		request.ExpectedFrontierDigest = strings.TrimSpace(f.expectedFrontierDigest)
	}
	commandParams, err := cliapp.TaskParams(request)
	if err != nil {
		return nil, nil, err
	}
	return commandParams, evidence, nil
}

func typedDependencyCLIParams(values []string) ([]map[string]any, error) {
	out := make([]map[string]any, 0, len(values))
	for _, value := range cleanStrings(values) {
		parts := strings.SplitN(value, ":", 2)
		if len(parts) != 2 || strings.TrimSpace(parts[0]) == "" || strings.TrimSpace(parts[1]) == "" {
			return nil, fmt.Errorf("typed dependency %q must use TYPE:TASK_ID", value)
		}
		out = append(out, map[string]any{"type": strings.ToLower(strings.TrimSpace(parts[0])), "task_id": strings.TrimPrefix(strings.TrimSpace(parts[1]), "task:")})
	}
	return out, nil
}

// edgeCLIParams decodes the native --add-edge JSON objects and normalizes them
// through the shared edge normalizer, so a native edge and a bd `dep add` edge
// produce byte-identical mutation parameters.
func edgeCLIParams(values []string) ([]map[string]any, error) {
	out := make([]map[string]any, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		spec, err := cliapp.DecodeEdgeJSON(value)
		if err != nil {
			return nil, err
		}
		edge, err := cliapp.NormalizeEdge(spec)
		if err != nil {
			return nil, err
		}
		out = append(out, edge)
	}
	return out, nil
}

// buildAgentCommand resolves the operation through the shared registry-backed
// builder. It is retained as a thin adapter so the native usage exit code and
// message stay exactly as the frozen tests expect.
func buildAgentCommand(operation string, opts mutationOptions, params map[string]any) (*gonostr.Event, error) {
	event, err := cliapp.BuildMutationCommand(operation, opts.recipient, params, time.Now().UTC())
	if err != nil {
		if cliapp.Classify(err) == cliapp.ErrorUsage {
			return nil, exitError(exitUsage, err)
		}
		return nil, err
	}
	return event, nil
}

func runAgentCommand(cmd *cobra.Command, operation string, event *gonostr.Event, opts mutationOptions, evidenceIDs []string) error {
	return runAgentCommandWithSchema(cmd, "nostrig.mutation.v1", operation, event, opts, evidenceIDs)
}

// runAgentCommandWithSchema renders the native mutation envelope over the
// shared transport.
//
// The transport, correlation, ambiguity accounting, ACK validation, and remote
// rejection classification all live in cliapp so manifest and bd cannot drift.
// This function owns only the native envelope, its text form, and the native
// exit table.
func runAgentCommandWithSchema(cmd *cobra.Command, schema, operation string, event *gonostr.Event, opts mutationOptions, evidenceIDs []string) error {
	request := cliapp.MutationRequest{
		CLIOperation: operation, Recipient: opts.recipient, Relays: opts.relays,
		Timeout: opts.timeout, DryRun: opts.dryRun, NoWait: opts.noWait, EvidenceIDs: evidenceIDs,
	}
	var result cliapp.MutationResult
	var runErr error
	if policy := opts.queuePolicy(); policy == cliapp.QueueNever {
		result, runErr = cliapp.NewRuntime(cliapp.Dependencies{}).ExecuteSignedMutation(cmd.Context(), request, event)
	} else {
		workspace, workspaceErr := queueContext()
		if workspaceErr != nil {
			return workspaceErr
		}
		var queued cliapp.QueueMutationResult
		queued, runErr = cliapp.NewRuntime(cliapp.Dependencies{}).ExecuteOrQueueMutation(
			cmd.Context(), request, event, policy, workspace)
		result = queued.MutationResult
	}

	envelope := mutationEnvelope{
		Schema: schema, Operation: result.Operation, DryRun: result.DryRun,
		SubmittedEvidenceIDs: result.SubmittedEvidenceIDs, EvidenceIDs: result.EvidenceIDs,
		Event: result.Event, RequestEventID: result.RequestEventID,
		PublishedEventID: result.PublishedEventID, CorrelationID: result.CorrelationID,
		ResponseEventID: result.ResponseEventID, Acknowledged: result.Acknowledged,
		Ambiguous: result.Ambiguous, Result: result.Result,
		Error: result.Error, ErrorCode: result.ErrorCode, ErrorData: result.ErrorData,
		Queued: result.Queued, QueueID: result.QueueID, QueueState: result.QueueState,
	}
	if runErr == nil && result.Queued {
		// A queued mutation reports its durable queue identity, never a
		// publication it did not perform.
		if agentJSON(cmd) {
			return writeJSON(cmd.OutOrStdout(), envelope)
		}
		_, err := fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\tqueued\t%s\n",
			operation, envelope.RequestEventID, envelope.QueueID)
		return err
	}
	switch {
	case opts.dryRun && runErr == nil:
		// A dry run publishes nothing and always emits the request shape.
		return writeJSON(cmd.OutOrStdout(), envelope)

	case runErr != nil && result.RequestEventID == "":
		// Validation, signer, or wrapping failed before anything was published,
		// so there is no correlation to report.
		return nativeMutationExit(runErr)

	case runErr != nil && !result.Acknowledged:
		// Published but unacknowledged: the outcome is ambiguous, so the
		// request identifiers are reported in JSON mode for reconciliation.
		if agentJSON(cmd) {
			if err := writeJSON(cmd.OutOrStdout(), envelope); err != nil {
				return err
			}
		}
		return nativeMutationExit(runErr)
	}

	if agentJSON(cmd) {
		if err := writeJSON(cmd.OutOrStdout(), envelope); err != nil {
			return err
		}
	} else if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\n", operation, envelope.RequestEventID); err != nil {
		return err
	}
	return nativeMutationExit(runErr)
}

// nativeMutationExit maps a shared mutation outcome onto the native exit table.
// An unclassified failure keeps its original error so the native general exit
// and message are unchanged.
func nativeMutationExit(err error) error {
	if err == nil {
		return nil
	}
	switch cliapp.Classify(err) {
	case cliapp.ErrorUsage:
		return exitError(exitUsage, err)
	case cliapp.ErrorConflict:
		return exitError(exitConflict, err)
	case cliapp.ErrorNotFound:
		return exitError(exitNotFound, err)
	case cliapp.ErrorTimeout:
		return exitError(exitTimeout, err)
	case cliapp.ErrorRejected:
		return exitError(exitRejected, err)
	case cliapp.ErrorIncomplete:
		return exitError(exitIncomplete, err)
	default:
		return err
	}
}

func issueEvidenceIDs(issue *beadspb.Issue) []string {
	if issue == nil {
		return []string{}
	}
	var refs []*beadspb.ArtifactReference
	refs = append(refs, issue.Evidence...)
	for _, checkpoint := range issue.Checkpoints {
		if checkpoint != nil {
			refs = append(refs, checkpoint.Evidence...)
		}
	}
	if issue.QualityGate != nil {
		refs = append(refs, issue.QualityGate.Evidence...)
	}
	for _, attempt := range issue.ExecutionAttempts {
		if attempt != nil {
			refs = append(refs, attempt.Evidence...)
		}
	}
	ids := make([]string, 0, len(refs))
	for _, ref := range refs {
		if ref == nil {
			continue
		}
		for _, value := range []string{ref.Reference, ref.Sha256, ref.Url} {
			if strings.TrimSpace(value) != "" {
				ids = append(ids, strings.TrimSpace(value))
				break
			}
		}
	}
	ids = cleanStrings(ids)
	sort.Strings(ids)
	return ids
}

// The prefix is the hyphenated CLI operation name ("task-close") emitted by the
// method registry; this gate previously tested for "task." and never fired.
func validateMutationACK(operation string, raw json.RawMessage) error {
	if !strings.HasPrefix(operation, "task-") {
		return nil
	}
	var result struct {
		EventID  string `json:"event_id"`
		Revision string `json:"revision"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &result) != nil {
		return fmt.Errorf("malformed task ACK result")
	}
	if result.EventID == "" || result.Revision == "" || result.EventID != result.Revision {
		return fmt.Errorf("task ACK is missing a consistent event_id/revision")
	}
	if _, err := gonostr.IDFromHex(result.EventID); err != nil {
		return fmt.Errorf("task ACK contains an invalid revision: %w", err)
	}
	return nil
}

func evidenceIDsFromResult(raw json.RawMessage) []string {
	var body map[string]any
	if json.Unmarshal(raw, &body) != nil {
		return nil
	}
	var out []string
	for _, key := range []string{"evidence_id", "evidence_ids", "acceptance_evidence_ids"} {
		value, ok := body[key]
		if !ok {
			continue
		}
		switch typed := value.(type) {
		case string:
			out = append(out, typed)
		case []any:
			for _, item := range typed {
				out = append(out, fmt.Sprint(item))
			}
		}
	}
	return cleanStrings(out)
}

func agentJSON(cmd *cobra.Command) bool {
	value, err := cmd.Flags().GetBool("json")
	return err == nil && value
}

func writeJSON(w io.Writer, value any) error {
	encoder := json.NewEncoder(w)
	encoder.SetEscapeHTML(false)
	return encoder.Encode(value)
}

func containsFold(values []string, target string) bool {
	for _, value := range values {
		if strings.EqualFold(strings.TrimSpace(value), strings.TrimSpace(target)) {
			return true
		}
	}
	return false
}

func containsAll(values, required []string) bool {
	for _, item := range required {
		found := false
		for _, value := range values {
			if value == item {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func mergeStrings(left, right []string) []string {
	out := cleanStrings(append(append([]string(nil), left...), right...))
	sort.Strings(out)
	return out
}
