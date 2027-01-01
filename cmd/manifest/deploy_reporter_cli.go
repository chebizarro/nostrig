package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"fiatjaf.com/nostr"
	"github.com/chebizarro/nostrig/internal/boardclient"
	"github.com/chebizarro/nostrig/internal/deployreport"
	"github.com/chebizarro/nostrig/internal/envutil"
	"github.com/spf13/cobra"
)

// boardCallTimeout bounds one question to, or one write on, the board.
const boardCallTimeout = 30 * time.Second

func newDeployReporterCmd() *cobra.Command {
	var source, deployer, checkpoint string
	cmd := &cobra.Command{
		Use:   "deploy-reporter",
		Short: "File a board task for each deployment Bahia records as failed",
		Long: "Follows Bahia's signed deployment-run records on its relay and files one task for the ops role " +
			"on the fleet board for each run that failed. Runs until the relay or the board stops it; start it " +
			"again and it resumes from its checkpoint. Signs with the configured signer, which is its own identity.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			setting := func(flag, key string) string {
				if flag = strings.TrimSpace(flag); flag != "" {
					return flag
				}
				value, _ := envutil.Lookup(key)
				return strings.TrimSpace(value)
			}
			source, deployer, checkpoint = setting(source, "MANIFEST_DEPLOY_SOURCE_RELAY_URL"),
				setting(deployer, "MANIFEST_DEPLOY_SOURCE_PUBKEY"), setting(checkpoint, "MANIFEST_DEPLOY_CHECKPOINT_FILE")
			if u, err := url.Parse(source); err != nil || (u.Scheme != "ws" && u.Scheme != "wss") || u.Hostname() == "" || u.User != nil {
				return exitError(exitUsage, fmt.Errorf("--source-relay must be a ws(s) URL with a host and no credentials"))
			}
			bahia, err := nostr.PubKeyFromHex(deployer)
			if err != nil || checkpoint == "" {
				return exitError(exitUsage, fmt.Errorf("--deployer (Bahia's hex public key) and --checkpoint are required"))
			}
			cfg, err := resolveBoardConfig()
			if err != nil {
				return exitError(exitUsage, err)
			}
			if cfg.relay == "" {
				return exitError(exitUsage, fmt.Errorf("the board relay is not configured (MANIFEST_BOARD_RELAY_URL)"))
			}
			ctx := cmd.Context()
			signer, _, err := signerFromOptions(ctx, signingOptions{}, true)
			if err != nil {
				return err
			}
			own, err := publicKeyFromSigner(ctx, signer)
			if err != nil {
				return err
			}
			self, err := nostr.PubKeyFromHex(own)
			if err != nil {
				return err
			}
			relay, err := boardclient.Dial(ctx, source, signer.SignEvent)
			if err != nil {
				return exitError(exitIncomplete, fmt.Errorf("reach Bahia's relay: %w", err))
			}
			defer relay.Close()
			reporter := &deployreport.Reporter{
				Source: relay, Board: boardPerCall{url: cfg.relay, sign: signer.SignEvent},
				Sign: signer.SignEvent, Self: self, Deployer: bahia, Checkpoint: checkpoint,
				Now: nostr.Now, Log: slog.New(slog.NewJSONHandler(cmd.ErrOrStderr(), nil)),
			}
			return exitError(exitIncomplete, reporter.Run(ctx))
		},
	}
	cmd.Flags().StringVar(&source, "source-relay", "", "Bahia's relay (or MANIFEST_DEPLOY_SOURCE_RELAY_URL)")
	cmd.Flags().StringVar(&deployer, "deployer", "", "Bahia's hex public key (or MANIFEST_DEPLOY_SOURCE_PUBKEY)")
	cmd.Flags().StringVar(&checkpoint, "checkpoint", "", "File that holds the reporter's position (or MANIFEST_DEPLOY_CHECKPOINT_FILE)")
	return cmd
}

// boardPerCall reaches the board anew for each call. A failed deployment is
// rare; a connection held open between two of them would mostly be found dead.
type boardPerCall struct {
	url  string
	sign boardclient.Sign
}

func (b boardPerCall) call(ctx context.Context, do func(context.Context, *boardclient.Client) error) error {
	ctx, cancel := context.WithTimeout(ctx, boardCallTimeout)
	defer cancel()
	client, err := boardclient.Dial(ctx, b.url, b.sign)
	if err != nil {
		return fmt.Errorf("reach the board: %w", err)
	}
	defer client.Close()
	return do(ctx, client)
}

func (b boardPerCall) Query(ctx context.Context, filters []nostr.Filter) (events []nostr.Event, err error) {
	err = b.call(ctx, func(ctx context.Context, client *boardclient.Client) error {
		events, err = client.Query(ctx, filters)
		return err
	})
	return events, err
}

func (b boardPerCall) Publish(ctx context.Context, event nostr.Event) (accepted bool, err error) {
	err = b.call(ctx, func(ctx context.Context, client *boardclient.Client) error {
		accepted, err = client.Publish(ctx, event)
		return err
	})
	return accepted, err
}
