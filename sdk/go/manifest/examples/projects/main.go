// Command projects demonstrates the project:read scope profile.
//
// project:read admits six methods: project/get, project/list, initiative/list,
// project/health-list, project/rollup, and roadmap/list. Until nostrig-rvzz this
// API served only the first two -- an app installed with this profile could read
// projects and then found no field for its initiatives, its health, its rollups,
// or its roadmap. All six are reachable now, and this program calls five of them
// so the claim is exercised rather than asserted.
//
// Note what the roadmap does with authority. An UNSCOPED roadmap asks about the
// repository as a whole, so the coordinator requires repository-wide authority
// for it; a grant narrowed to one team answers a team-scoped one. That is why
// --team is worth passing, and why passing nothing may legitimately refuse.
//
//	go run ./sdk/go/manifest/examples/projects --repository <coord> --grant <event-id>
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
		fmt.Fprintf(os.Stderr, "projects: %v\n", err)
		os.Exit(1)
	}
}

// Run is exported so the hermetic test exercises exactly this code.
func Run(args []string) error {
	options, err := demo.Parse("projects", args)
	if err != nil {
		return err
	}
	client, err := demo.Client(options, manifest.ScopeProjectRead)
	if err != nil {
		return err
	}
	ctx := context.Background()

	// Every method the profile admits is reachable. The SDK reads that off the
	// generated contract rather than trying and failing.
	for _, method := range []string{
		manifest.MethodProjectList, manifest.MethodInitiativeList,
		manifest.MethodProjectHealthList, manifest.MethodProjectRollup, manifest.MethodRoadmapList,
	} {
		info, _ := manifest.Method(method)
		fmt.Printf("%s: servedByThisAPI=%v fields=%v\n", method, info.ServedByThisAPI(), info.GraphQLFields)
	}

	listed, err := client.Projects(ctx, manifest.ProjectsInput{Repository: options.Repository})
	if err := demo.Report("projects (project/list)", dataOf(listed), err); err != nil {
		return err
	}
	initiatives, err := client.Initiatives(ctx, manifest.InitiativesInput{Repository: options.Repository})
	if err := demo.Report("initiatives (initiative/list)", dataOf(initiatives), err); err != nil {
		return err
	}
	roadmap, err := client.Roadmap(ctx, manifest.RoadmapInput{Repository: options.Repository})
	if err := demo.Report("roadmap (roadmap/list)", dataOf(roadmap), err); err != nil {
		return err
	}

	// The two project-scoped reads name a project, so a grant narrowed to that
	// project satisfies them exactly as project/get does.
	project := options.Task
	if project == "" {
		project = options.Repository + ":example"
	}
	health, err := client.ProjectHealth(ctx, manifest.ProjectHealthInput{
		Repository: options.Repository, Project: project,
	})
	if err := demo.Report("projectHealth (project/health-list)", dataOf(health), err); err != nil {
		return err
	}
	rollup, err := client.ProjectRollup(ctx, manifest.ProjectRollupInput{
		Repository: options.Repository, Project: project,
	})
	if err := demo.Report("projectRollup (project/rollup)", dataOf(rollup), err); err != nil {
		return err
	}

	// And a write is outside the profile: it refuses locally, in the
	// coordinator's own wording, before a signature is spent.
	created, err := client.PrepareMutation(ctx, options.Repository, manifest.MethodProjectCreate,
		map[string]any{"project_event": map[string]any{}})
	return demo.Report("prepare (project/create)", dataOf(created), err)
}

func dataOf(response *manifest.Response) []byte {
	if response == nil {
		return nil
	}
	return response.Data
}
