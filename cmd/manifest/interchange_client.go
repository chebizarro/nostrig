package main

import (
	"strings"

	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/spf13/cobra"
)

// newInterchangeClient adapts the native mutation options onto the shared
// import client, so manifest and bd apply an interchange file through exactly
// the same signed per-operation path.
func newInterchangeClient(cmd *cobra.Command, opts mutationOptions, policy, policyEventID string) (*cliapp.InterchangeClient, error) {
	repository, _ := cmd.Flags().GetString("repo-addr")
	client, err := cliapp.NewRuntime(cliapp.Dependencies{}).NewInterchangeClient(cmd.Context(), cliapp.InterchangeClientRequest{
		Recipient: opts.recipient, Relays: opts.relays, Timeout: opts.timeout, NoWait: opts.noWait,
		Repository: strings.TrimSpace(repository), Policy: policy, PolicyEventID: policyEventID,
	})
	if err != nil && cliapp.Classify(err) == cliapp.ErrorUsage {
		return nil, exitError(exitUsage, err)
	}
	return client, err
}
