package main

import (
	"context"
	"fmt"
	"io"

	"github.com/chebizarro/nostrig/internal/bdcompat"
	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/spf13/cobra"
)

func newCommentCmd(options *globalOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:           "comment",
		Short:         "Add or list task comments",
		SilenceUsage:  true,
		SilenceErrors: true,
		Args:          cobra.ArbitraryArgs,
		RunE:          unknownSubcommand,
	}
	cmd.AddCommand(newCommentAddCmd(options), newCommentListCmd(options))
	return cmd
}

func newCommentAddCmd(options *globalOptions) *cobra.Command {
	var parent, format string
	cmd := &cobra.Command{
		Use:   "add <id> <body>",
		Short: "Add a comment to a task",
		Args:  exactArgs(2),
	}
	cmd.RunE = func(cmd *cobra.Command, positional []string) error {
		return withMutation(cmd, options, positional[0], func(mutation mutationContext) (string, map[string]any, error) {
			params, err := cliapp.CommentParams(cliapp.CommentMutationRequest{
				TaskID:      mutation.revision.Identifier.Key.TaskID,
				BaseEventID: mutation.revision.BaseEventID,
				Body:        positional[1], Format: format, ParentID: parent,
			})
			return cliapp.OpTaskCommentAdd, params, err
		})
	}
	cmd.Flags().StringVar(&parent, "parent", "", "Parent comment ID for a threaded reply")
	cmd.Flags().StringVar(&format, "format", "", "Comment body format")
	return cmd
}

// newNoteCmd appends an immutable note.
//
// Notes are append-only by construction: exposing edit or delete grammar would
// imply a rewrite capability the note operation does not have.
func newNoteCmd(options *globalOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "note <id> <body>",
		Short: "Append an immutable note to a task",
		Args:  exactArgs(2),
	}
	cmd.RunE = func(cmd *cobra.Command, positional []string) error {
		return withMutation(cmd, options, positional[0], func(mutation mutationContext) (string, map[string]any, error) {
			params, err := cliapp.CommentParams(cliapp.CommentMutationRequest{
				TaskID:      mutation.revision.Identifier.Key.TaskID,
				BaseEventID: mutation.revision.BaseEventID,
				Body:        positional[1],
			})
			return cliapp.OpTaskNoteAdd, params, err
		})
	}
	return cmd
}

func newCommentListCmd(options *globalOptions) *cobra.Command {
	var limit int
	cmd := &cobra.Command{
		Use:   "list <id>",
		Short: "List indexed comments for a task",
		Args:  exactArgs(1),
	}
	cmd.RunE = func(cmd *cobra.Command, positional []string) error {
		return withStore(cmd, options, func(ctx context.Context, store indexstore.Store, config bdcompat.ResolvedConfig) error {
			result, err := options.runtime().Comments(ctx, store, cliapp.CommentsRequest{
				Repository: config.RepositoryAddr, Identifier: positional[0], Limit: limit,
				AllowIncomplete: options.allowIncomplete,
			})
			if err != nil {
				return err
			}
			payload := map[string]any{
				"id": bdcompat.DisplayIdentifier(
					result.Identifier.Key.TaskID, result.Identifier.DisplayAlias, ""),
				"canonical_id": result.Identifier.Key.TaskID,
				"comments":     nonNilComments(result.Comments),
				"count":        len(result.Comments),
			}
			return emit(cmd, options, "comment list", payload, func(w io.Writer) error {
				if _, err := fmt.Fprintln(w, "comment_id\tparent_id\tauthor\tcreated_at\tbody"); err != nil {
					return err
				}
				for _, comment := range result.Comments {
					created := comment.CreatedAt
					if _, err := fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n",
						comment.CommentID, comment.ParentID, cell(comment.Author),
						timestampCell(&created), cell(comment.Body)); err != nil {
						return err
					}
				}
				return nil
			})
		})
	}
	cmd.Flags().IntVar(&limit, "limit", 0, "Maximum comments to return")
	return cmd
}

func nonNilComments(comments []cliapp.CommentView) []cliapp.CommentView {
	if comments == nil {
		return []cliapp.CommentView{}
	}
	return comments
}
