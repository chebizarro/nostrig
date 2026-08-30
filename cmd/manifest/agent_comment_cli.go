package main

import (
	"fmt"
	"strings"

	gonostr "fiatjaf.com/nostr"
	"github.com/chebizarro/nostrig/internal/envutil"
	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/spf13/cobra"
)

type commentMutationFlags struct {
	taskID, baseEventID, repoAddr string
	body, parentID, commentID     string
	format                        string
	evidenceIDs                   []string
}

func newTaskCommentCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "comment", Short: "Create, revise, delete, or list task comments"}
	cmd.AddCommand(
		newCommentMutationCmd("add", "task-comment-add"),
		newCommentMutationCmd("edit", "task-comment-edit"),
		newCommentMutationCmd("delete", "task-comment-delete"),
		newCommentListCmd(protocol.CommentModeComment),
	)
	return cmd
}

func newTaskNoteCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "note", Short: "Create or list immutable task notes"}
	cmd.AddCommand(newCommentMutationCmd("add", "task-note-add"), newCommentListCmd(protocol.CommentModeNote))
	return cmd
}

func newCommentMutationCmd(action, operation string) *cobra.Command {
	var flags commentMutationFlags
	opts := defaultMutationOptions()
	cmd := &cobra.Command{
		Use: action + " [task-id]", Args: cobra.MaximumNArgs(1),
		Short: strings.ToUpper(action[:1]) + action[1:] + " a task comment or note",
		RunE: func(cmd *cobra.Command, args []string) error {
			var submittedEvidenceIDs []string
			taskID, err := taskIDFromArgs(flags.taskID, args)
			if err != nil {
				return exitError(exitUsage, err)
			}
			if strings.TrimSpace(flags.baseEventID) == "" {
				return exitError(exitUsage, fmt.Errorf("--base-event-id is required"))
			}
			baseEventID := strings.TrimSpace(flags.baseEventID)
			if baseEventID != strings.ToLower(baseEventID) {
				return exitError(exitUsage, fmt.Errorf("--base-event-id must be a lowercase event ID"))
			}
			if _, err := gonostr.IDFromHex(baseEventID); err != nil {
				return exitError(exitUsage, fmt.Errorf("invalid --base-event-id: %w", err))
			}
			params := map[string]any{"task_id": taskID, "base_event_id": strings.TrimSpace(flags.baseEventID)}
			if repo := strings.TrimSpace(flags.repoAddr); repo != "" {
				params["repo_addr"] = repo
			}
			if action != "delete" {
				if strings.TrimSpace(flags.body) == "" {
					return exitError(exitUsage, fmt.Errorf("--body is required and cannot be whitespace"))
				}
				params["body"] = flags.body
				format := strings.ToLower(strings.TrimSpace(flags.format))
				if format != "" && format != string(protocol.CommentFormatPlain) && format != string(protocol.CommentFormatMarkdown) {
					return exitError(exitUsage, fmt.Errorf("--format must be plain or markdown"))
				}
				if format != "" {
					params["format"] = format
				}
				if len(flags.evidenceIDs) > 0 {
					ids, err := validateCommentEventIDs(flags.evidenceIDs, "--evidence-id")
					if err != nil {
						return exitError(exitUsage, err)
					}
					params["evidence_ids"] = ids
					submittedEvidenceIDs = ids
				}
			}
			if operation == "task-comment-add" && strings.TrimSpace(flags.parentID) != "" {
				ids, err := validateCommentEventIDs([]string{flags.parentID}, "--parent-id")
				if err != nil {
					return exitError(exitUsage, err)
				}
				params["parent_id"] = ids[0]
			}
			if action == "edit" || action == "delete" {
				ids, err := validateCommentEventIDs([]string{flags.commentID}, "--comment-id")
				if err != nil {
					return exitError(exitUsage, err)
				}
				params["comment_id"] = ids[0]
			}
			event, err := buildAgentCommand(operation, opts, params)
			if err != nil {
				return err
			}
			label := "task." + strings.TrimPrefix(operation, "task-")
			label = strings.ReplaceAll(label, "-", ".")
			return runAgentCommand(cmd, label, event, opts, submittedEvidenceIDs)
		},
	}
	cmd.Flags().StringVar(&flags.taskID, "task-id", "", "Task ID (alternative to positional argument)")
	cmd.Flags().StringVar(&flags.baseEventID, "base-event-id", "", "Exact current compatibility event ID")
	cmd.Flags().StringVar(&flags.repoAddr, "repo-addr", strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR")), "Canonical repository address")
	if action != "delete" {
		cmd.Flags().StringVar(&flags.body, "body", "", "Comment or note body")
		cmd.Flags().StringVar(&flags.format, "format", "", "Body format: plain or markdown")
		cmd.Flags().StringSliceVar(&flags.evidenceIDs, "evidence-id", nil, "Nostr evidence event ID (repeatable)")
	}
	if operation == "task-comment-add" {
		cmd.Flags().StringVar(&flags.parentID, "parent-id", "", "Parent comment create event ID")
	}
	if action == "edit" || action == "delete" {
		cmd.Flags().StringVar(&flags.commentID, "comment-id", "", "Comment create event ID")
	}
	addMutationFlags(cmd, &opts)
	return cmd
}

func validateCommentEventIDs(values []string, flag string) ([]string, error) {
	values = cleanStrings(values)
	if len(values) == 0 {
		return nil, fmt.Errorf("%s is required", flag)
	}
	for i, value := range values {
		if value != strings.ToLower(value) {
			return nil, fmt.Errorf("%s must be a lowercase event ID", flag)
		}
		id, err := gonostr.IDFromHex(value)
		if err != nil {
			return nil, fmt.Errorf("invalid %s: %w", flag, err)
		}
		values[i] = id.Hex()
	}
	return values, nil
}

type commentsEnvelope struct {
	Schema                string                         `json:"schema"`
	TaskID                string                         `json:"task_id"`
	Repository            string                         `json:"repository"`
	GenerationID          string                         `json:"generation_id"`
	ProjectionRevision    string                         `json:"projection_revision"`
	Completeness          indexstore.Completeness        `json:"completeness"`
	MissingSeedProvenance bool                           `json:"missing_seed_provenance"`
	Mode                  protocol.CommentMode           `json:"mode"`
	Count                 int                            `json:"count"`
	Comments              []indexstore.CommentProjection `json:"comments"`
}

func newCommentListCmd(mode protocol.CommentMode) *cobra.Command {
	var taskID, repoAddr, indexDB string
	var includeDeleted, allowIncomplete bool
	cmd := &cobra.Command{
		Use: "list [task-id]", Args: cobra.MaximumNArgs(1), Short: "List indexed task " + string(mode) + " history",
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := taskIDFromArgs(taskID, args)
			if err != nil {
				return exitError(exitUsage, err)
			}
			repo := strings.TrimSpace(repoAddr)
			if repo == "" {
				return exitError(exitUsage, fmt.Errorf("--repo-addr or MANIFEST_REPO_ADDR is required"))
			}
			if strings.TrimSpace(indexDB) == "" {
				return exitError(exitIncomplete, fmt.Errorf("--index-db or MANIFEST_INDEX_DB is required for authoritative comment reads"))
			}
			store, err := indexsqlite.OpenReadOnly(cmd.Context(), strings.TrimSpace(indexDB), indexsqlite.Options{})
			if err != nil {
				return exitError(exitIncomplete, fmt.Errorf("open comment index: %w", err))
			}
			defer store.Close()
			result, found, err := indexer.ReadComments(cmd.Context(), store, indexstore.TaskKey{Repository: repo, TaskID: id}, indexstore.CommentQuery{Mode: mode, IncludeDeleted: includeDeleted})
			if err != nil {
				return err
			}
			if !found {
				return exitError(exitNotFound, fmt.Errorf("task %s not found in active index generation", id))
			}
			if !allowIncomplete && (result.Completeness != indexstore.CompletenessComplete || result.MissingSeedProvenance) {
				return exitError(exitIncomplete, fmt.Errorf("comment projection is %s or missing seed provenance", result.Completeness))
			}
			if agentJSON(cmd) {
				return writeJSON(cmd.OutOrStdout(), commentsEnvelope{
					Schema: "nostrig.comments.v1", TaskID: id, Repository: repo,
					GenerationID: result.GenerationID, ProjectionRevision: result.ProjectionRevision,
					Completeness: result.Completeness, MissingSeedProvenance: result.MissingSeedProvenance,
					Mode: mode, Count: len(result.Comments), Comments: result.Comments,
				})
			}
			return emitCommentText(cmd, result.Comments)
		},
	}
	cmd.Flags().StringVar(&taskID, "task-id", "", "Task ID (alternative to positional argument)")
	cmd.Flags().StringVar(&repoAddr, "repo-addr", strings.TrimSpace(envutil.Get("MANIFEST_REPO_ADDR")), "Canonical repository address")
	cmd.Flags().StringVar(&indexDB, "index-db", strings.TrimSpace(envutil.Get("MANIFEST_INDEX_DB")), "Read-only SQLite projection index")
	cmd.Flags().BoolVar(&includeDeleted, "include-deleted", false, "Include deleted comments and their histories")
	cmd.Flags().BoolVar(&allowIncomplete, "allow-incomplete", false, "Emit explicitly qualified incomplete projections")
	return cmd
}

func emitCommentText(cmd *cobra.Command, comments []indexstore.CommentProjection) error {
	byID := make(map[string]indexstore.CommentRecord, len(comments))
	for _, projection := range comments {
		byID[projection.Current.ID] = projection.Current
	}
	depth := func(record indexstore.CommentRecord) int {
		seen := map[string]bool{}
		value := 0
		for record.ParentID != "" && !seen[record.ParentID] {
			seen[record.ParentID] = true
			parent, ok := byID[record.ParentID]
			if !ok {
				break
			}
			value++
			record = parent
		}
		return value
	}
	for _, projection := range comments {
		record := projection.Current
		body := record.Body
		if record.Deleted {
			body = "[deleted]"
		}
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s%s\t%s\t%s\n", strings.Repeat("  ", depth(record)), record.ID, record.Creator, body); err != nil {
			return err
		}
	}
	return nil
}
