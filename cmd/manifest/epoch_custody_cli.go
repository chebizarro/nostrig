package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/chebizarro/nostrig/internal/epochcustody"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/workspace"
)

const (
	epochSyncSchema = "manifest.epoch-key-sync.v1"
	epochKeysSchema = "manifest.epoch-keys.v1"
)

// epochKeyView is the inspection shape. It names an epoch and says nothing
// about the key: no material, no ciphertext, no length. A holder can see that
// it holds, and that is the whole of what an operator needs.
type epochKeyView struct {
	Team            string `json:"team"`
	Epoch           uint64 `json:"epoch"`
	RotationEventID string `json:"rotation_event_id"`
	Holder          string `json:"holder"`
	ObservedAt      string `json:"observed_at"`
}

type epochKeysEnvelope struct {
	Schema string         `json:"schema"`
	Count  int            `json:"count"`
	Keys   []epochKeyView `json:"keys"`
}

type epochSyncEnvelope struct {
	Schema          string                      `json:"schema"`
	Examined        int                         `json:"examined"`
	Adopted         int                         `json:"adopted"`
	Ignored         int                         `json:"ignored"`
	Unusable        int                         `json:"unusable"`
	Expired         int                         `json:"expired"`
	DecryptFailed   int                         `json:"decrypt_failed"`
	ValidationFailed int                        `json:"validation_failed"`
	Epochs          []epochcustody.AdoptedEpoch `json:"epochs"`
}

// custodyWorkspaceRoot enforces strict discovery, exactly as the mutation queue
// does. Epoch custody is workspace state, so a command run outside a workspace
// must fail before any file that could hold key material is created.
func custodyWorkspaceRoot() (string, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", exitError(exitUsage, err)
	}
	discovery, err := workspace.Discover(cwd)
	if err != nil {
		if errors.Is(err, workspace.ErrWorkspaceNotFound) {
			return "", exitError(exitUsage,
				fmt.Errorf("epoch-key custody requires a Manifest workspace; run manifest init"))
		}
		return "", exitError(exitUsage, err)
	}
	return discovery.Root, nil
}

// openEpochCustodian resolves the workspace signer and the custody store and
// couples them.
//
// The signer is required and must support NIP-44: custody seals the key to the
// signer's own public key, so a workspace that cannot encrypt cannot hold a key
// at rest in any form this CLI is willing to write.
func openEpochCustodian(ctx context.Context, signer nip34.Signer) (*epochcustody.Custodian, error) {
	root, err := custodyWorkspaceRoot()
	if err != nil {
		return nil, err
	}
	sealer, ok := signer.(epochcustody.SelfSealer)
	if !ok {
		return nil, exitError(exitRejected,
			fmt.Errorf("configured signer does not support NIP-44; epoch-key custody requires it"))
	}
	store, err := epochcustody.Open(root)
	if err != nil {
		return nil, classifyCustodyError(err)
	}
	custodian, err := epochcustody.NewCustodian(store, sealer)
	if err != nil {
		return nil, classifyCustodyError(err)
	}
	return custodian, nil
}

// classifyCustodyError maps custody sentinels onto the shared exit table so a
// caller can tell "another process holds the lock" from "the file is corrupt"
// without reading message text.
func classifyCustodyError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, epochcustody.ErrLocked):
		return exitError(exitConflict, err)
	case errors.Is(err, epochcustody.ErrNotHeld):
		return exitError(exitNotFound, err)
	case errors.Is(err, epochcustody.ErrUnsealable):
		return exitError(exitRejected, err)
	case errors.Is(err, epochcustody.ErrIntegrity):
		return exitError(exitConflict, err)
	default:
		return err
	}
}

// newGrantSyncKeysCmd is the receiving half of `grant rotate-key`.
//
// Rotation had two production callers and reception had none, so an epoch key
// could be distributed and never received by anything but a test. This command
// fetches the gift wraps addressed to this workspace's key, unwraps the epoch
// deliveries among them, and seals each into durable custody.
//
// It publishes nothing. Receiving a key is not an event.
func newGrantSyncKeysCmd() *cobra.Command {
	var relays []string
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "sync-keys",
		Short: "Fetch and take custody of the team epoch keys distributed to this workspace",
		Long: "Fetch the NIP-59 epoch-key deliveries addressed to this workspace's signer and " +
			"seal each one into durable local custody.\n\n" +
			"Deliveries expire: `grant rotate-key` sets the delivery's not-after 24 hours past the " +
			"rotation (anchored to MaxTeamKeyDistributionLifetimeSeconds, 24 h). A workspace that does not " +
			"sync inside that window cannot obtain that epoch's key from a relay and must wait for the next rotation.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			signer, _, err := signerFromOptions(ctx, signingOptions{}, true)
			if err != nil {
				return err
			}
			custodian, err := openEpochCustodian(ctx, signer)
			if err != nil {
				return err
			}
			resolved, err := workspace.Resolve(workspace.ResolveOptions{
				Overrides: workspace.Overrides{},
			})
			if err != nil {
				return exitError(exitUsage, err)
			}
			endpoints := sortedCLIValues(relays)
			if len(endpoints) == 0 {
				endpoints = resolved.Relays
			}
			if len(endpoints) == 0 {
				return exitError(exitUsage, fmt.Errorf("--relay or a configured workspace relay is required"))
			}
			if timeout > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, timeout)
				defer cancel()
			}
			result, err := epochcustody.Observe(ctx, nip34.NewClient(), endpoints, custodian, time.Now().UTC())
			if err != nil {
				return classifyCustodyError(err)
			}
			envelope := epochSyncEnvelope{
				Schema: epochSyncSchema, Examined: result.Examined, Adopted: result.Adopted,
				Ignored: result.Ignored, Unusable: result.Unusable,
				Expired: result.Expired, DecryptFailed: result.DecryptFailed,
				ValidationFailed: result.ValidationFailed, Epochs: result.Epochs,
			}
			if grantJSON(cmd) {
				return writeJSON(cmd.OutOrStdout(), envelope)
			}
			for _, epoch := range result.Epochs {
				fmt.Fprintf(cmd.OutOrStdout(), "adopted\t%s\t%d\t%s\n", epoch.Team, epoch.Epoch, epoch.RotationEventID)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "examined\t%d\tadopted\t%d\tignored\t%d\tunusable\t%d\texpired\t%d\tdecrypt-failed\t%d\tvalidation-failed\t%d\n",
				result.Examined, result.Adopted, result.Ignored, result.Unusable,
				result.Expired, result.DecryptFailed, result.ValidationFailed)
			return nil
		},
	}
	cmd.Flags().StringSliceVar(&relays, "relay", nil, "Relay endpoint to read deliveries from (repeatable)")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "Sync timeout")
	return cmd
}

// newGrantKeysCmd lists what this workspace holds, without holding it open.
func newGrantKeysCmd() *cobra.Command {
	var team string
	cmd := &cobra.Command{
		Use:   "keys",
		Short: "List the team epoch keys this workspace holds (never the key material)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := custodyWorkspaceRoot()
			if err != nil {
				return err
			}
			store, err := epochcustody.Open(root)
			if err != nil {
				return classifyCustodyError(err)
			}
			records, err := store.List(cmd.Context())
			if err != nil {
				return classifyCustodyError(err)
			}
			wanted := strings.TrimSpace(team)
			views := make([]epochKeyView, 0, len(records))
			for _, record := range records {
				if wanted != "" && !strings.EqualFold(record.Team, wanted) {
					continue
				}
				views = append(views, epochKeyView{
					Team: record.Team, Epoch: record.Epoch, RotationEventID: record.RotationEventID,
					Holder: record.Holder, ObservedAt: time.Unix(record.ObservedAt, 0).UTC().Format(time.RFC3339),
				})
			}
			if grantJSON(cmd) {
				return writeJSON(cmd.OutOrStdout(), epochKeysEnvelope{
					Schema: epochKeysSchema, Count: len(views), Keys: views,
				})
			}
			for _, view := range views {
				fmt.Fprintf(cmd.OutOrStdout(), "%s\t%d\t%s\t%s\n", view.Team, view.Epoch, view.RotationEventID, view.ObservedAt)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&team, "team", "", "Restrict the listing to one canonical kind-30910 team coordinate")
	return cmd
}

func grantJSON(cmd *cobra.Command) bool {
	value, err := cmd.Flags().GetBool("json")
	return err == nil && value
}
