// Command bd is a Beads compatibility shell over Manifest.
//
// It owns argument translation, presentation mapping, and the bd output and
// exit contract only. Every read is served by the same shared services as the
// native manifest command, and every mutation resolves through the unified
// taskfabric method registry, so bd can never fork mutation semantics,
// protocol, materializer, journal, outbox, policy, or projection behavior.
//
// bd does not read .beads/issues.jsonl as task authority. That file is a
// sync-maintained compatibility projection, and this binary treats a .beads
// directory only as a location hint when no Manifest workspace exists.
package main

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"syscall"

	"github.com/chebizarro/nostrig/internal/bdcompat"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	root, options := newRootCmd()
	root.SetOut(os.Stdout)
	root.SetErr(os.Stderr)

	if err := root.ExecuteContext(ctx); err != nil {
		if errors.Is(err, context.Canceled) {
			os.Exit(bdcompat.ExitCanceled)
		}
		// Diagnostics always go to stderr and stdout stays untouched, so a
		// failed command never emits a partial result.
		_ = bdcompat.RenderError(os.Stderr, options.json, root.CommandPath(), err)
		os.Exit(bdcompat.ExitCode(err))
	}
}
