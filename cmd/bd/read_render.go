package main

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/bdcompat"
	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/spf13/cobra"
)

// emit is the single publication path for every bd read command.
//
// It renders completely into an output transaction first and commits to stdout
// only once rendering succeeded, so a failure mid-render can never leave a
// half-written table or a truncated JSON object behind. Warnings go to stderr
// so they cannot corrupt machine-readable output.
func emit(cmd *cobra.Command, options *globalOptions, command string, data any, text func(io.Writer) error) error {
	if options.json {
		return bdcompat.RenderResult(cmd.Context(), cmd.OutOrStdout(), bdcompat.ResultEnvelope{
			Command: command, Data: data,
		})
	}
	transaction := cliapp.NewOutputTransaction(0, "")
	defer transaction.Close()
	if err := text(transaction); err != nil {
		return bdcompat.WithCommand(command, err)
	}
	return transaction.CommitTo(cmd.Context(), cmd.OutOrStdout())
}

// taskViewFrom projects one indexed task into the Beads presentation.
//
// When the caller has no resolver-supplied alias, the task's own certified
// display-alias metadata is used. Without this, `bd list` would print canonical
// IDs while `bd show bd-a3f8` printed the alias, and the two would not be
// copy-pasteable into each other.
func taskViewFrom(state protocol.TaskStateV3, displayAlias string) bdcompat.TaskView {
	if strings.TrimSpace(displayAlias) == "" {
		displayAlias = strings.TrimSpace(state.Metadata[protocol.DisplayAliasMetadataKey])
	}
	return bdcompat.PresentTask(bdcompat.TaskProjection{
		CanonicalID:      state.ID,
		PermanentAlias:   displayAlias,
		Aliases:          state.Aliases,
		Title:            state.Title,
		Status:           state.Status,
		Category:         state.StatusCategory,
		ManifestPriority: manifestPriority(state.Priority),
		Pinned:           state.Pinned,
		Hooked:           state.Hooked,
	})
}

// manifestPriority renders the projected numeric priority as the canonical
// P-level. Manifest's out-of-band P9 is preserved verbatim so the presentation
// layer can mark it unrepresentable instead of rewriting it.
func manifestPriority(priority *int32) string {
	if priority == nil {
		return ""
	}
	return fmt.Sprintf("P%d", *priority)
}

// taskViewsFromRecords projects a page of query rows.
func taskViewsFromRecords(records []indexstore.TaskRecord) ([]bdcompat.TaskView, error) {
	views := make([]bdcompat.TaskView, 0, len(records))
	for _, record := range records {
		state, err := indexer.DecodeTaskState(record)
		if err != nil {
			return nil, err
		}
		views = append(views, taskViewFrom(state, ""))
	}
	return views, nil
}

// qualifyViews enforces the presentation-completeness rule: a projection that
// cannot be represented honestly in the Beads vocabulary is an incomplete
// result, not a silently altered one.
func qualifyViews(views []bdcompat.TaskView, allowIncomplete bool) error {
	if allowIncomplete {
		return nil
	}
	for _, view := range views {
		if len(view.IncompleteReasons) == 0 {
			continue
		}
		return cliapp.Incomplete("projection_unrepresentable",
			"rerun with --allow-incomplete to emit the qualified projection",
			fmt.Errorf("task %s cannot be represented in the Beads vocabulary: %s",
				view.DisplayID, strings.Join(view.IncompleteReasons, "; ")))
	}
	return nil
}

const taskTableHeader = "id\tstatus\tpriority\tpinned\thooked\ttitle"

func writeTaskTable(w io.Writer, views []bdcompat.TaskView) error {
	if _, err := fmt.Fprintln(w, taskTableHeader); err != nil {
		return err
	}
	for _, view := range views {
		if _, err := fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n",
			view.DisplayID, view.Status, priorityCell(view), boolCell(view.Pinned),
			boolCell(view.Hooked), cell(view.Title)); err != nil {
			return err
		}
	}
	return nil
}

func priorityCell(view bdcompat.TaskView) string {
	if view.Priority == nil {
		if view.ManifestPrio != "" {
			return view.ManifestPrio
		}
		return "-"
	}
	return strconv.Itoa(*view.Priority)
}

func boolCell(value bool) string {
	if value {
		return "yes"
	}
	return "no"
}

// cell neutralizes separators so one field can never split a row.
func cell(value string) string {
	return strings.NewReplacer("\t", " ", "\r", " ", "\n", " ").Replace(value)
}

func timestampCell(value *int64) string {
	if value == nil {
		return "-"
	}
	return time.Unix(*value, 0).UTC().Format(time.RFC3339)
}

var _ = context.Background
