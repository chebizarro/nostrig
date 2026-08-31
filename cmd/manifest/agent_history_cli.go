package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/envutil"
	"github.com/chebizarro/nostrig/internal/history"
	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
	lexical "github.com/chebizarro/nostrig/internal/search"
	"github.com/chebizarro/nostrig/internal/taskmodel"
	"github.com/chebizarro/nostrig/internal/workspace"
	"github.com/spf13/cobra"
)

const indexedReadTimeout = 30 * time.Second

var (
	taskCommandNow     = func() time.Time { return time.Now().UTC() }
	newTaskRelaySource = func() indexer.RelaySource { return indexer.NewDefaultNostrSource() }
)

type indexedReadOptions struct {
	indexDB         string
	repoAddr        string
	relays          []string
	resolveRelays   bool
	timeout         time.Duration
	allowIncomplete bool
}

type indexedTaskFilterOptions struct {
	statuses         []string
	statusCategories []string
	assignee         string
	priorities       []int32
	issueTypes       []string
	queue            string
	parents          []string
	labels           []string
	labelAny         []string
	createdAfter     string
	createdBefore    string
	updatedAfter     string
	updatedBefore    string
	dueAfter         string
	dueBefore        string
	includeDeleted   bool
	limit            int
	cursor           string
	sort             string
	desc             bool
}

type taskShowEnvelope struct {
	Schema             string                         `json:"schema"`
	Key                indexstore.TaskKey             `json:"key"`
	Evidence           indexer.TaskReadEvidence       `json:"evidence"`
	Task               protocol.TaskStateV3           `json:"task"`
	Compatibility      taskRecordJSON                 `json:"compatibility"`
	Dependencies       []indexstore.DependencyRecord  `json:"dependencies"`
	Conflicts          []indexstore.ConflictRecord    `json:"conflicts"`
	Comments           []indexstore.CommentProjection `json:"comments"`
	History            indexer.TaskHistorySummary     `json:"history"`
	Frontier           []string                       `json:"frontier"`
	ProjectionRevision string                         `json:"projection_revision"`
}

type taskHistoryEnvelope struct {
	Schema       string                   `json:"schema"`
	Key          indexstore.TaskKey       `json:"key"`
	ReadEvidence indexer.TaskReadEvidence `json:"read_evidence"`
	Evidence     history.RevisionEvidence `json:"evidence"`
	Entries      []history.HistoryEntry   `json:"entries"`
	NextCursor   string                   `json:"next_cursor,omitempty"`
}

type taskDiffEnvelope struct {
	Schema        string                     `json:"schema"`
	Key           indexstore.TaskKey         `json:"key"`
	ReadEvidence  indexer.TaskReadEvidence   `json:"read_evidence"`
	From          history.TaskRevision       `json:"from"`
	To            history.TaskRevision       `json:"to"`
	Diffs         []history.FieldDiff        `json:"diffs"`
	RelayEvidence *history.RelayDiffEvidence `json:"relay_evidence,omitempty"`
}

type taskSearchHitEnvelope struct {
	Score         int64          `json:"score"`
	MatchedFields []string       `json:"matched_fields"`
	Snippet       string         `json:"snippet"`
	Task          taskRecordJSON `json:"task"`
}

type taskSearchEnvelope struct {
	Schema     string                   `json:"schema"`
	Evidence   indexer.TaskReadEvidence `json:"evidence"`
	Terms      []string                 `json:"terms"`
	Hits       []taskSearchHitEnvelope  `json:"hits"`
	NextCursor string                   `json:"next_cursor,omitempty"`
}

type taskCountEnvelope struct {
	Schema   string                   `json:"schema"`
	Count    uint64                   `json:"count"`
	Evidence indexer.TaskReadEvidence `json:"evidence"`
}

type taskDuplicateLinkEnvelope struct {
	Mode         indexer.DuplicateLinkMode `json:"mode"`
	SourceTaskID string                    `json:"source_task_id"`
	TargetTaskID string                    `json:"target_task_id"`
	Task         taskRecordJSON            `json:"task"`
}

type taskDuplicatesEnvelope struct {
	Schema     string                      `json:"schema"`
	Key        indexstore.TaskKey          `json:"key"`
	Evidence   indexer.TaskReadEvidence    `json:"evidence"`
	Target     taskRecordJSON              `json:"target"`
	Duplicates []taskDuplicateLinkEnvelope `json:"duplicates"`
	NextCursor string                      `json:"next_cursor,omitempty"`
}

type taskDuplicatePairEnvelope struct {
	ScorePPM       int32                           `json:"score_ppm"`
	Classification lexical.DuplicateClassification `json:"classification"`
	SharedTerms    int                             `json:"shared_terms"`
	Left           taskRecordJSON                  `json:"left"`
	Right          taskRecordJSON                  `json:"right"`
}

type taskFindDuplicatesEnvelope struct {
	Schema         string                      `json:"schema"`
	Evidence       indexer.TaskReadEvidence    `json:"evidence"`
	ScoringVersion string                      `json:"scoring_version"`
	ThresholdPPM   int32                       `json:"threshold_ppm"`
	Pairs          []taskDuplicatePairEnvelope `json:"pairs"`
	NextCursor     string                      `json:"next_cursor,omitempty"`
}

func addIndexedReadFlags(cmd *cobra.Command, opts *indexedReadOptions) {
	if opts.timeout == 0 {
		opts.timeout = indexedReadTimeout
	}
	cmd.Flags().StringVar(&opts.indexDB, "index-db", opts.indexDB, "Read-only SQLite index; defaults to environment and workspace")
	cmd.Flags().StringVar(&opts.repoAddr, "repo-addr", opts.repoAddr, "Canonical repository selector; defaults to environment and workspace")
	cmd.Flags().DurationVar(&opts.timeout, "timeout", opts.timeout, "Bound for the indexed read")
	cmd.Flags().BoolVar(&opts.allowIncomplete, "allow-incomplete", false, "Emit explicitly qualified incomplete results")
}

func addIndexedTaskFilterFlags(cmd *cobra.Command, opts *indexedTaskFilterOptions, includePage bool) {
	cmd.Flags().StringSliceVar(&opts.statuses, "status", nil, "Exact status filter (repeatable)")
	cmd.Flags().StringSliceVar(&opts.statusCategories, "status-category", nil, "Lifecycle category filter (repeatable)")
	cmd.Flags().StringVar(&opts.assignee, "assignee", "", "Exact assignee filter")
	cmd.Flags().Int32SliceVar(&opts.priorities, "priority", nil, "Exact priority filter (repeatable)")
	cmd.Flags().StringSliceVar(&opts.issueTypes, "type", nil, "Exact issue type filter (repeatable)")
	cmd.Flags().StringVar(&opts.queue, "queue", "", "Exact queue filter")
	cmd.Flags().StringSliceVar(&opts.parents, "parent", nil, "Exact parent task filter (repeatable)")
	cmd.Flags().StringSliceVar(&opts.labels, "label", nil, "Required label AND predicate (repeatable)")
	cmd.Flags().StringSliceVar(&opts.labelAny, "label-any", nil, "Label OR predicate (repeatable)")
	cmd.Flags().StringVar(&opts.createdAfter, "created-after", "", "Inclusive RFC3339 or Unix lower created-at bound")
	cmd.Flags().StringVar(&opts.createdBefore, "created-before", "", "Inclusive RFC3339 or Unix upper created-at bound")
	cmd.Flags().StringVar(&opts.updatedAfter, "updated-after", "", "Inclusive RFC3339 or Unix lower updated-at bound")
	cmd.Flags().StringVar(&opts.updatedBefore, "updated-before", "", "Inclusive RFC3339 or Unix upper updated-at bound")
	cmd.Flags().StringVar(&opts.dueAfter, "due-after", "", "Inclusive RFC3339 or Unix lower due-at bound")
	cmd.Flags().StringVar(&opts.dueBefore, "due-before", "", "Inclusive RFC3339 or Unix upper due-at bound")
	cmd.Flags().BoolVar(&opts.includeDeleted, "include-deleted", false, "Include soft-deleted tasks")
	if includePage {
		cmd.Flags().IntVar(&opts.limit, "limit", 0, "Result page size (default 100, maximum 500)")
		cmd.Flags().StringVar(&opts.cursor, "cursor", "", "Opaque result cursor")
	}
}

func addIndexedListFlags(cmd *cobra.Command, opts *indexedTaskFilterOptions) {
	cmd.Flags().StringSliceVar(&opts.statusCategories, "status-category", nil, "Lifecycle category filter (repeatable)")
	cmd.Flags().Int32SliceVar(&opts.priorities, "priority", nil, "Exact priority filter (repeatable)")
	cmd.Flags().StringSliceVar(&opts.issueTypes, "type", nil, "Exact issue type filter (repeatable)")
	cmd.Flags().StringSliceVar(&opts.parents, "parent", nil, "Exact parent task filter (repeatable)")
	cmd.Flags().StringSliceVar(&opts.labelAny, "label-any", nil, "Label OR predicate (repeatable)")
	cmd.Flags().StringVar(&opts.createdAfter, "created-after", "", "Inclusive RFC3339 or Unix lower created-at bound")
	cmd.Flags().StringVar(&opts.createdBefore, "created-before", "", "Inclusive RFC3339 or Unix upper created-at bound")
	cmd.Flags().StringVar(&opts.updatedAfter, "updated-after", "", "Inclusive RFC3339 or Unix lower updated-at bound")
	cmd.Flags().StringVar(&opts.updatedBefore, "updated-before", "", "Inclusive RFC3339 or Unix upper updated-at bound")
	cmd.Flags().StringVar(&opts.dueAfter, "due-after", "", "Inclusive RFC3339 or Unix lower due-at bound")
	cmd.Flags().StringVar(&opts.dueBefore, "due-before", "", "Inclusive RFC3339 or Unix upper due-at bound")
	cmd.Flags().BoolVar(&opts.includeDeleted, "include-deleted", false, "Include soft-deleted tasks")
	cmd.Flags().StringVar(&opts.sort, "sort", "", "Sort by task_id, title, created_at, updated_at, due_at, or priority")
	cmd.Flags().BoolVar(&opts.desc, "desc", false, "Sort descending")
	cmd.Flags().IntVar(&opts.limit, "limit", 0, "Result page size (default 100, maximum 500)")
	cmd.Flags().StringVar(&opts.cursor, "cursor", "", "Opaque result cursor")
}

func newTaskShowCmd() *cobra.Command {
	opts := indexedReadOptions{}
	includeDeleted := false
	cmd := &cobra.Command{Use: "show <task-id>", Short: "Show one enriched active task projection", Args: cobra.ExactArgs(1)}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		return withIndexedStore(cmd, &opts, func(ctx context.Context, store indexstore.Store) error {
			key := indexedTaskKey(opts.repoAddr, args[0])
			result, found, err := indexer.ReadTaskShow(ctx, store, key)
			if err != nil {
				return err
			}
			if !found {
				return fmt.Errorf("%w: task %s", indexstore.ErrRevisionNotFound, key.TaskID)
			}
			if err := requireReadEvidence(result.Evidence, opts.allowIncomplete); err != nil {
				return err
			}
			comments := result.Comments
			if !includeDeleted {
				comments = filterDeletedComments(comments)
			}
			compatibility, err := indexedTaskStateRecord(result.Task, result.ProjectionRevision)
			if err != nil {
				return err
			}
			envelope := taskShowEnvelope{Schema: "nostrig.task-show.v1", Key: result.Key, Evidence: result.Evidence,
				Task: result.Task, Compatibility: compatibility, Dependencies: result.Dependencies,
				Conflicts: result.Conflicts, Comments: comments, History: result.History,
				Frontier: result.Frontier, ProjectionRevision: result.ProjectionRevision}
			if agentJSON(cmd) {
				return writeJSON(cmd.OutOrStdout(), envelope)
			}
			return emitTaskShowText(cmd.OutOrStdout(), envelope)
		})
	}
	addIndexedReadFlags(cmd, &opts)
	cmd.Flags().BoolVar(&includeDeleted, "include-deleted-comments", false, "Include deleted comment/note projections")
	return cmd
}

func newTaskHistoryCmd() *cobra.Command {
	opts := indexedReadOptions{}
	limit, cursor, includePayload := 0, "", false
	cmd := &cobra.Command{Use: "history <task-id>", Short: "Show the deterministic accepted-operation timeline", Args: cobra.ExactArgs(1)}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		if limit < 0 || limit > 500 {
			return exitError(exitUsage, fmt.Errorf("--limit must be between 1 and 500 when set"))
		}
		return withIndexedStore(cmd, &opts, func(ctx context.Context, store indexstore.Store) error {
			key := indexedTaskKey(opts.repoAddr, args[0])
			readEvidence, err := qualifyTaskRead(ctx, store, key, opts.allowIncomplete)
			if err != nil {
				return err
			}
			result, err := (history.Service{Store: store}).Timeline(ctx, key, history.HistoryQuery{
				Key: key, Limit: limit, Cursor: cursor, IncludePayload: includePayload, AllowIncomplete: opts.allowIncomplete,
			})
			if err != nil {
				return err
			}
			envelope := taskHistoryEnvelope{Schema: "nostrig.task-history.v1", Key: result.Key, ReadEvidence: readEvidence,
				Evidence: result.Evidence, Entries: result.Entries, NextCursor: result.NextCursor}
			if agentJSON(cmd) {
				return writeJSON(cmd.OutOrStdout(), envelope)
			}
			return emitTaskHistoryText(cmd.OutOrStdout(), result.Entries, includePayload)
		})
	}
	addIndexedReadFlags(cmd, &opts)
	cmd.Flags().IntVar(&limit, "limit", 0, "Timeline page size (default 100, maximum 500)")
	cmd.Flags().StringVar(&cursor, "cursor", "", "Opaque history cursor")
	cmd.Flags().BoolVar(&includePayload, "include-payload", false, "Include canonical operation payloads and conflict values in text")
	return cmd
}

func newTaskDiffCmd() *cobra.Command {
	opts := indexedReadOptions{}
	fromRaw, toRaw := "", ""
	localVsRelay := false
	relays := []string(nil)
	pageSize, maxPages, maxEvents := 500, 1000, 100000
	cmd := &cobra.Command{Use: "diff <task-id>", Short: "Diff two proven revisions or local state against relay state", Args: cobra.ExactArgs(1)}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		commandUpperBound := taskCommandNow().UTC()
		hasFrom, hasTo := cmd.Flags().Changed("from-rev"), cmd.Flags().Changed("to-rev")
		if localVsRelay && (hasFrom || hasTo) {
			return exitError(exitUsage, fmt.Errorf("--local-vs-relay forbids --from-rev and --to-rev"))
		}
		if !localVsRelay && (!hasFrom || !hasTo || strings.TrimSpace(fromRaw) == "" || strings.TrimSpace(toRaw) == "") {
			return exitError(exitUsage, fmt.Errorf("revision mode requires both --from-rev and --to-rev"))
		}
		if !localVsRelay && (cmd.Flags().Changed("relay") || cmd.Flags().Changed("page-size") || cmd.Flags().Changed("max-pages") || cmd.Flags().Changed("max-events")) {
			return exitError(exitUsage, fmt.Errorf("relay flags require --local-vs-relay"))
		}
		opts.relays, opts.resolveRelays = relays, localVsRelay
		return withIndexedStore(cmd, &opts, func(ctx context.Context, store indexstore.Store) error {
			key := indexedTaskKey(opts.repoAddr, args[0])
			readEvidence, err := qualifyTaskRead(ctx, store, key, opts.allowIncomplete)
			if err != nil {
				return err
			}
			service := history.Service{Store: store}
			var result history.TaskDiff
			var relayEvidence *history.RelayDiffEvidence
			if localVsRelay {
				if pageSize <= 0 || maxPages <= 0 || maxEvents <= 0 {
					return exitError(exitUsage, fmt.Errorf("relay query bounds must be positive"))
				}
				resolvedRelays := opts.relays
				if len(resolvedRelays) == 0 {
					return exitError(exitUsage, fmt.Errorf("at least one --relay or NOSTR_RELAY is required"))
				}
				streams, err := relayDiffStreams(key.Repository, resolvedRelays, commandUpperBound)
				if err != nil {
					return err
				}
				diff, evidence, err := service.DiffActiveWithRelay(ctx, history.RelayDiffRequest{Repository: key.Repository,
					TaskID: key.TaskID, Streams: streams, UpperBound: commandUpperBound, MaxEvents: maxEvents, AllowIncomplete: opts.allowIncomplete}, newTaskRelaySource())
				if err != nil {
					return err
				}
				result, relayEvidence = diff, &evidence
			} else {
				from, err := parseRevisionSelector(fromRaw)
				if err != nil {
					return exitError(exitUsage, err)
				}
				to, err := parseRevisionSelector(toRaw)
				if err != nil {
					return exitError(exitUsage, err)
				}
				result, err = service.Diff(ctx, key, history.DiffRequest{From: from, To: to, AllowIncomplete: opts.allowIncomplete})
				if err != nil {
					return err
				}
			}
			envelope := taskDiffEnvelope{Schema: "nostrig.task-diff.v1", Key: result.Key, ReadEvidence: readEvidence,
				From: result.From, To: result.To, Diffs: result.Diffs, RelayEvidence: relayEvidence}
			if agentJSON(cmd) {
				return writeJSON(cmd.OutOrStdout(), envelope)
			}
			return emitTaskDiffText(cmd.OutOrStdout(), result.Diffs)
		})
	}
	addIndexedReadFlags(cmd, &opts)
	cmd.Flags().StringVar(&fromRaw, "from-rev", "", "Revision selector: active, event:<id>, frontier:<ids>, projection:<revision>, or bare event ID")
	cmd.Flags().StringVar(&toRaw, "to-rev", "", "Revision selector: active, event:<id>, frontier:<ids>, projection:<revision>, or bare event ID")
	cmd.Flags().BoolVar(&localVsRelay, "local-vs-relay", false, "Compare the active local projection with a bounded isolated relay rebuild")
	cmd.Flags().StringSliceVar(&relays, "relay", nil, "Relay WebSocket URL (repeatable; defaults to NOSTR_RELAY(S))")
	cmd.Flags().IntVar(&pageSize, "page-size", pageSize, "Relay pagination page size")
	cmd.Flags().IntVar(&maxPages, "max-pages", maxPages, "Maximum relay pagination pages")
	cmd.Flags().IntVar(&maxEvents, "max-events", maxEvents, "Maximum events per bounded stream")
	return cmd
}

func newTaskSearchCmd() *cobra.Command {
	opts := indexedReadOptions{}
	filters := indexedTaskFilterOptions{}
	cmd := &cobra.Command{Use: "search <query>", Short: "Search active task projections", Args: cobra.ExactArgs(1)}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		terms, err := lexical.NormalizeQuery(args[0])
		if err != nil || len(terms) == 0 {
			if err == nil {
				err = fmt.Errorf("search query has no lexical terms")
			}
			return exitError(exitUsage, err)
		}
		query, err := buildIndexedTaskQuery(opts.repoAddr, nil, filters, false)
		if err != nil {
			return exitError(exitUsage, err)
		}
		return withIndexedStore(cmd, &opts, func(ctx context.Context, store indexstore.Store) error {
			result, err := indexer.SearchTasks(ctx, store, indexstore.SearchQuery{Text: args[0], Filter: query, Limit: filters.limit, Cursor: filters.cursor})
			if err != nil {
				return err
			}
			if err := requireReadEvidence(result.Evidence, opts.allowIncomplete); err != nil {
				return err
			}
			hits := make([]taskSearchHitEnvelope, 0, len(result.Hits))
			for _, hit := range result.Hits {
				record, err := indexedTaskRecord(hit.Task)
				if err != nil {
					return err
				}
				fields := make([]string, len(hit.MatchedFields))
				for i, field := range hit.MatchedFields {
					fields[i] = string(field)
				}
				hits = append(hits, taskSearchHitEnvelope{Score: hit.Score, MatchedFields: fields, Snippet: hit.Snippet, Task: record})
			}
			envelope := taskSearchEnvelope{Schema: "nostrig.task-search.v1", Evidence: result.Evidence, Terms: result.Terms, Hits: hits, NextCursor: result.NextCursor}
			if agentJSON(cmd) {
				return writeJSON(cmd.OutOrStdout(), envelope)
			}
			return emitTaskSearchText(cmd.OutOrStdout(), hits)
		})
	}
	addIndexedReadFlags(cmd, &opts)
	addIndexedTaskFilterFlags(cmd, &filters, true)
	return cmd
}

func newTaskDuplicatesCmd() *cobra.Command {
	opts := indexedReadOptions{}
	var includeDeleted bool
	var limit int
	var cursor string
	cmd := &cobra.Command{Use: "duplicates <id>", Short: "List tasks directly linked as duplicates", Args: cobra.ExactArgs(1)}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		key := indexedTaskKey(opts.repoAddr, args[0])
		return withIndexedStore(cmd, &opts, func(ctx context.Context, store indexstore.Store) error {
			result, err := indexer.ListTaskDuplicates(ctx, store, indexstore.DuplicateQuery{Repository: key.Repository,
				TargetTaskID: key.TaskID, IncludeDeleted: includeDeleted, Limit: limit, Cursor: cursor})
			if err != nil {
				return err
			}
			if err := requireReadEvidence(result.Evidence, opts.allowIncomplete); err != nil {
				return err
			}
			target, err := indexedTaskRecord(result.Target)
			if err != nil {
				return err
			}
			links := make([]taskDuplicateLinkEnvelope, 0, len(result.Links))
			for _, link := range result.Links {
				record, err := indexedTaskRecord(link.Source)
				if err != nil {
					return err
				}
				links = append(links, taskDuplicateLinkEnvelope{Mode: link.Mode, SourceTaskID: link.Source.Key.TaskID,
					TargetTaskID: link.TargetTaskID, Task: record})
			}
			envelope := taskDuplicatesEnvelope{Schema: "nostrig.task-duplicates.v1", Key: result.Target.Key,
				Evidence: result.Evidence, Target: target, Duplicates: links, NextCursor: result.NextCursor}
			if agentJSON(cmd) {
				return writeJSON(cmd.OutOrStdout(), envelope)
			}
			return emitTaskDuplicatesText(cmd.OutOrStdout(), result.Links)
		})
	}
	addIndexedReadFlags(cmd, &opts)
	cmd.Flags().BoolVar(&includeDeleted, "include-deleted", false, "Include soft-deleted duplicate sources")
	cmd.Flags().IntVar(&limit, "limit", 0, "Result page size (default 100, maximum 500)")
	cmd.Flags().StringVar(&cursor, "cursor", "", "Opaque result cursor")
	return cmd
}

func newTaskFindDuplicatesCmd() *cobra.Command {
	opts := indexedReadOptions{}
	var threshold string
	var includeLinked bool
	var includeDeleted bool
	var limit int
	var cursor string
	cmd := &cobra.Command{Use: "find-duplicates", Short: "Find likely duplicate task pairs", Args: cobra.NoArgs}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		thresholdPPM, err := parseDuplicateThresholdPPM(threshold)
		if err != nil {
			return exitError(exitUsage, err)
		}
		return withIndexedStore(cmd, &opts, func(ctx context.Context, store indexstore.Store) error {
			result, err := indexer.FindTaskDuplicates(ctx, store, indexer.FindDuplicatesQuery{Repository: strings.TrimSpace(opts.repoAddr),
				ThresholdPPM: thresholdPPM, IncludeLinked: includeLinked, IncludeDeleted: includeDeleted, Limit: limit, Cursor: cursor})
			if err != nil {
				return err
			}
			if err := requireReadEvidence(result.Evidence, opts.allowIncomplete); err != nil {
				return err
			}
			pairs := make([]taskDuplicatePairEnvelope, 0, len(result.Pairs))
			for _, pair := range result.Pairs {
				left, err := indexedTaskRecord(pair.Left)
				if err != nil {
					return err
				}
				right, err := indexedTaskRecord(pair.Right)
				if err != nil {
					return err
				}
				pairs = append(pairs, taskDuplicatePairEnvelope{ScorePPM: pair.ScorePPM, Classification: pair.Classification,
					SharedTerms: pair.SharedTerms, Left: left, Right: right})
			}
			envelope := taskFindDuplicatesEnvelope{Schema: "nostrig.task-find-duplicates.v1", Evidence: result.Evidence,
				ScoringVersion: result.ScoringVersion, ThresholdPPM: result.ThresholdPPM, Pairs: pairs, NextCursor: result.NextCursor}
			if agentJSON(cmd) {
				return writeJSON(cmd.OutOrStdout(), envelope)
			}
			return emitTaskFindDuplicatesText(cmd.OutOrStdout(), result.Pairs)
		})
	}
	addIndexedReadFlags(cmd, &opts)
	cmd.Flags().StringVar(&threshold, "threshold", "0.75", "Duplicate score threshold as an exact decimal in (0,1]")
	cmd.Flags().BoolVar(&includeLinked, "include-linked", false, "Include pairs already linked by duplicate_of")
	cmd.Flags().BoolVar(&includeDeleted, "include-deleted", false, "Include soft-deleted tasks")
	cmd.Flags().IntVar(&limit, "limit", 0, "Result page size (default 100, maximum 500)")
	cmd.Flags().StringVar(&cursor, "cursor", "", "Opaque result cursor")
	return cmd
}

func parseDuplicateThresholdPPM(value string) (int32, error) {
	raw := strings.TrimSpace(value)
	if raw == "" || strings.ContainsAny(raw, "+-eE%") {
		return 0, fmt.Errorf("--threshold must be an exact decimal in (0,1] with at most 6 fractional digits")
	}
	parts := strings.Split(raw, ".")
	if len(parts) > 2 || (parts[0] != "0" && parts[0] != "1") {
		return 0, fmt.Errorf("--threshold must be an exact decimal in (0,1] with at most 6 fractional digits")
	}
	fraction := ""
	if len(parts) == 2 {
		fraction = parts[1]
		if fraction == "" || len(fraction) > 6 {
			return 0, fmt.Errorf("--threshold must be an exact decimal in (0,1] with at most 6 fractional digits")
		}
	}
	for _, digit := range fraction {
		if digit < '0' || digit > '9' {
			return 0, fmt.Errorf("--threshold must be an exact decimal in (0,1] with at most 6 fractional digits")
		}
	}
	if parts[0] == "1" {
		if strings.Trim(fraction, "0") != "" {
			return 0, fmt.Errorf("--threshold must be an exact decimal in (0,1] with at most 6 fractional digits")
		}
		return lexical.DuplicateScoreMaxPPM, nil
	}
	fraction += strings.Repeat("0", 6-len(fraction))
	ppm, err := strconv.ParseInt(fraction, 10, 32)
	if err != nil || ppm < 1 {
		return 0, fmt.Errorf("--threshold must be an exact decimal in (0,1] with at most 6 fractional digits")
	}
	return int32(ppm), nil
}

func runIndexedTaskList(cmd *cobra.Command, queryOpts taskQueryOptions, legacy taskFilterOptions, filters indexedTaskFilterOptions, indexDB string, allowIncomplete, count bool) error {
	if queryOpts.timeout <= 0 {
		return exitError(exitUsage, fmt.Errorf("--timeout must be positive"))
	}
	filters.statuses, filters.assignee, filters.labels, filters.queue = legacy.statuses, legacy.assignee, legacy.labels, legacy.queue
	opts := indexedReadOptions{indexDB: indexDB, repoAddr: queryOpts.repoAddr, timeout: queryOpts.timeout, allowIncomplete: allowIncomplete}
	if err := resolveIndexedReadOptions(cmd, &opts); err != nil {
		return err
	}
	query, err := buildIndexedTaskQuery(opts.repoAddr, queryOpts.taskIDs, filters, true)
	if err != nil {
		return exitError(exitUsage, err)
	}
	return withIndexedStore(cmd, &opts, func(ctx context.Context, store indexstore.Store) error {
		if count {
			for _, flag := range []string{"limit", "cursor", "sort", "desc"} {
				if cmd.Flags().Changed(flag) {
					return exitError(exitUsage, fmt.Errorf("--count cannot be combined with pagination or sort flags"))
				}
			}
			query.Limit, query.Cursor, query.Sort, query.Direction = 0, "", "", ""
			result, err := indexer.CountTasks(ctx, store, query)
			if err != nil {
				return err
			}
			evidence, err := qualifyCountRead(ctx, store, query, result.Count, allowIncomplete)
			if err != nil {
				return err
			}
			if agentJSON(cmd) {
				return writeJSON(cmd.OutOrStdout(), taskCountEnvelope{Schema: "nostrig.task-count.v1", Count: result.Count, Evidence: evidence})
			}
			if err := writeIncompleteReadHeader(cmd.OutOrStdout(), evidence, allowIncomplete); err != nil {
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "%d\n", result.Count)
			return err
		}
		result, err := indexer.ReadTasks(ctx, store, query)
		if err != nil {
			return err
		}
		if err := requireReadEvidence(result.Evidence, allowIncomplete); err != nil {
			return err
		}
		records := make([]taskRecordJSON, 0, len(result.Tasks))
		for _, task := range result.Tasks {
			record, err := indexedTaskRecord(task)
			if err != nil {
				return err
			}
			records = append(records, record)
		}
		if agentJSON(cmd) {
			return writeJSON(cmd.OutOrStdout(), taskListEnvelope{Schema: "nostrig.task-list.v1", Count: len(records), Tasks: records, NextCursor: result.NextCursor, Evidence: result.Evidence})
		}
		if err := writeIncompleteReadHeader(cmd.OutOrStdout(), result.Evidence, allowIncomplete); err != nil {
			return err
		}
		return emitTaskRecordsText(cmd.OutOrStdout(), records)
	})
}

func resolveIndexedReadOptions(cmd *cobra.Command, opts *indexedReadOptions) error {
	if opts == nil {
		return exitError(exitUsage, fmt.Errorf("indexed read options are required"))
	}
	repoChanged := commandFlagChanged(cmd, "repo-addr")
	indexChanged := commandFlagChanged(cmd, "index-db")
	if repoChanged && strings.TrimSpace(opts.repoAddr) == "" {
		return exitError(exitUsage, fmt.Errorf("explicit repository address must not be empty"))
	}
	if indexChanged && strings.TrimSpace(opts.indexDB) == "" {
		return exitError(exitIncomplete, fmt.Errorf("explicit index path must not be empty"))
	}
	overrides := workspace.Overrides{}
	if opts.resolveRelays && commandFlagChanged(cmd, "relay") {
		overrides.Relays = &opts.relays
	}
	lookup := func(key string) (string, bool) {
		if key == "MANIFEST_SIGNER_REF" {
			return "", false
		}
		if !opts.resolveRelays && (key == "MANIFEST_RELAYS" || key == "NOSTR_RELAYS" || key == "NOSTR_RELAY") {
			return "", false
		}
		if (repoChanged && key == "MANIFEST_REPO_ADDR") || (indexChanged && key == "MANIFEST_INDEX_DB") {
			return "", false
		}
		value, ok := envutil.Lookup(key)
		if ok && strings.TrimSpace(value) == "" {
			return "", false
		}
		return value, ok
	}
	resolved, err := workspace.Resolve(workspace.ResolveOptions{LookupEnv: lookup, Overrides: overrides})
	if err != nil {
		return exitError(exitUsage, err)
	}
	if repoChanged {
		resolved.RepositoryAddr = strings.TrimSpace(opts.repoAddr)
	}
	if indexChanged {
		resolved.IndexPath, err = filepath.Abs(strings.TrimSpace(opts.indexDB))
		if err != nil {
			return exitError(exitIncomplete, fmt.Errorf("resolve explicit index path: %w", err))
		}
	}
	opts.repoAddr = resolved.RepositoryAddr
	opts.indexDB = resolved.IndexPath
	if opts.resolveRelays {
		opts.relays = resolved.Relays
	}
	return nil
}

func withIndexedStore(cmd *cobra.Command, opts *indexedReadOptions, fn func(context.Context, indexstore.Store) error) error {
	if err := resolveIndexedReadOptions(cmd, opts); err != nil {
		return err
	}
	if strings.TrimSpace(opts.repoAddr) == "" {
		return exitError(exitUsage, fmt.Errorf("--repo-addr or MANIFEST_REPO_ADDR is required"))
	}
	if strings.TrimSpace(opts.indexDB) == "" {
		return exitError(exitIncomplete, fmt.Errorf("--index-db or MANIFEST_INDEX_DB is required"))
	}
	if opts.timeout <= 0 {
		return exitError(exitUsage, fmt.Errorf("--timeout must be positive"))
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), opts.timeout)
	defer cancel()
	store, err := indexsqlite.OpenReadOnly(ctx, strings.TrimSpace(opts.indexDB), indexsqlite.Options{})
	if err != nil {
		if errors.Is(err, indexstore.ErrIntegrityViolation) || errors.Is(err, indexstore.ErrCorruptCanonicalJSON) || errors.Is(err, indexstore.ErrCorruptReplayBasis) {
			return err
		}
		return exitError(exitIncomplete, fmt.Errorf("open task index: %w", err))
	}
	defer store.Close()
	return fn(ctx, store)
}

func indexedTaskKey(repository, taskID string) indexstore.TaskKey {
	return indexstore.TaskKey{Repository: strings.TrimSpace(repository), TaskID: strings.TrimPrefix(strings.TrimSpace(taskID), "task:")}
}

func qualifyTaskRead(ctx context.Context, store indexstore.Store, key indexstore.TaskKey, allowIncomplete bool) (indexer.TaskReadEvidence, error) {
	result, found, err := indexer.ReadTaskShow(ctx, store, key)
	if err != nil {
		return indexer.TaskReadEvidence{}, err
	}
	if !found {
		return indexer.TaskReadEvidence{}, fmt.Errorf("%w: task %s", indexstore.ErrRevisionNotFound, key.TaskID)
	}
	if err := requireReadEvidence(result.Evidence, allowIncomplete); err != nil {
		return indexer.TaskReadEvidence{}, err
	}
	return result.Evidence, nil
}

func requireReadEvidence(evidence indexer.TaskReadEvidence, allowIncomplete bool) error {
	if evidence.Authoritative || allowIncomplete {
		return nil
	}
	return fmt.Errorf("%w: coverage=%s completeness=%s missing_seed_provenance=%t pending=%d",
		indexstore.ErrHistoryIncomplete, evidence.CoverageState, evidence.Completeness, evidence.MissingSeedProvenance, evidence.PendingCount)
}

func qualifyCountRead(ctx context.Context, store indexstore.Store, query indexstore.TaskQuery, expected uint64, allowIncomplete bool) (indexer.TaskReadEvidence, error) {
	pageQuery := query
	pageQuery.Limit, pageQuery.Cursor, pageQuery.Sort, pageQuery.Direction = 500, "", indexstore.TaskSortTaskID, indexstore.SortAscending
	var seen uint64
	var evidence indexer.TaskReadEvidence
	for {
		page, err := indexer.ReadTasks(ctx, store, pageQuery)
		if err != nil {
			return indexer.TaskReadEvidence{}, err
		}
		if err := requireReadEvidence(page.Evidence, allowIncomplete); err != nil {
			return indexer.TaskReadEvidence{}, err
		}
		if evidence.GenerationID == "" {
			evidence = page.Evidence
		} else if evidence.Repository != page.Evidence.Repository || evidence.GenerationID != page.Evidence.GenerationID {
			return indexer.TaskReadEvidence{}, fmt.Errorf("%w: count enumeration changed active generation", indexstore.ErrIntegrityViolation)
		} else {
			evidence.Authoritative = evidence.Authoritative && page.Evidence.Authoritative
			evidence.MissingSeedProvenance = evidence.MissingSeedProvenance || page.Evidence.MissingSeedProvenance
			if page.Evidence.PendingCount > evidence.PendingCount {
				evidence.PendingCount = page.Evidence.PendingCount
			}
			if evidence.Completeness == indexstore.CompletenessComplete && page.Evidence.Completeness != indexstore.CompletenessComplete {
				evidence.Completeness = page.Evidence.Completeness
			}
			if evidence.CoverageState == indexstore.CompletenessComplete && page.Evidence.CoverageState != indexstore.CompletenessComplete {
				evidence.CoverageState = page.Evidence.CoverageState
				evidence.CoverageReason = page.Evidence.CoverageReason
			}
		}
		seen += uint64(len(page.Tasks))
		if page.NextCursor == "" {
			break
		}
		pageQuery.Cursor = page.NextCursor
	}
	if seen != expected {
		return indexer.TaskReadEvidence{}, fmt.Errorf("%w: indexed count %d disagrees with enumerated count %d", indexstore.ErrIntegrityViolation, expected, seen)
	}
	return evidence, nil
}

func writeIncompleteReadHeader(writer io.Writer, evidence indexer.TaskReadEvidence, allowIncomplete bool) error {
	if !allowIncomplete || evidence.Authoritative {
		return nil
	}
	_, err := fmt.Fprintf(writer, "# generation=%s coverage=%s completeness=%s missing_seed_provenance=%t pending=%d authoritative=false\n",
		evidence.GenerationID, evidence.CoverageState, evidence.Completeness, evidence.MissingSeedProvenance, evidence.PendingCount)
	return err
}

func buildIndexedTaskQuery(repository string, taskIDs []string, opts indexedTaskFilterOptions, includeSort bool) (indexstore.TaskQuery, error) {
	if opts.limit < 0 || opts.limit > 500 {
		return indexstore.TaskQuery{}, fmt.Errorf("--limit must be between 1 and 500 when set")
	}
	query := indexstore.TaskQuery{Repository: strings.TrimSpace(repository), TaskIDs: cleanStrings(taskIDs), Statuses: cleanStrings(opts.statuses),
		Assignees: cleanStrings([]string{opts.assignee}), Priorities: append([]int32(nil), opts.priorities...), IssueTypes: cleanStrings(opts.issueTypes),
		Queues: cleanStrings([]string{opts.queue}), ParentIDs: cleanStrings(opts.parents), Labels: indexstore.StringSetPredicate{All: cleanStrings(opts.labels), Any: cleanStrings(opts.labelAny)},
		IncludeDeleted: opts.includeDeleted, Limit: opts.limit, Cursor: strings.TrimSpace(opts.cursor)}
	for _, raw := range cleanStrings(opts.statusCategories) {
		category := protocol.StatusCategory(strings.ToLower(raw))
		if !category.Valid() {
			return indexstore.TaskQuery{}, fmt.Errorf("invalid --status-category %q", raw)
		}
		query.StatusCategories = append(query.StatusCategories, category)
	}
	var err error
	if query.CreatedAt, err = parseCLIInt64Range(opts.createdAfter, opts.createdBefore, "created"); err != nil {
		return indexstore.TaskQuery{}, err
	}
	if query.UpdatedAt, err = parseCLIInt64Range(opts.updatedAfter, opts.updatedBefore, "updated"); err != nil {
		return indexstore.TaskQuery{}, err
	}
	if query.DueAt, err = parseCLIInt64Range(opts.dueAfter, opts.dueBefore, "due"); err != nil {
		return indexstore.TaskQuery{}, err
	}
	if includeSort {
		query.Sort = indexstore.TaskSortField(strings.TrimSpace(opts.sort))
		if query.Sort != "" && query.Sort != indexstore.TaskSortTaskID && query.Sort != indexstore.TaskSortTitle && query.Sort != indexstore.TaskSortCreatedAt &&
			query.Sort != indexstore.TaskSortUpdatedAt && query.Sort != indexstore.TaskSortDueAt && query.Sort != indexstore.TaskSortPriority {
			return indexstore.TaskQuery{}, fmt.Errorf("invalid --sort %q", opts.sort)
		}
		if opts.desc {
			query.Direction = indexstore.SortDescending
		}
	}
	return query, nil
}

func parseCLIInt64Range(minRaw, maxRaw, name string) (indexstore.Int64Range, error) {
	min, err := parseCLITime(minRaw)
	if err != nil {
		return indexstore.Int64Range{}, fmt.Errorf("invalid --%s-after: %w", name, err)
	}
	max, err := parseCLITime(maxRaw)
	if err != nil {
		return indexstore.Int64Range{}, fmt.Errorf("invalid --%s-before: %w", name, err)
	}
	if min != nil && max != nil && *min > *max {
		return indexstore.Int64Range{}, fmt.Errorf("--%s-after exceeds --%s-before", name, name)
	}
	return indexstore.Int64Range{Min: min, Max: max}, nil
}

func parseCLITime(value string) (*int64, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil, nil
	}
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil {
		return &seconds, nil
	}
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return nil, fmt.Errorf("expected RFC3339 or Unix seconds")
	}
	seconds := parsed.UTC().Unix()
	return &seconds, nil
}

func parseRevisionSelector(value string) (history.RevisionSelector, error) {
	value = strings.TrimSpace(value)
	if value == "active" {
		return history.RevisionSelector{Kind: history.RevisionActive}, nil
	}
	if len(value) == 64 && validCLIHex(value) {
		return history.RevisionSelector{Kind: history.RevisionEvent, EventID: strings.ToLower(value)}, nil
	}
	kind, body, found := strings.Cut(value, ":")
	if !found || strings.TrimSpace(body) == "" {
		return history.RevisionSelector{}, fmt.Errorf("invalid revision selector %q", value)
	}
	switch kind {
	case "event":
		if len(body) != 64 || !validCLIHex(body) {
			return history.RevisionSelector{}, fmt.Errorf("invalid event revision %q", body)
		}
		return history.RevisionSelector{Kind: history.RevisionEvent, EventID: strings.ToLower(body)}, nil
	case "projection":
		if len(body) != 64 || !validCLIHex(body) {
			return history.RevisionSelector{}, fmt.Errorf("invalid projection revision %q", body)
		}
		return history.RevisionSelector{Kind: history.RevisionProjection, ProjectionRevision: strings.ToLower(body)}, nil
	case "frontier":
		members := cleanStrings(strings.Split(body, ","))
		if len(members) == 0 {
			return history.RevisionSelector{}, fmt.Errorf("frontier revision requires event IDs")
		}
		seen := make(map[string]struct{}, len(members))
		for i, member := range members {
			member = strings.ToLower(member)
			if len(member) != 64 || !validCLIHex(member) {
				return history.RevisionSelector{}, fmt.Errorf("invalid frontier event %q", member)
			}
			if _, duplicate := seen[member]; duplicate {
				return history.RevisionSelector{}, fmt.Errorf("duplicate frontier event %s", member)
			}
			seen[member], members[i] = struct{}{}, member
		}
		return history.RevisionSelector{Kind: history.RevisionFrontier, Frontier: members}, nil
	default:
		return history.RevisionSelector{}, fmt.Errorf("unsupported revision selector %q", kind)
	}
}

func validCLIHex(value string) bool {
	for _, char := range value {
		if !(char >= '0' && char <= '9' || char >= 'a' && char <= 'f' || char >= 'A' && char <= 'F') {
			return false
		}
	}
	return value != ""
}

func relayDiffStreams(repository string, relays []string, upper time.Time) ([]indexer.RepositoryStream, error) {
	until := upper.UTC().Unix()
	operations, err := indexer.OperationFilters(repository, indexer.QueryBounds{Until: &until})
	if err != nil {
		return nil, err
	}
	checkpoints, err := indexer.CheckpointFilters(repository, indexer.QueryBounds{Until: &until})
	if err != nil {
		return nil, err
	}
	streams := make([]indexer.RepositoryStream, 0, len(relays)*2)
	for _, relay := range cleanStrings(relays) {
		streams = append(streams,
			indexer.RepositoryStream{Repository: repository, Relay: relay, Query: operations, LowerBound: 0, UpperBound: until},
			indexer.RepositoryStream{Repository: repository, Relay: relay, Query: checkpoints, LowerBound: 0, UpperBound: until})
	}
	return streams, nil
}

func indexedTaskRecord(task indexstore.TaskRecord) (taskRecordJSON, error) {
	var checkpoint protocol.TaskCheckpointV3
	if err := json.Unmarshal(task.CheckpointJSON, &checkpoint); err != nil {
		return taskRecordJSON{}, fmt.Errorf("decode indexed task %s: %w", task.Key.TaskID, err)
	}
	return indexedTaskStateRecord(checkpoint.Task, task.ProjectionRevision)
}

func indexedTaskStateRecord(state protocol.TaskStateV3, revision string) (taskRecordJSON, error) {
	issue, err := materializer.ProjectV3ToV2(state)
	if err != nil {
		return taskRecordJSON{}, err
	}
	doc, err := taskmodel.FromProto(issue)
	if err != nil {
		return taskRecordJSON{}, err
	}
	return taskRecordJSON{Revision: revision, EvidenceIDs: issueEvidenceIDs(issue), Task: doc}, nil
}

func filterDeletedComments(input []indexstore.CommentProjection) []indexstore.CommentProjection {
	output := make([]indexstore.CommentProjection, 0, len(input))
	for _, projection := range input {
		if !projection.Current.Deleted {
			output = append(output, projection)
		}
	}
	return output
}

func emitTaskShowText(w io.Writer, result taskShowEnvelope) error {
	if _, err := fmt.Fprintf(w, "task\t%s\t%s\t%s\t%s\n", result.Task.ID, result.Task.Status, result.ProjectionRevision, result.Task.Title); err != nil {
		return err
	}
	for _, edge := range result.Dependencies {
		if _, err := fmt.Fprintf(w, "dependency\t%s\t%s\t%s\t%s\n", edge.EdgeID, edge.Type, edge.Source.TaskID, edge.TargetTaskID); err != nil {
			return err
		}
	}
	for _, projection := range result.Comments {
		body := projection.Current.Body
		if projection.Current.Deleted {
			body = "[deleted]"
		}
		if _, err := fmt.Fprintf(w, "%s\t%s\t%s\t%d\t%s\n", projection.Current.Mode, projection.Current.ID, projection.Current.Creator, projection.Current.CreatedAt, body); err != nil {
			return err
		}
	}
	for _, conflict := range result.Conflicts {
		if _, err := fmt.Fprintf(w, "conflict\t%s\t%s\t%s\t%s\n", conflict.Field, conflict.Kind, conflict.WinnerEventID, conflict.LoserEventID); err != nil {
			return err
		}
	}
	return nil
}

func emitTaskHistoryText(w io.Writer, entries []history.HistoryEntry, includePayload bool) error {
	if _, err := fmt.Fprintln(w, "created_at\tevent_id\tactor\toperation\tdisposition\teffect\tchanged_paths"); err != nil {
		return err
	}
	for _, entry := range entries {
		paths := make([]string, len(entry.Changes))
		for i, change := range entry.Changes {
			paths[i] = change.Path
		}
		if _, err := fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", time.Unix(entry.OccurredAt, 0).UTC().Format(time.RFC3339),
			entry.EventID, entry.Actor, entry.Operation, entry.Disposition, entry.Effect, strings.Join(paths, ",")); err != nil {
			return err
		}
		for _, conflict := range entry.Conflicts {
			if includePayload {
				if _, err := fmt.Fprintf(w, "conflict\t%s\t%s\t%s\t%s\t%s\t%s\n", conflict.Field, conflict.Kind, conflict.WinnerEventID, conflict.LoserEventID, conflict.WinnerValue, conflict.LoserValue); err != nil {
					return err
				}
			} else if _, err := fmt.Fprintf(w, "conflict\t%s\t%s\t%s\t%s\n", conflict.Field, conflict.Kind, conflict.WinnerEventID, conflict.LoserEventID); err != nil {
				return err
			}
		}
	}
	return nil
}

func emitTaskDiffText(w io.Writer, diffs []history.FieldDiff) error {
	for _, diff := range diffs {
		prefix := "~"
		switch diff.Kind {
		case history.ChangeAdded:
			prefix = "+"
		case history.ChangeRemoved:
			prefix = "-"
		}
		if strings.HasPrefix(diff.Path, "/conflicts/") {
			prefix = "!"
		}
		if _, err := fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", prefix, diff.Path, diff.Before, diff.After); err != nil {
			return err
		}
	}
	return nil
}

func duplicateTableCell(value string) string {
	return strings.NewReplacer("\t", " ", "\r", " ", "\n", " ").Replace(value)
}

func emitTaskDuplicatesText(w io.Writer, links []indexer.TaskDuplicateLink) error {
	if _, err := fmt.Fprintln(w, "mode\tsource_task_id\ttarget_task_id\tstatus\tprojection_revision\ttitle"); err != nil {
		return err
	}
	for _, link := range links {
		var checkpoint protocol.TaskCheckpointV3
		if err := json.Unmarshal(link.Source.CheckpointJSON, &checkpoint); err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", link.Mode, link.Source.Key.TaskID, link.TargetTaskID,
			checkpoint.Task.Status, link.Source.ProjectionRevision, duplicateTableCell(checkpoint.Task.Title)); err != nil {
			return err
		}
	}
	return nil
}

func emitTaskFindDuplicatesText(w io.Writer, pairs []indexer.TaskDuplicatePair) error {
	if _, err := fmt.Fprintln(w, "score_ppm\tclassification\tleft_task_id\tright_task_id\tleft_title\tright_title"); err != nil {
		return err
	}
	for _, pair := range pairs {
		var left, right protocol.TaskCheckpointV3
		if err := json.Unmarshal(pair.Left.CheckpointJSON, &left); err != nil {
			return err
		}
		if err := json.Unmarshal(pair.Right.CheckpointJSON, &right); err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%s\t%s\n", pair.ScorePPM, pair.Classification,
			pair.Left.Key.TaskID, pair.Right.Key.TaskID, duplicateTableCell(left.Task.Title), duplicateTableCell(right.Task.Title)); err != nil {
			return err
		}
	}
	return nil
}

func emitTaskSearchText(w io.Writer, hits []taskSearchHitEnvelope) error {
	if _, err := fmt.Fprintln(w, "score\ttask_id\tstatus\tprojection_revision\ttitle\tsnippet"); err != nil {
		return err
	}
	for _, hit := range hits {
		if _, err := fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%s\t%s\n", hit.Score, hit.Task.Task.ID, hit.Task.Task.Status, hit.Task.Revision, hit.Task.Task.Title, hit.Snippet); err != nil {
			return err
		}
	}
	return nil
}
