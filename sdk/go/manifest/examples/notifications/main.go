// Command notifications demonstrates the notification:read scope profile.
//
// notification:read admits inbox/list and notify-prefs/get, and this API now
// serves both: `inbox` and `notificationPreferences`. Until nostrig-rvzz it
// served NEITHER -- an app installed with this profile authorized perfectly and
// found nothing to call, and this SDK is what made that visible, by reporting it
// as *UnservedMethodError instead of sending a request that could not work.
//
// Both fields answer about the principal this client authenticates AS. The owner
// is resolved by the coordinator from the grant chain, never sent as an
// argument, so an installed app reads the inbox of the person who installed it
// and nobody else's.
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

	// Both methods the profile admits are reachable. The SDK says so from the
	// generated contract, without spending a signature to find out.
	for _, method := range []string{manifest.MethodInboxList, manifest.MethodNotifyPrefsGet} {
		info, _ := manifest.Method(method)
		fmt.Printf("%s: admitted=%v servedByThisAPI=%v fields=%v\n",
			method, true, info.ServedByThisAPI(), info.GraphQLFields)
	}

	preferences, err := client.NotificationPreferences(ctx, manifest.NotificationPreferencesInput{
		Repository: options.Repository,
	})
	if err := demo.Report("notificationPreferences (notify-prefs/get)", dataOf(preferences), err); err != nil {
		return err
	}

	inbox, err := client.Inbox(ctx, manifest.InboxInput{Repository: options.Repository, Limit: 25})
	if err := demo.Report("inbox (inbox/list)", dataOf(inbox), err); err != nil {
		return err
	}

	// And a method outside the profile refuses for the OTHER reason, which is
	// the distinction this SDK keeps visible: widening the profile would fix
	// this one, and no profile could have fixed an unserved method.
	listed, err := client.Tasks(ctx, manifest.TasksInput{Repository: options.Repository})
	return demo.Report("tasks (task/list)", dataOf(listed), err)
}

func dataOf(response *manifest.Response) []byte {
	if response == nil {
		return nil
	}
	return response.Data
}
