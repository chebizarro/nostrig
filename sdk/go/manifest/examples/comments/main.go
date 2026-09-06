// Command comments demonstrates the comment:write scope profile.
//
// comment:write admits exactly two methods -- adding a comment and adding a note
// -- and admits nothing that edits or deletes one. Adding a comment is speech;
// rewriting or removing another's is moderation, and no v1 profile grants it.
//
//	go run ./sdk/go/manifest/examples/comments --repository <coord> --grant <event-id> --task <task-id>
package main

import (
	"context"
	"fmt"
	"os"

	manifest "github.com/chebizarro/nostrig/sdk/go/manifest"
	"github.com/chebizarro/nostrig/sdk/go/manifest/examples/internal/demo"
)

func main() {
	if err := Run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "comments: %v\n", err)
		os.Exit(1)
	}
}

// Run is exported so the hermetic test exercises exactly this code.
func Run(args []string) error {
	options, err := demo.Parse("comments", args)
	if err != nil {
		return err
	}
	client, err := demo.Client(options, manifest.ScopeCommentWrite)
	if err != nil {
		return err
	}
	ctx := context.Background()

	prepared, err := client.PrepareMutation(ctx, options.Repository, manifest.MethodTaskCommentAdd,
		map[string]any{"task_id": options.Task, "body": "noted by an integration"})
	if err := demo.Report("prepare (task/comment-add)", dataOf(prepared), err); err != nil {
		return err
	}

	// Moderation is outside the profile, and reading is a different profile:
	// both refuse locally, with the coordinator's own wording.
	edited, err := client.PrepareMutation(ctx, options.Repository, manifest.MethodTaskCommentEdit,
		map[string]any{"task_id": options.Task})
	if err := demo.Report("prepare (task/comment-edit)", dataOf(edited), err); err != nil {
		return err
	}
	read, err := client.Comments(ctx, manifest.CommentsInput{Repository: options.Repository, Task: options.Task})
	return demo.Report("comments (task/get)", dataOf(read), err)
}

func dataOf(response *manifest.Response) []byte {
	if response == nil {
		return nil
	}
	return response.Data
}
