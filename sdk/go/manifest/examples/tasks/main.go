// Command tasks demonstrates the task:read and task:write scope profiles.
//
// Reads answer from the projection. Writes do NOT: prepareMutation returns an
// unsigned command, the caller signs it, and submitSignedMutation forwards those
// exact bytes to the coordinator, which authorizes and publishes them as signed
// Nostr state. This program stops after preparation, because signing is the
// caller's job and this example holds no key.
//
//	go run ./sdk/go/manifest/examples/tasks --repository <coord> --grant <event-id>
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
		fmt.Fprintf(os.Stderr, "tasks: %v\n", err)
		os.Exit(1)
	}
}

// Run is exported so the hermetic test exercises exactly this code.
func Run(args []string) error {
	options, err := demo.Parse("tasks", args)
	if err != nil {
		return err
	}
	client, err := demo.Client(options, manifest.ScopeTaskRead, manifest.ScopeTaskWrite)
	if err != nil {
		return err
	}
	ctx := context.Background()

	// task:read
	listed, err := client.Tasks(ctx, manifest.TasksInput{Repository: options.Repository, Limit: 5})
	if err := demo.Report("tasks (task/list)", dataOf(listed), err); err != nil {
		return err
	}
	found, err := client.Search(ctx, manifest.SearchInput{Repository: options.Repository, Text: "release", Limit: 5})
	if err := demo.Report("search (task/search)", dataOf(found), err); err != nil {
		return err
	}

	// task:write -- prepared, never signed here.
	prepared, err := client.PrepareMutation(ctx, options.Repository, manifest.MethodTaskCreate,
		map[string]any{"title": "filed by an integration"})
	if err := demo.Report("prepare (task/create)", dataOf(prepared), err); err != nil {
		return err
	}

	// Outside both profiles: refused locally, before anything is signed or sent.
	deleted, err := client.PrepareMutation(ctx, options.Repository, manifest.MethodTaskDelete,
		map[string]any{"task_id": options.Task})
	return demo.Report("prepare (task/delete)", dataOf(deleted), err)
}

func dataOf(response *manifest.Response) []byte {
	if response == nil {
		return nil
	}
	return response.Data
}
