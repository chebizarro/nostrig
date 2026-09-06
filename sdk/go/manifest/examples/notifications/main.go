// Command notifications demonstrates the notification:read scope profile — and
// the honest gap it currently sits in.
//
// notification:read admits inbox/list and notify-prefs/get. The coordinator
// serves both. The v1 GraphQL API exposes NO field for either, so an app
// installed with this profile authorizes perfectly and finds nothing to call
// here.
//
// That is not a bug this program works around; it is a fact the published
// contract now states, and the SDK reports it as its own error so an integrator
// discovers it before shipping rather than after. Reaching these methods today
// means a relay-direct client or the coordinator's own ContextVM surface.
//
//	go run ./sdk/go/manifest/examples/notifications --repository <coord> --grant <event-id>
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
		fmt.Fprintf(os.Stderr, "notifications: %v\n", err)
		os.Exit(1)
	}
}

// Run is exported so the hermetic test exercises exactly this code.
func Run(args []string) error {
	options, err := demo.Parse("notifications", args)
	if err != nil {
		return err
	}
	client, err := demo.Client(options, manifest.ScopeNotificationRead)
	if err != nil {
		return err
	}
	ctx := context.Background()

	// The installation admits these; this API serves neither. The SDK says so
	// without spending a signature or a round trip.
	for _, method := range []string{manifest.MethodInboxList, manifest.MethodNotifyPrefsGet} {
		info, _ := manifest.Method(method)
		fmt.Printf("%s: admitted=%v servedByThisAPI=%v\n", method, true, info.ServedByThisAPI())
		_, err := client.Do(ctx, manifest.Request{Method: method, Query: `{ __typename }`})
		if err := demo.Report(method, nil, err); err != nil {
			return err
		}
	}
	// And a method outside the profile refuses for the OTHER reason, which is
	// the distinction this SDK keeps visible.
	listed, err := client.Tasks(ctx, manifest.TasksInput{Repository: options.Repository})
	return demo.Report("tasks (task/list)", dataOf(listed), err)
}

func dataOf(response *manifest.Response) []byte {
	if response == nil {
		return nil
	}
	return response.Data
}
